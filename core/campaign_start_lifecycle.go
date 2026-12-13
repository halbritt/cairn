package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var campaignStartSnapshotPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// campaignStartTx is one start mutation. Every writer holds the collection
// event lock (eventTransaction) and the start row lock, so transitions of one
// start are serial and their log sequence is dense.
type campaignStartTx struct {
	s       *Store
	ctx     context.Context
	tx      pgx.Tx
	dest    Destination
	st      CampaignStart
	notes   []string
	changed bool
	// root is the campaign team's current root: the accepted lead, or its
	// successor after a coordinator handoff. st.AcceptedBy stays the
	// historical acceptor.
	root string
}

func (s *Store) loadCampaignStartTx(ctx context.Context, tx pgx.Tx, repo, startID string, dest Destination) (*campaignStartTx, error) {
	st, err := readCampaignStartTx(ctx, tx, repo, startID, dest.AllowLocal, true)
	if err != nil {
		return nil, err
	}
	m := &campaignStartTx{s: s, ctx: ctx, tx: tx, dest: dest, st: st}
	return m, m.loadRoot()
}

func (m *campaignStartTx) reload() error {
	st, err := readCampaignStartTx(m.ctx, m.tx, m.st.Repo, m.st.StartID, true, true)
	if err != nil {
		return err
	}
	m.st = st
	return m.loadRoot()
}

// loadRoot reads the live team root of an accepted start. A coordinator
// handoff moves the root, so authority and new enrollments follow the team
// rather than the session that accepted.
func (m *campaignStartTx) loadRoot() error {
	m.root = ""
	if m.st.AcceptedBy == "" {
		return nil
	}
	err := m.tx.QueryRow(m.ctx, `SELECT root_agent FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2 AND active`,
		m.st.Repo, m.st.Campaign).Scan(&m.root)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

func (m *campaignStartTx) actor() string { return m.s.channel.Principal }

func (m *campaignStartTx) isChief() bool { return m.s.channel.Principal == m.st.Chief }

// isRoot reports whether the actor is the campaign's current root.
func (m *campaignStartTx) isRoot() bool {
	return m.root != "" && m.s.channel.Principal == m.root
}

// authorizeSteward admits the chief, the current root and operators: the
// principals that may retry, reconcile or cancel a start.
func (m *campaignStartTx) authorizeSteward() error {
	if m.s.channel.Operator || m.isChief() || m.isRoot() {
		return nil
	}
	return failure("AUTHORITY_DENIED", "only the start's chief, its current campaign root or an operator can change this campaign start")
}

func (m *campaignStartTx) transition(role, from, to, reason string) error {
	_, err := m.tx.Exec(m.ctx, `INSERT INTO cairn.campaign_start_transition(repo,start_id,seq,role,from_state,to_state,reason)
		VALUES($1,$2,(SELECT COALESCE(max(seq),0)+1 FROM cairn.campaign_start_transition WHERE repo=$1 AND start_id=$2),NULLIF($3,''),NULLIF($4,''),$5,$6)`,
		m.st.Repo, m.st.StartID, role, from, to, truncateUTF8(reason, maxCampaignStartDetailBytes))
	if err != nil {
		return err
	}
	m.changed = true
	label := to
	if role != "" {
		label = role + " " + to
	}
	if reason != "" {
		label += " (" + truncateUTF8(reason, 160) + ")"
	}
	m.notes = append(m.notes, label)
	return nil
}

// markRole moves a role to a non-launching state and keeps its candidate.
func (m *campaignStartTx) markRole(r CampaignStartRole, to, reason, detail, principal, execution string) error {
	_, err := m.tx.Exec(m.ctx, `UPDATE cairn.campaign_start_role SET state=$4,reason=$5,detail=$6,
		bound_attempt_id=CASE WHEN $4='bound' THEN COALESCE(launch_attempt_id,bound_attempt_id) WHEN $4='enrolled' THEN bound_attempt_id ELSE NULL END,
		launch_attempt_id=NULL,launch_claimed_by=NULL,launch_claimed_at=NULL,launch_lease_expires_at=NULL,
		enrolled_at=CASE WHEN $4='enrolled' THEN clock_timestamp() END,
		principal=COALESCE(NULLIF($7,''),principal),execution_id=COALESCE(NULLIF($8,'')::uuid,execution_id),
		updated_at=clock_timestamp()
		WHERE repo=$1 AND start_id=$2 AND role=$3`, m.st.Repo, m.st.StartID, r.Role, to,
		truncateUTF8(reason, maxCampaignStartReasonBytes), truncateUTF8(detail, maxCampaignStartDetailBytes), principal, execution)
	if err != nil {
		return err
	}
	if !campaignRolePending(to) {
		if err = m.releaseReservation(r.Role); err != nil {
			return err
		}
	}
	note := reason
	if detail != "" && reason != "" {
		note = reason + ": " + detail
	} else if detail != "" {
		note = detail
	}
	return m.transition(r.Role, r.State, to, note)
}

func (m *campaignStartTx) releaseReservation(role string) error {
	_, err := m.tx.Exec(m.ctx, `UPDATE cairn.campaign_start_reservation SET released_at=clock_timestamp()
		WHERE repo=$1 AND start_id=$2 AND role=$3 AND released_at IS NULL`, m.st.Repo, m.st.StartID, role)
	return err
}

// reserve holds a role's capacity key. A key held by another start's open
// reservation, or by an enrolled role of an active campaign, refuses the whole
// mutation so the chief previews again against current capacity.
func (m *campaignStartTx) reserve(role string, attempt int, key string) error {
	if err := m.checkCapacityFree(role, key); err != nil {
		return err
	}
	if err := m.releaseReservation(role); err != nil {
		return err
	}
	_, err := m.tx.Exec(m.ctx, `INSERT INTO cairn.campaign_start_reservation(repo,start_id,role,attempt,capacity_key) VALUES($1,$2,$3,$4,$5)`,
		m.st.Repo, m.st.StartID, role, attempt, key)
	return err
}

func (m *campaignStartTx) checkCapacityFree(role, key string) error {
	var otherStart, otherRole string
	err := m.tx.QueryRow(m.ctx, `SELECT start_id::text,role FROM cairn.campaign_start_reservation
		WHERE repo=$1 AND capacity_key=$2 AND released_at IS NULL AND NOT (start_id=$3 AND role=$4)
		UNION ALL
		SELECT r.start_id::text,r.role FROM cairn.campaign_start_role r
		JOIN cairn.campaign_start s ON s.repo=r.repo AND s.start_id=r.start_id
		JOIN cairn.agent_team_campaign c ON c.repo=s.repo AND c.campaign=s.campaign AND c.active
		JOIN cairn.agent_team_member tm ON tm.repo=r.repo AND tm.campaign=s.campaign AND tm.member=r.principal AND tm.active
		WHERE r.repo=$1 AND r.capacity_key=$2 AND r.state='enrolled' AND NOT (r.start_id=$3 AND r.role=$4)
		LIMIT 1`, m.st.Repo, key, m.st.StartID, role).Scan(&otherStart, &otherRole)
	if err == nil {
		return failure("VERSION_CONFLICT", fmt.Sprintf("capacity %s is held by campaign start %s role %s; preview again", key, otherStart, otherRole))
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

// campaignStartSession is the live state of one registered session.
type campaignStartSession struct {
	Exists      bool
	ExecutionID string
	Visibility  string
	Binding     string
	Native      string
	Workspace   string
	Harness     string
	Model       string
	Current     bool
}

func campaignStartSessionTx(ctx context.Context, tx pgx.Tx, repo, agentID string, allowLocal bool) (campaignStartSession, error) {
	var sess campaignStartSession
	err := tx.QueryRow(ctx, `SELECT execution_id::text,visibility,binding,native_session_id,
		COALESCE(metadata->>'workspace',''),COALESCE(metadata->>'harness',''),
		COALESCE(metadata->>'observed_model',''),
		NOT stopped AND expires_at>clock_timestamp() AND database_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)
		FROM cairn.agent_session WHERE repo=$1 AND agent_id=$2::uuid AND (visibility='hosted' OR $3) FOR SHARE`,
		repo, agentID, allowLocal).Scan(&sess.ExecutionID, &sess.Visibility, &sess.Binding, &sess.Native, &sess.Workspace, &sess.Harness, &sess.Model, &sess.Current)
	if errors.Is(err, pgx.ErrNoRows) {
		return sess, nil
	}
	sess.Exists = err == nil
	return sess, err
}

// sessionAvailability explains why a principal cannot take a new role, or
// returns empty reason when it can.
func (m *campaignStartTx) sessionAvailability(principal string, sess campaignStartSession) (string, string, error) {
	if !sess.Exists {
		return "session_unavailable", "session " + principal + " is not registered in this collection", nil
	}
	if !sess.Current {
		return "session_unavailable", "session " + principal + " is stopped, expired or from an earlier database generation", nil
	}
	var otherCampaign string
	err := m.tx.QueryRow(m.ctx, `SELECT tm.campaign FROM cairn.agent_team_member tm JOIN cairn.agent_team_campaign c USING(repo,campaign)
		WHERE tm.repo=$1 AND tm.member=$2 AND tm.active AND c.active AND tm.campaign<>$3 LIMIT 1`, m.st.Repo, principal, m.st.Campaign).Scan(&otherCampaign)
	if err == nil {
		return "session_in_campaign", "session " + principal + " is an active member of campaign " + otherCampaign, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", "", err
	}
	var otherStart, otherRole string
	err = m.tx.QueryRow(m.ctx, `SELECT start_id::text,role FROM cairn.campaign_start_role WHERE repo=$1 AND principal=$2
		AND state IN ('planned','launching','bound') AND start_id<>$3 LIMIT 1`, m.st.Repo, principal, m.st.StartID).Scan(&otherStart, &otherRole)
	if err == nil {
		return "session_reserved", "session " + principal + " is planned for campaign start " + otherStart + " role " + otherRole, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", "", err
	}
	return "", "", nil
}

// departedLead returns the lead of an unaccepted start whose selected or
// bound session has since stopped, expired or gone. That lead can never
// accept, so the start must let the chief replace it.
func (m *campaignStartTx) departedLead() (CampaignStartRole, string, bool, error) {
	lead, ok := m.st.role("lead")
	if !ok || m.st.AcceptedBy != "" || lead.Principal == "" || (lead.State != CampaignRolePlanned && lead.State != CampaignRoleBound) {
		return lead, "", false, nil
	}
	sess, err := campaignStartSessionTx(m.ctx, m.tx, m.st.Repo, strings.TrimPrefix(lead.Principal, "agent/"), m.dest.AllowLocal)
	if err != nil || (sess.Exists && sess.Current) {
		return lead, "", false, err
	}
	_, detail, err := m.sessionAvailability(lead.Principal, sess)
	return lead, detail, err == nil, err
}

// failDepartedLead marks a departed lead failed. Its capacity is released,
// every other role keeps its reservation, the start reports lead_unavailable
// and the chief can retry the lead alone.
func (m *campaignStartTx) failDepartedLead() error {
	lead, detail, departed, err := m.departedLead()
	if err != nil || !departed {
		return err
	}
	if err = m.markRole(lead, CampaignRoleFailed, "session_unavailable", detail, "", ""); err != nil {
		return err
	}
	return m.reload()
}

// participantConflict explains why principal cannot take role: each
// participant of a start is a distinct session, so independent roles (the
// builder and its reviewer) stay independent. It refuses the start's chief,
// a session that holds another live role of this start, and an active member
// of this campaign in any other team role or label (the root included).
func (m *campaignStartTx) participantConflict(role, principal string) (string, error) {
	if principal == m.st.Chief {
		return "session " + principal + " is the chief of this campaign start; each role needs its own session", nil
	}
	spec, ok := campaignStartRoleSpecFor(role)
	if !ok {
		return "", failure("INTEGRITY_FAILURE", "unknown campaign start role "+role)
	}
	var other string
	err := m.tx.QueryRow(m.ctx, `SELECT 'holds role '||role FROM cairn.campaign_start_role
		WHERE repo=$1 AND start_id=$2 AND principal=$3 AND role<>$4 AND state IN ('planned','launching','bound','enrolled')
		UNION ALL
		SELECT 'is an active '||COALESCE(tm.role_label,tm.role)||' member of campaign '||tm.campaign FROM cairn.agent_team_member tm
		JOIN cairn.agent_team_campaign c USING(repo,campaign)
		WHERE tm.repo=$1 AND tm.campaign=$5 AND tm.member=$3 AND tm.active AND c.active
			AND NOT (tm.role=$6 AND tm.role_label IS NOT DISTINCT FROM $7)
		LIMIT 1`, m.st.Repo, m.st.StartID, principal, role, m.st.Campaign, spec.TeamRole, spec.Label).Scan(&other)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return "session " + principal + " " + other + " of this start; each role needs its own session", nil
}

// campaignStartPlan is the start's reading of one role in a staffing preview.
type campaignStartPlan struct {
	Spec       campaignStartRoleSpec
	Assignment *CampaignStaffingAssignment
	Target     CampaignStartTarget
	Code       string
	Detail     string
}

// planRoles maps preview assignments onto inventory targets. An assignment
// whose target is missing or whose existing session cannot take the role
// becomes blocked with the reason; it never silently picks another candidate.
func (m *campaignStartTx) planRoles(preview CampaignStaffingPreview, inv CampaignStartInventory, only []string) ([]campaignStartPlan, error) {
	staffed := map[string]bool{}
	var plans []campaignStartPlan
	for _, a := range preview.Assignments {
		staffed[a.Role] = true
		spec, ok := campaignStartRoleSpecFor(a.Role)
		if !ok {
			return nil, failure("INTEGRITY_FAILURE", "staffing preview assigned an unknown role")
		}
		if only != nil && !slices.Contains(only, a.Role) {
			continue
		}
		// Held capacity means the preview is stale for this chief: refuse
		// the whole mutation rather than block the role.
		if err := m.checkCapacityFree(a.Role, a.CapacityKey); err != nil {
			return nil, err
		}
		p := campaignStartPlan{Spec: spec}
		target, ok := inv.Targets[a.CandidateID]
		if !ok {
			p.Code, p.Detail = "target_unavailable", "inventory has no launch target for candidate "+a.CandidateID
			plans = append(plans, p)
			continue
		}
		if target.Mode == "existing" {
			principal := "agent/" + target.AgentID
			sess, err := campaignStartSessionTx(m.ctx, m.tx, m.st.Repo, target.AgentID, m.dest.AllowLocal)
			if err != nil {
				return nil, err
			}
			code, detail, err := m.sessionAvailability(principal, sess)
			if err != nil {
				return nil, err
			}
			if code == "" && slices.ContainsFunc(plans, func(o campaignStartPlan) bool {
				return o.Assignment != nil && o.Target.Mode == "existing" && o.Target.AgentID == target.AgentID
			}) {
				code, detail = "session_reserved", "session "+principal+" already staffs another role of this start"
			}
			if code == "" {
				if detail, err = m.participantConflict(a.Role, principal); err != nil {
					return nil, err
				} else if detail != "" {
					code = "session_reserved"
				}
			}
			if code != "" {
				p.Code, p.Detail = code, detail
				plans = append(plans, p)
				continue
			}
		}
		assignment := a
		p.Assignment, p.Target = &assignment, target
		plans = append(plans, p)
	}
	if err := m.checkLauncherAggregateCapacity(plans, only); err != nil {
		return nil, err
	}
	for _, b := range preview.Blockers {
		spec, ok := campaignStartRoleSpecFor(b.Role)
		if !ok {
			return nil, failure("INTEGRITY_FAILURE", "staffing preview blocked an unknown role")
		}
		if staffed[b.Role] || (only != nil && !slices.Contains(only, b.Role)) {
			continue
		}
		detail := b.Detail
		if len(b.RouteReasons) > 0 {
			detail += " [" + strings.Join(b.RouteReasons, "; ") + "]"
		}
		code := b.Code
		if !validCampaignStartToken(code, maxCampaignStartReasonBytes) {
			code = "blocked"
		}
		plans = append(plans, campaignStartPlan{Spec: spec, Code: code, Detail: detail})
	}
	for _, role := range only {
		if !slices.ContainsFunc(plans, func(p campaignStartPlan) bool { return p.Spec.Role == role }) {
			spec, _ := campaignStartRoleSpecFor(role)
			plans = append(plans, campaignStartPlan{Spec: spec, Code: "not_staffed", Detail: "the effective staffing preferences do not staff this role"})
		}
	}
	slices.SortFunc(plans, func(a, b campaignStartPlan) int {
		return slices.IndexFunc(campaignStartRoleSpecs, func(s campaignStartRoleSpec) bool { return s.Role == a.Spec.Role }) -
			slices.IndexFunc(campaignStartRoleSpecs, func(s campaignStartRoleSpec) bool { return s.Role == b.Spec.Role })
	})
	return plans, nil
}

// applyPlan writes one planned or blocked role for selection seq and holds
// its capacity.
func (m *campaignStartTx) applyPlan(p campaignStartPlan, seq, attempt int) error {
	prev, existed := m.st.role(p.Spec.Role)
	from := ""
	if existed {
		from = prev.State
	}
	state, reason, detail := CampaignRoleBlocked, p.Code, p.Detail
	var mode, candidate, capacity, route, harness, model, launcher, workspace, principal *string
	if a := p.Assignment; a != nil {
		state, reason, detail = CampaignRolePlanned, "", ""
		mode, candidate, capacity, route, harness = &p.Target.Mode, &a.CandidateID, &a.CapacityKey, &a.RouteID, &a.Harness
		if a.Model != "" {
			model = &a.Model
		}
		if p.Target.Workspace != "" {
			workspace = &p.Target.Workspace
		}
		if p.Target.Mode == "existing" {
			v := "agent/" + p.Target.AgentID
			principal = &v
		} else {
			launcher = &p.Target.LauncherID
		}
	}
	_, err := m.tx.Exec(m.ctx, `INSERT INTO cairn.campaign_start_role(repo,start_id,role,team_role,role_label,required,state,reason,detail,
		mode,candidate_id,capacity_key,route_id,harness,model,launcher_id,workspace,selection_seq,attempt,principal)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)
		ON CONFLICT(repo,start_id,role) DO UPDATE SET state=excluded.state,reason=excluded.reason,detail=excluded.detail,
		mode=excluded.mode,candidate_id=excluded.candidate_id,capacity_key=excluded.capacity_key,route_id=excluded.route_id,
		harness=excluded.harness,model=excluded.model,launcher_id=excluded.launcher_id,workspace=excluded.workspace,
		selection_seq=excluded.selection_seq,attempt=excluded.attempt,principal=excluded.principal,execution_id=NULL,
		launch_attempt_id=NULL,launch_claimed_by=NULL,launch_claimed_at=NULL,launch_lease_expires_at=NULL,
		expected_binding=NULL,expected_native_session=NULL,bound_attempt_id=NULL,enrolled_at=NULL,updated_at=clock_timestamp()`,
		m.st.Repo, m.st.StartID, p.Spec.Role, p.Spec.TeamRole, p.Spec.Label, p.Spec.Required, state,
		truncateUTF8(reason, maxCampaignStartReasonBytes), truncateUTF8(detail, maxCampaignStartDetailBytes),
		mode, candidate, capacity, route, harness, model, launcher, workspace, seq, attempt, principal)
	if err != nil {
		return err
	}
	if p.Assignment != nil {
		if err = m.reserve(p.Spec.Role, attempt, p.Assignment.CapacityKey); err != nil {
			return err
		}
	} else if err = m.releaseReservation(p.Spec.Role); err != nil {
		return err
	}
	// A replanned lead is a new selection: its accept request is still to
	// send, and reconcile resends it until it is published.
	if p.Spec.Role == "lead" && m.st.LeadEventID != "" {
		if _, err = m.tx.Exec(m.ctx, `UPDATE cairn.campaign_start SET lead_event_id=NULL WHERE repo=$1 AND start_id=$2`, m.st.Repo, m.st.StartID); err != nil {
			return err
		}
		m.st.LeadEventID = ""
	}
	note := ""
	if p.Assignment != nil {
		note = p.Target.Mode + " " + p.Assignment.CandidateID
	} else {
		note = p.Code + ": " + p.Detail
	}
	return m.transition(p.Spec.Role, from, state, note)
}

func (m *campaignStartTx) recordSelection(seq int, preview CampaignStaffingPreview, inv CampaignStartInventory, roles []string) error {
	snapshot, err := json.Marshal(preview)
	if err != nil {
		return err
	}
	inventory, err := json.Marshal(inv)
	if err != nil {
		return err
	}
	if len(snapshot) > MaxCampaignStartSnapshotBytes || len(inventory) > MaxCampaignStartSnapshotBytes {
		return failure("BUDGET_REFUSED", "campaign start decision snapshot exceeds 256 KiB")
	}
	if !campaignStartSnapshotPattern.MatchString(preview.SnapshotID) {
		return failure("INTEGRITY_FAILURE", "staffing preview has no snapshot identity")
	}
	_, err = m.tx.Exec(m.ctx, `INSERT INTO cairn.campaign_start_selection(repo,start_id,seq,snapshot_id,roles,snapshot,inventory)
		VALUES($1,$2,$3,$4,$5,$6,$7)`, m.st.Repo, m.st.StartID, seq, preview.SnapshotID, roles, snapshot, inventory)
	return err
}

// aggregate derives the start state from its roles. Only open starts move.
func (m *campaignStartTx) aggregate() (string, string) {
	st := m.st
	if !campaignStartOpen(st.State) {
		return st.State, st.StateReason
	}
	lead, _ := st.role("lead")
	if st.AcceptedBy == "" {
		if campaignRolePending(lead.State) {
			return CampaignStartAwaitingLead, ""
		}
		return CampaignStartLeadUnavailable, "lead " + lead.State + ": " + strings.TrimSpace(lead.Reason+" "+lead.Detail)
	}
	var missing []string
	for _, r := range st.Roles {
		if campaignRolePending(r.State) {
			return CampaignStartEnrolling, ""
		}
		if r.State != CampaignRoleEnrolled && r.State != CampaignRoleReleased {
			missing = append(missing, r.Role+" "+r.State+" ("+r.Reason+")")
		}
	}
	if len(missing) == 0 {
		return CampaignStartReady, ""
	}
	return CampaignStartPartial, "not enrolled: " + strings.Join(missing, ", ")
}

func (m *campaignStartTx) refreshState() error {
	if err := m.reload(); err != nil {
		return err
	}
	state, reason := m.aggregate()
	if state == m.st.State && reason == m.st.StateReason {
		return nil
	}
	return m.setStartState(state, reason)
}

func (m *campaignStartTx) setStartState(state, reason string) error {
	reason = truncateUTF8(reason, 1024)
	if _, err := m.tx.Exec(m.ctx, `UPDATE cairn.campaign_start SET state=$3,state_reason=$4,updated_at=clock_timestamp() WHERE repo=$1 AND start_id=$2`,
		m.st.Repo, m.st.StartID, state, reason); err != nil {
		return err
	}
	from := m.st.State
	m.st.State, m.st.StateReason = state, reason
	if from == state {
		return nil
	}
	return m.transition("", from, state, reason)
}

// finish bumps the start revision when anything changed and returns the
// committed view.
func (m *campaignStartTx) finish() (CampaignStart, error) {
	if m.changed {
		if _, err := m.tx.Exec(m.ctx, `UPDATE cairn.campaign_start SET revision=revision+1,updated_at=clock_timestamp() WHERE repo=$1 AND start_id=$2`,
			m.st.Repo, m.st.StartID); err != nil {
			return CampaignStart{}, err
		}
	}
	st, err := readCampaignStartTx(m.ctx, m.tx, m.st.Repo, m.st.StartID, m.dest.AllowLocal, false)
	if err != nil {
		return st, err
	}
	err = loadCampaignStartDetailTx(m.ctx, m.tx, &st, false)
	return st, err
}

// memberLead chooses the team hierarchy lead for r. Special roles
// (documentarian and dispatch) always report directly to root. Workers and
// subleads report to dispatch when dispatch is enrolled, and to root otherwise.
func (m *campaignStartTx) memberLead(r CampaignStartRole) string {
	if r.TeamRole == "documentarian" || r.TeamRole == "dispatch" || r.TeamRole == "root" {
		return m.root
	}
	if d, ok := m.st.role("dispatch"); ok && d.State == CampaignRoleEnrolled && d.Principal != "" {
		return d.Principal
	}
	return m.root
}

// reparentWorkersUnderDispatch moves already-enrolled workers and subleads
// under a newly enrolled dispatch holder, leaving the documentarian under root.
// Each reparent runs in a savepoint so one stopped worker does not keep
// dispatch from binding or leave other live workers under root.
func (m *campaignStartTx) reparentWorkersUnderDispatch(dispatchPrincipal string) error {
	if dispatchPrincipal == "" {
		return nil
	}
	for _, r := range m.st.Roles {
		if r.State != CampaignRoleEnrolled || r.Principal == "" {
			continue
		}
		if r.TeamRole != "worker" && r.TeamRole != "lead" {
			continue
		}
		nested, err := m.tx.Begin(m.ctx)
		if err != nil {
			return err
		}
		label := r.RoleLabel
		_, err = m.s.setTeamMemberTx(m.ctx, nested, SetTeamMemberRequest{
			Repo: m.st.Repo, Campaign: m.st.Campaign, Member: r.Principal, Lead: dispatchPrincipal, Role: r.TeamRole, RoleLabel: &label,
		}, m.dest, teamActor{Principal: m.s.channel.Principal, Operator: m.s.channel.Operator, RootDelegated: true})
		if err != nil {
			_ = nested.Rollback(m.ctx)
			switch Code(err) {
			case "STALE_SESSION", "NOT_FOUND":
				continue
			}
			return err
		}
		if err = nested.Commit(m.ctx); err != nil {
			return err
		}
	}
	return nil
}

// enroll adds a bound or existing role session to the accepted campaign.
// A refusal the role can recover from leaves the role failed with the
// refusal code; any other error aborts the mutation.
func (m *campaignStartTx) enroll(r CampaignStartRole) error {
	agentID := strings.TrimPrefix(r.Principal, "agent/")
	sess, err := campaignStartSessionTx(m.ctx, m.tx, m.st.Repo, agentID, m.dest.AllowLocal)
	if err != nil {
		return err
	}
	if !sess.Exists || !sess.Current {
		code, detail, _ := m.sessionAvailability(r.Principal, sess)
		return m.markRole(r, CampaignRoleFailed, code, detail, "", "")
	}
	// The team keeps one row per member, so enrolling a session that is
	// already another participant would replace its role.
	if detail, err := m.participantConflict(r.Role, r.Principal); err != nil {
		return err
	} else if detail != "" {
		return m.markRole(r, CampaignRoleFailed, "session_reserved", detail, "", "")
	}
	nested, err := m.tx.Begin(m.ctx)
	if err != nil {
		return err
	}
	label := r.RoleLabel
	_, err = m.s.setTeamMemberTx(m.ctx, nested, SetTeamMemberRequest{
		Repo: m.st.Repo, Campaign: m.st.Campaign, Member: r.Principal, Lead: m.memberLead(r), Role: r.TeamRole, RoleLabel: &label,
	}, m.dest, teamActor{Principal: m.s.channel.Principal, Operator: m.s.channel.Operator, RootDelegated: true})
	if err != nil {
		_ = nested.Rollback(m.ctx)
		code := Code(err)
		switch code {
		case "STALE_SESSION", "NOT_FOUND", "VERSION_CONFLICT", "DESTINATION_PROHIBITED", "INVALID_REQUEST", "AUTHORITY_DENIED", "BUDGET_REFUSED":
			return m.markRole(r, CampaignRoleFailed, "enroll_"+strings.ToLower(code), err.Error(), "", "")
		}
		return err
	}
	if err = nested.Commit(m.ctx); err != nil {
		return err
	}
	if err = m.markRole(r, CampaignRoleEnrolled, "", "", "", sess.ExecutionID); err != nil {
		return err
	}
	if r.Role == "dispatch" {
		if err = m.reload(); err != nil {
			return err
		}
		return m.reparentWorkersUnderDispatch(r.Principal)
	}
	return nil
}

// enrollReady enrolls every role whose session is known: bound headless
// roles and planned existing-session roles. Special roles (dispatch,
// documentarian) enroll first so workers immediately attach under dispatch
// when dispatch is available.
func (m *campaignStartTx) enrollReady() error {
	if m.st.AcceptedBy == "" {
		return nil
	}
	readyToEnroll := func(r CampaignStartRole) bool {
		return r.Role != "lead" && (r.State == CampaignRoleBound || (r.State == CampaignRolePlanned && r.Mode == "existing"))
	}
	for _, r := range m.st.Roles {
		if (r.Role == "dispatch" || r.Role == "documentarian") && readyToEnroll(r) {
			if err := m.enroll(r); err != nil {
				return err
			}
		}
	}
	if err := m.reload(); err != nil {
		return err
	}
	for _, r := range m.st.Roles {
		if r.Role != "dispatch" && r.Role != "documentarian" && readyToEnroll(r) {
			if err := m.enroll(r); err != nil {
				return err
			}
		}
	}
	return m.reload()
}

func campaignStartRoleLine(r CampaignStartRole) string {
	line := "- " + r.Role + ": " + r.State
	switch {
	case r.Principal != "":
		line += " " + r.Principal
	case r.Mode == "headless":
		line += " via launcher " + r.LauncherID
	}
	if r.Harness != "" {
		line += " [" + r.Harness
		if r.Model != "" {
			line += "/" + r.Model
		}
		line += "]"
	}
	if r.Reason != "" || r.Detail != "" {
		line += " (" + strings.TrimSpace(r.Reason+" "+truncateUTF8(r.Detail, 240)) + ")"
	}
	return line
}

func (m *campaignStartTx) statusBody(headline string) string {
	st := m.st
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nCampaign start %s for campaign %s is %s.", headline, st.StartID, st.Campaign, st.State)
	if st.StateReason != "" {
		fmt.Fprintf(&b, " %s.", st.StateReason)
	}
	fmt.Fprintf(&b, "\nChief: %s.", st.Chief)
	if m.root != "" {
		fmt.Fprintf(&b, " Root: %s.", m.root)
	}
	if st.AcceptedBy != "" && st.AcceptedBy != m.root {
		fmt.Fprintf(&b, " Accepted by: %s.", st.AcceptedBy)
	}
	if len(m.notes) > 0 {
		fmt.Fprintf(&b, "\nChanges: %s.", truncateUTF8(strings.Join(m.notes, "; "), 2048))
	}
	b.WriteString("\nRoles:")
	for _, r := range st.Roles {
		b.WriteString("\n" + campaignStartRoleLine(r))
	}
	switch st.State {
	case CampaignStartLeadUnavailable, CampaignStartPartial:
		fmt.Fprintf(&b, "\nDecide: retry the listed roles (cairn campaign retry --start-id %s), or cancel the start.", st.StartID)
	}
	fmt.Fprintf(&b, "\nStatus: cairn campaign status --start-id %s", st.StartID)
	return b.String()
}

// campaignStartNotice is one store-written notice in the start's causal chain.
type campaignStartNotice struct {
	To, Summary, Body, Action, Supersedes string
	Ref                                   *RecordVersionRef
	// Required notices carry the state change itself (the final result to
	// the chief): any failure to publish fails the whole mutation, so the
	// change and its notice commit together and a same-key retry delivers it.
	Required bool
}

// campaignStartNoticeRefused reports a typed refusal of one notice (its
// destination, budget or policy). Store faults, integrity failures and ended
// contexts are not refusals: they fail the mutation so the caller retries.
func campaignStartNoticeRefused(err error) bool {
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code {
	case "STORE_ERROR", "TIMEOUT", "INTEGRITY_FAILURE":
		return false
	}
	return true
}

// publish writes the notice in a savepoint. Most delivery is a notification,
// not the state change: a typed refusal (for example a stopped recipient) is
// logged on the start and the transition still commits. A required notice,
// or any store fault, fails the mutation instead.
func (m *campaignStartTx) publish(n campaignStartNotice) (string, error) {
	parent, err := m.causalParent()
	if err != nil {
		return "", err
	}
	nested, err := m.tx.Begin(m.ctx)
	if err != nil {
		return "", err
	}
	eventID, err := m.publishNested(nested, n, parent)
	if err != nil {
		_ = nested.Rollback(m.ctx)
		if n.Required || !campaignStartNoticeRefused(err) {
			return "", err
		}
		return "", m.transition("", m.st.State, m.st.State, "notice to "+n.To+" not sent: "+err.Error())
	}
	if err = nested.Commit(m.ctx); err != nil {
		return "", err
	}
	if _, err = m.tx.Exec(m.ctx, `UPDATE cairn.campaign_start SET last_event_id=$3 WHERE repo=$1 AND start_id=$2`, m.st.Repo, m.st.StartID, eventID); err != nil {
		return "", err
	}
	m.st.LastEventID = eventID
	return eventID, nil
}

// causalParent is the newest notice of this start that the acting principal
// can read. Store notices are published as the actor, and a causal parent
// must be visible to its publisher, so each actor continues the chain from
// the last notice it took part in. The correlation (the start ID) ties every
// notice of the start together.
func (m *campaignStartTx) causalParent() (string, error) {
	rows, err := m.tx.Query(m.ctx, `SELECT event_id::text FROM cairn.campaign_start_transition
		WHERE repo=$1 AND start_id=$2 AND event_id IS NOT NULL ORDER BY seq DESC LIMIT 32`, m.st.Repo, m.st.StartID)
	if err != nil {
		return "", err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return "", err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return "", err
	}
	for _, id := range ids {
		if _, err = m.s.readEvent(m.ctx, m.tx, id, m.dest); err == nil {
			return id, nil
		} else if Code(err) != "NOT_FOUND" {
			return "", err
		}
	}
	return "", nil
}

func (m *campaignStartTx) publishNested(tx pgx.Tx, n campaignStartNotice, parent string) (string, error) {
	ref := n.Ref
	if ref == nil {
		draft := Draft{Body: n.Body, Kind: "note", ClaimType: "self", Sensitivity: m.st.Sensitivity,
			Scope: Scope{Repo: m.st.Repo, TaskID: "coordination/campaign-start/" + m.st.StartID, RunID: "*"}}
		if err := draft.validate(); err != nil {
			return "", err
		}
		rec, err := createRecordTx(m.ctx, tx, draft)
		if err != nil {
			return "", err
		}
		ref = &RecordVersionRef{RecordID: rec.RecordID, Version: rec.Version}
	}
	req := PublishEventRequest{
		Repo: m.st.Repo, Kind: "notice", Action: n.Action, Summary: truncateUTF8(n.Summary, MaxEventSummaryBytes), Supersedes: n.Supersedes,
		Destination: EventDestination{Type: "agent", Name: n.To}, Ref: *ref,
		CausationID: parent, CorrelationID: m.st.StartID,
	}
	req, err := m.s.normalizePublication(req, m.dest)
	if err != nil {
		return "", err
	}
	// The destination is fixed by the start itself (the selected lead or
	// the chief's own inbox), never chosen by the actor, so this notice uses
	// the daemon path like the documentarian pulse.
	ev, err := m.s.publishDaemonEventTx(m.ctx, tx, req, m.dest, "")
	if err != nil {
		return "", err
	}
	// The log keeps one row per notice so status shows who was told what,
	// and so later actors can find a readable causal parent.
	if _, err = tx.Exec(m.ctx, `INSERT INTO cairn.campaign_start_transition(repo,start_id,seq,from_state,to_state,reason,event_id)
		VALUES($1,$2,(SELECT COALESCE(max(seq),0)+1 FROM cairn.campaign_start_transition WHERE repo=$1 AND start_id=$2),$3,$3,$4,$5::uuid)`,
		m.st.Repo, m.st.StartID, m.st.State, "notice to "+n.To+" ("+n.Action+")", ev.EventID); err != nil {
		return "", err
	}
	// The event store supersedes only the publisher's own notices, but a
	// start's notices are published by whichever principal acted: the chief,
	// the root, a launcher or a reconciler. A newer notice of this start on
	// the same topic replaces the pending older ones in the same inbox,
	// whoever published them, so a launcher's stale decide does not outlive
	// the retry that answered it.
	if n.Supersedes != "" {
		if _, err = tx.Exec(m.ctx, `UPDATE cairn.agent_delivery d SET state='ignored',completed_at=clock_timestamp(),code='superseded',superseded_by=$1::uuid
			FROM cairn.agent_event e, cairn.campaign_start_transition t
			WHERE d.event_id=e.event_id AND t.repo=$2 AND t.start_id=$3 AND t.event_id=e.event_id
			AND e.repo=$2 AND e.kind='notice' AND e.notice_supersedes=$4 AND e.event_id<>$1::uuid
			AND ((SELECT ne.sensitivity FROM cairn.agent_event ne WHERE ne.event_id=$1::uuid)='shareable' OR e.sensitivity='local')
			AND d.state='pending' AND EXISTS(SELECT 1 FROM cairn.agent_delivery dn WHERE dn.event_id=$1::uuid AND dn.consumer=d.consumer)
			AND `+wakeHold+` AND `+sessionInboxHold, ev.EventID, m.st.Repo, m.st.StartID, n.Supersedes); err != nil {
			return "", err
		}
	}
	m.changed = true
	return ev.EventID, nil
}

// notifyLead asks the selected or bound lead to accept or decline.
func (m *campaignStartTx) notifyLead() error {
	lead, _ := m.st.role("lead")
	if lead.Principal == "" || !campaignRolePending(lead.State) || m.st.AcceptedBy != "" {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You are selected as lead of campaign %s (campaign start %s), requested by %s.\n", m.st.Campaign, m.st.StartID, m.st.Chief)
	if m.st.Project != "" || m.st.Workspace != "" {
		fmt.Fprintf(&b, "Project: %s. Workspace: %s.\n", m.st.Project, m.st.Workspace)
	}
	if m.st.Description != "" {
		if len(m.st.Description) > maxCampaignStartObjectiveBytes {
			fmt.Fprintf(&b, "Objective (truncated to %d bytes):\n%s\n", maxCampaignStartObjectiveBytes, truncateUTF8(m.st.Description, maxCampaignStartObjectiveBytes))
			fmt.Fprintf(&b, "Read the complete objective and start details: cairn campaign status --start-id %s (MCP cairn_campaign action=\"status\" params={\"start_id\":\"%s\"}).\n", m.st.StartID, m.st.StartID)
		} else {
			fmt.Fprintf(&b, "Objective:\n%s\n", m.st.Description)
		}
	}
	b.WriteString("Planned roster:")
	for _, r := range m.st.Roles {
		b.WriteString("\n" + campaignStartRoleLine(r))
	}
	fmt.Fprintf(&b, "\nAccept from this session to become the campaign root: cairn campaign accept --start-id %s (MCP cairn_campaign action=\"accept\" params={\"start_id\":\"%s\"}).", m.st.StartID, m.st.StartID)
	fmt.Fprintf(&b, "\nDecline with a reason: cairn campaign decline --start-id %s --reason TEXT (MCP cairn_campaign action=\"decline\" params={\"start_id\":\"%s\",\"reason\":\"TEXT\"}).", m.st.StartID, m.st.StartID)
	fmt.Fprintf(&b, "\nInspect full brief and enrollment status (including late-bound headless roles): cairn campaign status --start-id %s (MCP cairn_campaign action=\"status\" params={\"start_id\":\"%s\"}).", m.st.StartID, m.st.StartID)
	b.WriteString("\nAfter acceptance Cairn enrolls the planned roster (including roles that finish binding later) and reports progress to the chief. Assign work through dispatch when dispatch is active (otherwise directly to workers), involve the documentarian, obtain independent review from the enrolled reviewer, save the reviewed result note (cairn agent remember / cairn_remember), and publish the exact result reference to the chief:")
	fmt.Fprintf(&b, "\n  cairn campaign result --start-id %s --outcome completed --record-id RECORD_UUID --version VERSION --summary TEXT (MCP cairn_campaign action=\"result\" params={\"start_id\":\"%s\",\"outcome\":\"completed\",\"result\":{\"record_id\":\"RECORD_UUID\",\"version\":1},\"summary\":\"TEXT\"}).", m.st.StartID, m.st.StartID)
	eventID, err := m.publish(campaignStartNotice{
		To: lead.Principal, Summary: "Accept campaign start " + m.st.Campaign + " as lead", Body: b.String(),
		Action: "decide", Supersedes: "campaign-start/" + m.st.StartID + "/lead",
	})
	if err != nil || eventID == "" {
		return err
	}
	_, err = m.tx.Exec(m.ctx, `UPDATE cairn.campaign_start SET lead_event_id=$3 WHERE repo=$1 AND start_id=$2`, m.st.Repo, m.st.StartID, eventID)
	m.st.LeadEventID = eventID
	return err
}

// notifyRootRosterUpdate informs the campaign root when a late-bound non-lead
// role finishes binding/enrolling after lead acceptance.
func (m *campaignStartTx) notifyRootRosterUpdate(role string) error {
	if role == "lead" || m.st.AcceptedBy == "" {
		return nil
	}
	var root string
	if err := m.tx.QueryRow(m.ctx, `SELECT root_agent FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2 AND active`, m.st.Repo, m.st.Campaign).Scan(&root); err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		root = m.st.AcceptedBy
	}
	if root == "" || root == m.st.ReplyTo {
		return nil
	}
	r, ok := m.st.role(role)
	if !ok {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Late-bound role %s (%s) is now %s on campaign %s (campaign start %s, state %s).\n", r.Role, r.Principal, r.State, m.st.Campaign, m.st.StartID, m.st.State)
	b.WriteString("Current roster:")
	for _, item := range m.st.Roles {
		b.WriteString("\n" + campaignStartRoleLine(item))
	}
	fmt.Fprintf(&b, "\nInspect full brief and roster: cairn campaign status --start-id %s (MCP cairn_campaign action=\"status\" params={\"start_id\":\"%s\"}).", m.st.StartID, m.st.StartID)
	fmt.Fprintf(&b, "\nWhen reviewed work is ready, report the exact result to the chief: cairn campaign result --start-id %s --outcome completed --record-id RECORD_UUID --version VERSION --summary TEXT.", m.st.StartID)
	_, err := m.publish(campaignStartNotice{
		To: root, Summary: "Campaign start " + m.st.Campaign + ": " + r.Role + " " + r.State,
		Body: b.String(), Action: "review", Supersedes: "campaign-start/" + m.st.StartID + "/roster",
	})
	return err
}

func campaignStartNoticeAction(state string) string {
	switch state {
	case CampaignStartLeadUnavailable, CampaignStartPartial:
		return "decide"
	case CampaignStartReady, CampaignStartCancelled, CampaignStartCompleted:
		return "review"
	}
	return "none"
}

// notifyChief reports this mutation's changes to the start's reply inbox.
func (m *campaignStartTx) notifyChief(headline string) error {
	return m.notifyChiefAction(headline, campaignStartNoticeAction(m.st.State))
}

// notifyChiefAction reports with an explicit action, for changes that need
// the chief's decision whatever the aggregate state is.
func (m *campaignStartTx) notifyChiefAction(headline, action string) error {
	if !m.changed || m.st.ReplyTo == "" {
		return nil
	}
	_, err := m.publish(campaignStartNotice{
		To: m.st.ReplyTo, Summary: "Campaign start " + m.st.Campaign + ": " + m.st.State + " (" + headline + ")",
		Body: m.statusBody(headline), Action: action,
		Supersedes: "campaign-start/" + m.st.StartID + "/progress",
	})
	return err
}

func validateCampaignStaffingRequestFields(req CampaignStaffingRequest) error {
	if req.Project == "*" || len(req.Project) > 256 || !utf8.ValidString(req.Project) ||
		strings.TrimSpace(req.Project) != req.Project || strings.ContainsAny(req.Project, "\x00\r\n") {
		return failure("INVALID_REQUEST", "project must be an explicit identifier")
	}
	if !validCampaignWorkspace(req.Workspace) {
		return failure("INVALID_REQUEST", "workspace must be a canonical absolute path")
	}
	return nil
}

// CampaignStartExclusion is one inventory candidate the start withheld from
// the staffing resolver, with the reason.
type CampaignStartExclusion struct {
	CandidateID string `json:"candidate_id"`
	Reason      string `json:"reason"`
	Detail      string `json:"detail,omitempty"`
}

// CampaignStartPreviewRequest previews a new start (no StartID) or a retry
// of an open start's roles (StartID set). A retry preview's snapshot is
// scoped to its role set.
type CampaignStartPreviewRequest struct {
	Repo     string                   `json:"repo,omitempty"`
	StartID  string                   `json:"start_id,omitempty"`
	Roles    []string                 `json:"roles,omitempty"`
	Staffing *CampaignStaffingRequest `json:"staffing,omitempty"`
}

// CampaignStartPreview is the staffing preview a start or retry with the
// same inventory would record now. Pass its snapshot_id as
// expected_snapshot_id to refuse a start that would differ.
type CampaignStartPreview struct {
	CampaignStaffingPreview
	StartID  string                   `json:"start_id,omitempty"`
	Roles    []string                 `json:"roles,omitempty"`
	Excluded []CampaignStartExclusion `json:"excluded"`
}

// availableInventory withholds candidates that cannot be staffed now: a
// capacity key held by another open start or by an enrolled role of an
// active campaign, and an existing session that is stopped, in another
// active campaign or planned for another start. The resolver then staffs
// concurrent chiefs from distinct capacity instead of refusing them.
func (m *campaignStartTx) availableInventory(inv CampaignStartInventory) (CampaignStartInventory, []CampaignStartExclusion, error) {
	held := map[string]string{}
	rows, err := m.tx.Query(m.ctx, `SELECT v.capacity_key,v.start_id::text FROM cairn.campaign_start_reservation v
		WHERE v.repo=$1 AND v.released_at IS NULL AND v.start_id<>$2::uuid
		UNION ALL
		SELECT r.capacity_key,r.start_id::text FROM cairn.campaign_start_role r
		JOIN cairn.campaign_start s ON s.repo=r.repo AND s.start_id=r.start_id
		JOIN cairn.agent_team_campaign c ON c.repo=s.repo AND c.campaign=s.campaign AND c.active
		JOIN cairn.agent_team_member tm ON tm.repo=r.repo AND tm.campaign=s.campaign AND tm.member=r.principal AND tm.active
		WHERE r.repo=$1 AND r.state='enrolled' AND r.start_id<>$2::uuid`, m.st.Repo, m.st.StartID)
	if err != nil {
		return inv, nil, err
	}
	for rows.Next() {
		var key, start string
		if err = rows.Scan(&key, &start); err != nil {
			rows.Close()
			return inv, nil, err
		}
		held[key] = start
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return inv, nil, err
	}
	out := CampaignStartInventory{Candidates: []CampaignStaffingCandidate{}, Targets: map[string]CampaignStartTarget{}}
	excluded := []CampaignStartExclusion{}
	for _, c := range inv.Candidates {
		target, hasTarget := inv.Targets[c.ID]
		if start, ok := held[c.CapacityKey]; ok {
			detail := "capacity " + c.CapacityKey + " is held by another campaign start"
			if m.dest.AllowLocal {
				detail += " (" + start + ")"
			}
			excluded = append(excluded, CampaignStartExclusion{CandidateID: c.ID, Reason: "capacity_held", Detail: detail})
			continue
		}
		if hasTarget && target.Mode == "existing" {
			sess, err := campaignStartSessionTx(m.ctx, m.tx, m.st.Repo, target.AgentID, m.dest.AllowLocal)
			if err != nil {
				return inv, nil, err
			}
			code, detail, err := m.sessionAvailability("agent/"+target.AgentID, sess)
			if err != nil {
				return inv, nil, err
			}
			if code != "" {
				excluded = append(excluded, CampaignStartExclusion{CandidateID: c.ID, Reason: code, Detail: detail})
				continue
			}
		}
		out.Candidates = append(out.Candidates, c)
		if hasTarget {
			out.Targets[c.ID] = target
		}
	}
	out, err = m.applyLauncherAggregateCapacity(out, nil)
	if err != nil {
		return inv, nil, err
	}
	return out, excluded, nil
}

// mergeCampaignStartRetryStaffing applies a retry's staffing change to the
// start's staffing. An omitted project or workspace keeps the start's; a
// different one is refused. Override fields the retry sets (dispatch, and
// each non-empty field of a named role) replace the start's; everything
// else is kept, so a retry that tunes one role does not drop the others.
func mergeCampaignStartRetryStaffing(base, o CampaignStaffingRequest) (CampaignStaffingRequest, error) {
	if (o.Project != "" && o.Project != base.Project) || (o.Workspace != "" && o.Workspace != base.Workspace) {
		return base, failure("INVALID_REQUEST", "a retry keeps the start's project and workspace")
	}
	merged := base
	merged.Overrides = CampaignStaffingPreferences{Dispatch: base.Overrides.Dispatch, RequireCrossModelReview: base.Overrides.RequireCrossModelReview || o.Overrides.RequireCrossModelReview}
	if len(base.Overrides.Roles) > 0 || len(o.Overrides.Roles) > 0 {
		merged.Overrides.Roles = map[string]CampaignStaffingRolePreferences{}
	}
	for role, prefs := range base.Overrides.Roles {
		merged.Overrides.Roles[role] = prefs
	}
	if o.Overrides.Dispatch != nil {
		merged.Overrides.Dispatch = o.Overrides.Dispatch
	}
	for role, prefs := range o.Overrides.Roles {
		cur := merged.Overrides.Roles[role]
		if len(prefs.RequiredCapabilities) > 0 {
			cur.RequiredCapabilities = prefs.RequiredCapabilities
		}
		if prefs.RequiredHarness != nil {
			cur.RequiredHarness = prefs.RequiredHarness
		}
		if prefs.RequiredModel != nil {
			cur.RequiredModel = prefs.RequiredModel
		}
		if len(prefs.AllowedRoutes) > 0 {
			cur.AllowedRoutes = prefs.AllowedRoutes
		}
		if len(prefs.PreferredHarnesses) > 0 {
			cur.PreferredHarnesses = prefs.PreferredHarnesses
		}
		if len(prefs.PreferredModels) > 0 {
			cur.PreferredModels = prefs.PreferredModels
		}
		if len(prefs.PreferredRoutes) > 0 {
			cur.PreferredRoutes = prefs.PreferredRoutes
		}
		merged.Overrides.Roles[role] = cur
	}
	return merged, nil
}

// authorizeStaffingChange admits a retry's merged staffing. Before the lead
// accepts, every steward may change it. After acceptance new sessions join the
// root's team, so the chief may retry only with the accepted preferences, and
// a change needs the current root or an operator.
func (m *campaignStartTx) authorizeStaffingChange(merged CampaignStaffingRequest) error {
	if m.st.AcceptedBy == "" || m.s.channel.Operator || m.isRoot() {
		return nil
	}
	same, err := campaignStaffingSame(m.st.Staffing, merged)
	if err != nil || same {
		return err
	}
	return failure("AUTHORITY_DENIED", "after the lead accepts, only the current campaign root or an operator can change the start's staffing; retry without staffing to reuse the accepted preferences")
}

// campaignStaffingSame compares two staffing requests of one start as their
// stored form, treating no role overrides and an empty set alike.
func campaignStaffingSame(a, b CampaignStaffingRequest) (bool, error) {
	norm := func(r CampaignStaffingRequest) ([]byte, error) {
		r.Repo = ""
		if len(r.Overrides.Roles) == 0 {
			r.Overrides.Roles = nil
		}
		return json.Marshal(r)
	}
	ra, err := norm(a)
	if err != nil {
		return false, err
	}
	rb, err := norm(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(ra, rb), nil
}

// campaignStartRetryPlan is what a retry or retry preview resolves against.
type campaignStartRetryPlan struct {
	KeptModels map[string]string
	Roles      []string
	Staffing   CampaignStaffingRequest
	Inventory  CampaignStartInventory
	Excluded   []CampaignStartExclusion
}

// retryPlan selects the roles to retry and hides every capacity key and
// session that other roles of this start keep, plus sessions that declined
// it, so the selected roles are staffed from what remains.
func (m *campaignStartTx) retryPlan(reqRoles []string, override *CampaignStaffingRequest, inv CampaignStartInventory) (campaignStartRetryPlan, error) {
	plan := campaignStartRetryPlan{Staffing: m.st.Staffing, KeptModels: map[string]string{}}
	if override != nil {
		merged, err := mergeCampaignStartRetryStaffing(m.st.Staffing, *override)
		if err != nil {
			return plan, err
		}
		if err = m.authorizeStaffingChange(merged); err != nil {
			return plan, err
		}
		plan.Staffing = merged
	}
	plan.Staffing.Repo = m.st.Repo
	_, _, departed, err := m.departedLead()
	if err != nil {
		return plan, err
	}
	// An accepted lead is the campaign root: a retry never replaces it. A
	// coordinator handoff moves the root, and reconcile then releases the
	// failed lead.
	acceptedLead := func(r CampaignStartRole) bool { return r.Role == "lead" && m.st.AcceptedBy != "" }
	retryable := func(r CampaignStartRole) bool {
		return (campaignRoleRetryable(r.State) && !acceptedLead(r)) || (departed && r.Role == "lead")
	}
	roles := slices.Clone(reqRoles)
	if len(roles) == 0 {
		for _, r := range m.st.Roles {
			if retryable(r) {
				roles = append(roles, r.Role)
			}
		}
	}
	if len(roles) == 0 {
		return plan, failure("INVALID_STATE", "campaign start has no blocked, failed or declined role to retry")
	}
	slices.Sort(roles)
	for _, role := range roles {
		r, ok := m.st.role(role)
		if !ok {
			if role == "dispatch" {
				continue
			}
			return plan, failure("NOT_FOUND", "campaign start has no role "+role)
		}
		if acceptedLead(r) {
			return plan, failure("INVALID_STATE", "the lead accepted campaign "+m.st.Campaign+"; move the campaign root with a coordinator handoff (current root or operator), then reconcile")
		}
		if !retryable(r) {
			return plan, failure("INVALID_STATE", "role "+r.Role+" is "+r.State+" and cannot be retried")
		}
	}
	plan.Roles = roles
	kept := map[string]string{}
	keptSessions := map[string]string{}
	for _, r := range m.st.Roles {
		if slices.Contains(roles, r.Role) || r.State == CampaignRoleReleased || campaignRoleRetryable(r.State) || retryable(r) {
			continue
		}
		if r.Role == "builder" || r.Role == "reviewer" {
			plan.KeptModels[r.Role] = r.Model
		}
		if r.CapacityKey != "" {
			kept[r.CapacityKey] = r.Role
		}
		if r.Principal != "" {
			keptSessions[strings.TrimPrefix(r.Principal, "agent/")] = r.Role
		}
	}
	available, excluded, err := m.availableInventory(inv)
	if err != nil {
		return plan, err
	}
	plan.Excluded = excluded
	plan.Inventory = CampaignStartInventory{Candidates: []CampaignStaffingCandidate{}, Targets: map[string]CampaignStartTarget{}}
	for _, c := range available.Candidates {
		t, hasTarget := available.Targets[c.ID]
		existing := hasTarget && t.Mode == "existing"
		switch {
		case kept[c.CapacityKey] != "":
			plan.Excluded = append(plan.Excluded, CampaignStartExclusion{CandidateID: c.ID, Reason: "kept_by_start", Detail: "capacity staffs role " + kept[c.CapacityKey]})
		case existing && keptSessions[t.AgentID] != "":
			plan.Excluded = append(plan.Excluded, CampaignStartExclusion{CandidateID: c.ID, Reason: "kept_by_start", Detail: "session staffs role " + keptSessions[t.AgentID]})
		case existing && slices.Contains(m.st.Declined, "agent/"+t.AgentID):
			plan.Excluded = append(plan.Excluded, CampaignStartExclusion{CandidateID: c.ID, Reason: "declined", Detail: "session declined this campaign start"})
		default:
			plan.Inventory.Candidates = append(plan.Inventory.Candidates, c)
			if hasTarget {
				plan.Inventory.Targets[c.ID] = t
			}
		}
	}
	if err = m.applyRetryLauncherCapacity(&plan, retryable); err != nil {
		return plan, err
	}
	slices.SortFunc(plan.Excluded, func(a, b CampaignStartExclusion) int { return strings.Compare(a.CandidateID, b.CandidateID) })
	return plan, nil
}

func (s *Store) normalizeCampaignStartStaffing(repo string, staffing CampaignStaffingRequest) (CampaignStaffingRequest, error) {
	if staffing.Repo != "" {
		staffingRepo, err := s.eventScope(staffing.Repo, "")
		if err != nil {
			return staffing, err
		}
		if staffingRepo != repo {
			return staffing, failure("INVALID_REQUEST", "staffing repo must match the start repo")
		}
	}
	staffing.Repo = repo
	return staffing, validateCampaignStaffingRequestFields(staffing)
}

func normalizeCampaignStartRoles(roles []string) ([]string, error) {
	if len(roles) > len(campaignStartRoleSpecs) {
		return nil, failure("INVALID_REQUEST", "too many roles")
	}
	seen := map[string]bool{}
	for _, r := range roles {
		if _, ok := campaignStartRoleSpecFor(r); !ok || seen[r] {
			return nil, failure("INVALID_REQUEST", "roles must be distinct staffing roles")
		}
		seen[r] = true
	}
	out := slices.Clone(roles)
	slices.Sort(out)
	return out, nil
}

type campaignStartInventoryLoader func(ctx context.Context, tx pgx.Tx, repo, project, workspace string, dest Destination) (CampaignStartInventory, error)

// PreviewCampaignStart computes the staffing a start (or, with StartID, a
// retry) would record now from this inventory, after withholding held
// capacity and unavailable sessions. It writes nothing.
func (s *Store) PreviewCampaignStart(ctx context.Context, req CampaignStartPreviewRequest, inventory CampaignStartInventory, dest Destination) (CampaignStartPreview, error) {
	return s.previewCampaignStart(ctx, req, dest, func(context.Context, pgx.Tx, string, string, string, Destination) (CampaignStartInventory, error) {
		return inventory, nil
	})
}

func (s *Store) previewCampaignStart(ctx context.Context, req CampaignStartPreviewRequest, dest Destination, load campaignStartInventoryLoader) (CampaignStartPreview, error) {
	var empty CampaignStartPreview
	if err := validEventDestination(dest); err != nil {
		return empty, err
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return empty, err
	}
	roles, err := normalizeCampaignStartRoles(req.Roles)
	if err != nil {
		return empty, err
	}
	var staffing *CampaignStaffingRequest
	if req.Staffing != nil {
		v, err := s.normalizeCampaignStartStaffing(repo, *req.Staffing)
		if err != nil {
			return empty, err
		}
		staffing = &v
	}
	if req.StartID == "" && (staffing == nil || len(roles) != 0) {
		return empty, failure("INVALID_REQUEST", "a start preview needs staffing and no roles; name start_id to preview a retry")
	}
	if req.StartID != "" && validID(req.StartID) != nil {
		return empty, failure("INVALID_REQUEST", "start_id must be a canonical UUID")
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(ctx)
	var preview CampaignStaffingPreview
	out := CampaignStartPreview{StartID: req.StartID}
	if req.StartID == "" {
		rawInv, err := load(ctx, tx, repo, staffing.Project, staffing.Workspace, dest)
		if err != nil {
			return empty, err
		}
		inv, err := normalizeCampaignStartInventory(rawInv)
		if err != nil {
			return empty, err
		}
		m := &campaignStartTx{s: s, ctx: ctx, tx: tx, dest: dest, st: CampaignStart{Repo: repo, StartID: uuid.Nil.String()}}
		available, excluded, err := m.availableInventory(inv)
		if err != nil {
			return empty, err
		}
		if preview, err = campaignStaffingPreviewTx(ctx, tx, *staffing, available.Candidates); err != nil {
			return empty, err
		}
		out.Excluded = excluded
	} else {
		st, err := readCampaignStartTx(ctx, tx, repo, req.StartID, dest.AllowLocal, false)
		if err != nil {
			return empty, err
		}
		m := &campaignStartTx{s: s, ctx: ctx, tx: tx, dest: dest, st: st}
		if err = m.loadRoot(); err != nil {
			return empty, err
		}
		if err = m.authorizeSteward(); err != nil {
			return empty, err
		}
		if !campaignStartOpen(st.State) {
			return empty, failure("INVALID_STATE", "campaign start is "+st.State)
		}
		rawInv, err := load(ctx, tx, repo, st.Project, st.Workspace, dest)
		if err != nil {
			return empty, err
		}
		inv, err := normalizeCampaignStartInventory(rawInv)
		if err != nil {
			return empty, err
		}
		plan, err := m.retryPlan(roles, staffing, inv)
		if err != nil {
			return empty, err
		}
		if preview, err = campaignStaffingPreviewRolesTx(ctx, tx, plan.Staffing, plan.Inventory.Candidates, plan.Roles, plan.KeptModels); err != nil {
			return empty, err
		}
		out.Roles, out.Excluded = plan.Roles, plan.Excluded
	}
	out.CampaignStaffingPreview = preview
	return out, tx.Commit(ctx)
}

// StartCampaign records a durable campaign start from a staffing preview it
// recomputes in the same transaction. The inventory is trusted server-side
// input and is not part of the request identity: a replay of the same
// request returns the recorded start whatever the inventory is then, and
// the exact decision (preview and inventory) stays in the start's selection.
// The selected lead must then accept from its own session.
func (s *Store) StartCampaign(ctx context.Context, req CampaignStartRequest, inventory CampaignStartInventory, dest Destination) (CampaignStart, error) {
	return s.startCampaign(ctx, req, dest, func(context.Context, pgx.Tx, string, string, string, Destination) (CampaignStartInventory, error) {
		return inventory, nil
	})
}

func (s *Store) startCampaign(ctx context.Context, req CampaignStartRequest, dest Destination, load campaignStartInventoryLoader) (CampaignStart, error) {
	var empty CampaignStart
	if err := validEventDestination(dest); err != nil {
		return empty, err
	}
	if validID(req.RequestID) != nil {
		return empty, failure("INVALID_REQUEST", "stable request UUID required")
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	if req.Staffing, err = s.normalizeCampaignStartStaffing(repo, req.Staffing); err != nil {
		return empty, err
	}
	if !workstreamNamePattern.MatchString(req.Campaign) {
		return empty, failure("INVALID_REQUEST", "campaign must be 1..64 ASCII letters, digits or _.-")
	}
	if len(req.Description) > MaxCampaignDescriptionBytes || !utf8.ValidString(req.Description) || strings.ContainsRune(req.Description, 0) {
		return empty, failure("INVALID_REQUEST", "description must be valid UTF-8, at most 8192 bytes, with no NUL")
	}
	if req.Sensitivity == "" {
		req.Sensitivity = "shareable"
	}
	if req.Sensitivity != "shareable" && req.Sensitivity != "local" {
		return empty, failure("INVALID_REQUEST", "sensitivity must be shareable or local")
	}
	if req.Sensitivity == "local" && !dest.AllowLocal {
		return empty, failure("DESTINATION_PROHIBITED", "hosted destination cannot start a local campaign")
	}
	if req.ExpectedSnapshotID != "" && !campaignStartSnapshotPattern.MatchString(req.ExpectedSnapshotID) {
		return empty, failure("INVALID_REQUEST", "expected_snapshot_id must be a preview snapshot_id")
	}
	if !s.channel.Operator && s.session == nil {
		return empty, failure("INVALID_REQUEST", "starting a campaign requires a registered agent session identity (supply --agent-id and --execution-id, or use --operator)")
	}
	if req.ReplyTo == "" && s.session != nil {
		req.ReplyTo = s.channel.Principal
	}
	if req.ReplyTo != "" {
		if !agentInbox(req.ReplyTo) {
			return empty, failure("INVALID_REQUEST", "reply_to must be an agent session inbox (agent/UUID)")
		}
		if !s.channel.Operator && req.ReplyTo != s.channel.Principal {
			return empty, failure("AUTHORITY_DENIED", "reply_to must be the chief's own session inbox unless an operator starts the campaign")
		}
	}
	input := struct {
		CampaignStartRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	return mutate(ctx, s.eventTransaction(repo), "campaign-start", req.RequestID, input, func(tx pgx.Tx) (CampaignStart, error) {
		// Withdrawal and slot replacement hold this lock. Acquire it
		// before reading inventory so a stale slot cannot be reserved.
		if err := lock(ctx, tx, "campaign-staffing-profile:"+repo); err != nil {
			return empty, err
		}
		rawInv, err := load(ctx, tx, repo, req.Staffing.Project, req.Staffing.Workspace, dest)
		if err != nil {
			return empty, err
		}
		inv, err := normalizeCampaignStartInventory(rawInv)
		if err != nil {
			return empty, err
		}
		var exists bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2)`, repo, req.Campaign).Scan(&exists); err != nil {
			return empty, err
		}
		if exists {
			return empty, failure("VERSION_CONFLICT", "campaign "+req.Campaign+" already exists")
		}
		var openStart string
		err = tx.QueryRow(ctx, `SELECT start_id::text FROM cairn.campaign_start WHERE repo=$1 AND campaign=$2
			AND state IN ('awaiting_lead','lead_unavailable','enrolling','partial')`, repo, req.Campaign).Scan(&openStart)
		if err == nil {
			return empty, failure("VERSION_CONFLICT", "campaign "+req.Campaign+" already has open campaign start "+openStart)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return empty, err
		}
		staffing, err := json.Marshal(req.Staffing)
		if err != nil {
			return empty, err
		}
		startID := uuid.NewString()
		if _, err = tx.Exec(ctx, `INSERT INTO cairn.campaign_start(repo,start_id,campaign,project,workspace,chief,chief_request_id,reply_to,
			description,sensitivity,staffing,state) VALUES($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),NULLIF($9,''),$10,$11,'awaiting_lead')`,
			repo, startID, req.Campaign, req.Staffing.Project, req.Staffing.Workspace, s.channel.Principal, req.RequestID, req.ReplyTo,
			req.Description, req.Sensitivity, staffing); err != nil {
			return empty, err
		}
		m := &campaignStartTx{s: s, ctx: ctx, tx: tx, dest: dest}
		if m.st, err = readCampaignStartTx(ctx, tx, repo, startID, true, true); err != nil {
			return empty, err
		}
		available, _, err := m.availableInventory(inv)
		if err != nil {
			return empty, err
		}
		preview, err := campaignStaffingPreviewTx(ctx, tx, req.Staffing, available.Candidates)
		if err != nil {
			return empty, err
		}
		if req.ExpectedSnapshotID != "" && preview.SnapshotID != req.ExpectedSnapshotID {
			return empty, failure("VERSION_CONFLICT", "staffing preview changed since snapshot "+req.ExpectedSnapshotID+"; preview again")
		}
		plans, err := m.planRoles(preview, available, nil)
		if err != nil {
			return empty, err
		}
		var roles []string
		for _, p := range plans {
			if p.Spec.Role == "lead" && p.Assignment == nil {
				return empty, failure("INVALID_STATE", "the lead role is blocked ("+p.Code+": "+truncateUTF8(p.Detail, 512)+"); adjust staffing or capacity and preview again")
			}
			if err = m.applyPlan(p, 1, 1); err != nil {
				return empty, err
			}
			roles = append(roles, p.Spec.Role)
		}
		// Retain the effective requirement even if an operator later changes the defaults.
		if preview.EffectivePreferences.RequireCrossModelReview && !req.Staffing.Overrides.RequireCrossModelReview {
			if _, err = tx.Exec(ctx, `UPDATE cairn.campaign_start SET staffing=jsonb_set(staffing,'{overrides,require_cross_model_review}','true') WHERE repo=$1 AND start_id=$2`, repo, startID); err != nil {
				return empty, err
			}
		}
		if err = m.recordSelection(1, preview, available, roles); err != nil {
			return empty, err
		}
		if err = m.refreshState(); err != nil {
			return empty, err
		}
		if err = m.notifyLead(); err != nil {
			return empty, err
		}
		return m.finish()
	})
}

// AcceptCampaignStart is the selected lead's decision. Acceptance creates
// the team campaign with the lead as root and enrolls every role whose
// session is known; others enroll as their launches bind.
func (s *Store) AcceptCampaignStart(ctx context.Context, req CampaignStartDecisionRequest, dest Destination) (CampaignStart, error) {
	var empty CampaignStart
	repo, err := s.campaignStartScope(req.Repo, req.RequestID, req.StartID, dest)
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	if !validCampaignStartLine(req.Reason, 1024) {
		return empty, failure("INVALID_REQUEST", "reason must be one line of at most 1024 bytes")
	}
	if req.Decline && strings.TrimSpace(req.Reason) == "" {
		return empty, failure("INVALID_REQUEST", "a decline needs a reason")
	}
	input := struct {
		CampaignStartDecisionRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	return mutate(ctx, s.eventTransaction(repo), "campaign-start-decide", req.RequestID, input, func(tx pgx.Tx) (CampaignStart, error) {
		m, err := s.loadCampaignStartTx(ctx, tx, repo, req.StartID, dest)
		if err != nil {
			return empty, err
		}
		lead, _ := m.st.role("lead")
		if s.session == nil || lead.Principal == "" || s.channel.Principal != lead.Principal {
			return empty, failure("AUTHORITY_DENIED", "only the selected lead can accept or decline, from its own session")
		}
		if m.st.State != CampaignStartAwaitingLead || !campaignRolePending(lead.State) || lead.State == CampaignRoleLaunching {
			return empty, failure("INVALID_STATE", "campaign start is "+m.st.State+" and its lead is "+lead.State)
		}
		if req.Decline {
			if _, err = tx.Exec(ctx, `UPDATE cairn.campaign_start SET declined=array_append(declined,$3) WHERE repo=$1 AND start_id=$2
				AND NOT $3=ANY(declined) AND cardinality(declined)<64`, repo, req.StartID, lead.Principal); err != nil {
				return empty, err
			}
			if err = m.markRole(lead, CampaignRoleDeclined, "declined", req.Reason, "", ""); err != nil {
				return empty, err
			}
			if err = m.refreshState(); err != nil {
				return empty, err
			}
			if err = m.notifyChief("lead declined"); err != nil {
				return empty, err
			}
			return m.finish()
		}
		var exists bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2)`, repo, m.st.Campaign).Scan(&exists); err != nil {
			return empty, err
		}
		if exists {
			return empty, failure("VERSION_CONFLICT", "campaign "+m.st.Campaign+" was created outside this start; cancel the start")
		}
		maxAge, maxComp := DefaultMaxCoordinatorAgeSeconds, DefaultMaxCoordinatorCompactions
		if err = createTeamCampaignTx(ctx, tx, newTeamCampaign{
			Repo: repo, Campaign: m.st.Campaign, RootAgent: lead.Principal, Policy: "warn", Sensitivity: m.st.Sensitivity,
			Description: m.st.Description, RootLabel: lead.RoleLabel, MaxAge: &maxAge, MaxCompactions: &maxComp, Active: true,
			AssignedBy: s.channel.Principal,
		}); err != nil {
			return empty, err
		}
		if _, err = tx.Exec(ctx, `UPDATE cairn.campaign_start SET accepted_by=$3,accepted_execution_id=$4,accepted_at=clock_timestamp()
			WHERE repo=$1 AND start_id=$2`, repo, req.StartID, lead.Principal, s.session.Ref.ExecutionID); err != nil {
			return empty, err
		}
		if err = m.markRole(lead, CampaignRoleEnrolled, "accepted", req.Reason, "", s.session.Ref.ExecutionID); err != nil {
			return empty, err
		}
		if err = m.reload(); err != nil {
			return empty, err
		}
		if err = m.enrollReady(); err != nil {
			return empty, err
		}
		if err = m.refreshState(); err != nil {
			return empty, err
		}
		if err = m.notifyChief("lead accepted"); err != nil {
			return empty, err
		}
		return m.finish()
	})
}

func (s *Store) campaignStartScope(repo, requestID, startID string, dest Destination) (string, error) {
	if err := validEventDestination(dest); err != nil {
		return "", err
	}
	if requestID != "-" && validID(requestID) != nil {
		return "", failure("INVALID_REQUEST", "stable request UUID required")
	}
	if validID(startID) != nil {
		return "", failure("INVALID_REQUEST", "start_id must be a canonical UUID")
	}
	return s.eventScope(repo, "")
}

// RetryCampaignStart re-staffs blocked, failed or declined roles from a new
// preview of only those roles and keeps every other role. Enrolled roles and
// an accepted lead are never replaced. As for StartCampaign, the inventory
// is not part of the request identity.
func (s *Store) RetryCampaignStart(ctx context.Context, req CampaignStartRetryRequest, inventory CampaignStartInventory, dest Destination) (CampaignStart, error) {
	return s.retryCampaignStart(ctx, req, dest, func(context.Context, pgx.Tx, string, string, string, Destination) (CampaignStartInventory, error) {
		return inventory, nil
	})
}

func (s *Store) retryCampaignStart(ctx context.Context, req CampaignStartRetryRequest, dest Destination, load campaignStartInventoryLoader) (CampaignStart, error) {
	var empty CampaignStart
	repo, err := s.campaignStartScope(req.Repo, req.RequestID, req.StartID, dest)
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	if req.Roles, err = normalizeCampaignStartRoles(req.Roles); err != nil {
		return empty, err
	}
	if req.ExpectedSnapshotID != "" && !campaignStartSnapshotPattern.MatchString(req.ExpectedSnapshotID) {
		return empty, failure("INVALID_REQUEST", "expected_snapshot_id must be a preview snapshot_id")
	}
	if req.Staffing != nil {
		staffing, err := s.normalizeCampaignStartStaffing(repo, *req.Staffing)
		if err != nil {
			return empty, err
		}
		req.Staffing = &staffing
	}
	input := struct {
		CampaignStartRetryRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	return mutate(ctx, s.eventTransaction(repo), "campaign-start-retry", req.RequestID, input, func(tx pgx.Tx) (CampaignStart, error) {
		m, err := s.loadCampaignStartTx(ctx, tx, repo, req.StartID, dest)
		if err != nil {
			return empty, err
		}
		if err = m.authorizeSteward(); err != nil {
			return empty, err
		}
		if !campaignStartOpen(m.st.State) {
			return empty, failure("INVALID_STATE", "campaign start is "+m.st.State)
		}
		if err = lock(ctx, tx, "campaign-staffing-profile:"+repo); err != nil {
			return empty, err
		}
		if err = m.failDepartedLead(); err != nil {
			return empty, err
		}
		rawInv, err := load(ctx, tx, repo, m.st.Project, m.st.Workspace, dest)
		if err != nil {
			return empty, err
		}
		inv, err := normalizeCampaignStartInventory(rawInv)
		if err != nil {
			return empty, err
		}
		plan, err := m.retryPlan(req.Roles, req.Staffing, inv)
		if err != nil {
			return empty, err
		}
		preview, err := campaignStaffingPreviewRolesTx(ctx, tx, plan.Staffing, plan.Inventory.Candidates, plan.Roles, plan.KeptModels)
		if err != nil {
			return empty, err
		}
		if req.ExpectedSnapshotID != "" && preview.SnapshotID != req.ExpectedSnapshotID {
			return empty, failure("VERSION_CONFLICT", "staffing preview changed since snapshot "+req.ExpectedSnapshotID+"; preview again")
		}
		plans, err := m.planRoles(preview, plan.Inventory, plan.Roles)
		if err != nil {
			return empty, err
		}
		seq := m.st.SelectionSeq + 1
		for _, p := range plans {
			attempt := 1
			if prev, ok := m.st.role(p.Spec.Role); ok {
				attempt = prev.Attempt + 1
			}
			if err = m.applyPlan(p, seq, attempt); err != nil {
				return empty, err
			}
		}
		if err = m.recordSelection(seq, preview, plan.Inventory, plan.Roles); err != nil {
			return empty, err
		}
		if req.Staffing != nil || preview.EffectivePreferences.RequireCrossModelReview {
			plan.Staffing.Overrides.RequireCrossModelReview = preview.EffectivePreferences.RequireCrossModelReview
			raw, err := json.Marshal(plan.Staffing)
			if err != nil {
				return empty, err
			}
			if _, err = tx.Exec(ctx, `UPDATE cairn.campaign_start SET staffing=$3 WHERE repo=$1 AND start_id=$2`, repo, req.StartID, raw); err != nil {
				return empty, err
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE cairn.campaign_start SET selection_seq=$3 WHERE repo=$1 AND start_id=$2`, repo, req.StartID, seq); err != nil {
			return empty, err
		}
		if err = m.reload(); err != nil {
			return empty, err
		}
		if err = m.enrollReady(); err != nil {
			return empty, err
		}
		if err = m.refreshState(); err != nil {
			return empty, err
		}
		if err = m.notifyLead(); err != nil {
			return empty, err
		}
		if err = m.notifyChief("retried " + strings.Join(plan.Roles, ", ")); err != nil {
			return empty, err
		}
		return m.finish()
	})
}

// CancelCampaignStart ends an open start. It releases pending roles and held
// capacity; an accepted team campaign stays as it is.
func (s *Store) CancelCampaignStart(ctx context.Context, req CampaignStartCancelRequest, dest Destination) (CampaignStart, error) {
	var empty CampaignStart
	repo, err := s.campaignStartScope(req.Repo, req.RequestID, req.StartID, dest)
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	if !validCampaignStartLine(req.Reason, 1024) {
		return empty, failure("INVALID_REQUEST", "reason must be one line of at most 1024 bytes")
	}
	input := struct {
		CampaignStartCancelRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	return mutate(ctx, s.eventTransaction(repo), "campaign-start-cancel", req.RequestID, input, func(tx pgx.Tx) (CampaignStart, error) {
		m, err := s.loadCampaignStartTx(ctx, tx, repo, req.StartID, dest)
		if err != nil {
			return empty, err
		}
		if err = m.authorizeSteward(); err != nil {
			return empty, err
		}
		if !campaignStartOpen(m.st.State) {
			return empty, failure("INVALID_STATE", "campaign start is "+m.st.State)
		}
		for _, r := range m.st.Roles {
			if r.State != CampaignRoleEnrolled && r.State != CampaignRoleReleased {
				if err = m.markRole(r, CampaignRoleReleased, "cancelled", req.Reason, "", ""); err != nil {
					return empty, err
				}
			}
		}
		if err = m.setStartState(CampaignStartCancelled, strings.TrimSpace("cancelled by "+s.channel.Principal+" "+req.Reason)); err != nil {
			return empty, err
		}
		if err = m.reload(); err != nil {
			return empty, err
		}
		if err = m.notifyChief("cancelled"); err != nil {
			return empty, err
		}
		return m.finish()
	})
}

// ReconcileCampaignStart repairs a start after a restart: expired launch
// claims return to planned, known sessions enroll, and a lead whose request
// was never delivered is asked again.
func (s *Store) ReconcileCampaignStart(ctx context.Context, req CampaignStartReconcileRequest, dest Destination) (CampaignStart, error) {
	var empty CampaignStart
	repo, err := s.campaignStartScope(req.Repo, req.RequestID, req.StartID, dest)
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	input := struct {
		CampaignStartReconcileRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	return mutate(ctx, s.eventTransaction(repo), "campaign-start-reconcile", req.RequestID, input, func(tx pgx.Tx) (CampaignStart, error) {
		m, err := s.loadCampaignStartTx(ctx, tx, repo, req.StartID, dest)
		if err != nil {
			return empty, err
		}
		if err = m.authorizeSteward(); err != nil {
			return empty, err
		}
		if !campaignStartOpen(m.st.State) {
			return m.finish()
		}
		if err = m.expireLaunches(); err != nil {
			return empty, err
		}
		if err = m.failDepartedLead(); err != nil {
			return empty, err
		}
		if err = m.releaseHandedOffLead(); err != nil {
			return empty, err
		}
		if err = m.enrollReady(); err != nil {
			return empty, err
		}
		if err = m.refreshState(); err != nil {
			return empty, err
		}
		if m.st.LeadEventID == "" {
			if err = m.notifyLead(); err != nil {
				return empty, err
			}
		}
		if err = m.notifyChief("reconciled"); err != nil {
			return empty, err
		}
		return m.finish()
	})
}

// ReportCampaignStartResult records the root's reviewed campaign result and
// sends the chief the final notice, whose source is that result record.
func (s *Store) ReportCampaignStartResult(ctx context.Context, req CampaignStartResultRequest, dest Destination) (CampaignStart, error) {
	var empty CampaignStart
	repo, err := s.campaignStartScope(req.Repo, req.RequestID, req.StartID, dest)
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	if req.Outcome != "completed" && req.Outcome != "failed" && req.Outcome != "abandoned" {
		return empty, failure("INVALID_REQUEST", "outcome must be completed, failed or abandoned")
	}
	if validID(req.Result.RecordID) != nil || req.Result.Version < 1 {
		return empty, failure("INVALID_REQUEST", "result must be an exact record version reference")
	}
	if req.Summary != "" {
		if err = ValidateEventSummary(req.Summary); err != nil {
			return empty, err
		}
	}
	input := struct {
		CampaignStartResultRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	return mutate(ctx, s.eventTransaction(repo), "campaign-start-result", req.RequestID, input, func(tx pgx.Tx) (CampaignStart, error) {
		m, err := s.loadCampaignStartTx(ctx, tx, repo, req.StartID, dest)
		if err != nil {
			return empty, err
		}
		if !s.channel.Operator && !m.isRoot() {
			return empty, failure("AUTHORITY_DENIED", "only the current campaign root or an operator can report the campaign result")
		}
		if m.st.AcceptedBy == "" || (m.st.State != CampaignStartReady && m.st.State != CampaignStartPartial && m.st.State != CampaignStartEnrolling) {
			return empty, failure("INVALID_STATE", "campaign start is "+m.st.State)
		}
		ref := req.Result
		if err = checkLedgerRefSensitivityTx(ctx, tx, repo, m.st.Sensitivity, dest.AllowLocal, &ref, "result"); err != nil {
			return empty, err
		}
		for _, r := range m.st.Roles {
			if r.State != CampaignRoleEnrolled && r.State != CampaignRoleReleased {
				if err = m.markRole(r, CampaignRoleReleased, "campaign_"+req.Outcome, "", "", ""); err != nil {
					return empty, err
				}
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE cairn.campaign_start SET result_outcome=$3,result_record_id=$4,result_version=$5,
			result_summary=NULLIF($6,''),result_by=$7,result_at=clock_timestamp() WHERE repo=$1 AND start_id=$2`,
			repo, req.StartID, req.Outcome, ref.RecordID, ref.Version, req.Summary, s.channel.Principal); err != nil {
			return empty, err
		}
		if err = m.setStartState(CampaignStartCompleted, "result "+req.Outcome); err != nil {
			return empty, err
		}
		if m.st.ReplyTo != "" {
			summary := req.Summary
			if summary == "" {
				summary = "Campaign " + m.st.Campaign + " result: " + req.Outcome
			}
			// The result and the chief's notice of it commit together: a
			// refused or failed publication rolls the result back, and a
			// retry with the same request ID records and delivers it once.
			if _, err = m.publish(campaignStartNotice{To: m.st.ReplyTo, Summary: summary, Action: "review",
				Supersedes: "campaign-start/" + m.st.StartID + "/progress", Ref: &ref, Required: true}); err != nil {
				return empty, err
			}
		}
		return m.finish()
	})
}
