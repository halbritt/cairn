package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// truncateUTF8 shortens s to at most limit bytes on a rune boundary.
func truncateUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

type CampaignStartLaunchQuery struct {
	Repo       string `json:"repo,omitempty"`
	LauncherID string `json:"launcher_id,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// CampaignStartLaunchItem is one headless role ready for a launcher: a lead
// awaiting acceptance, or any other role of an accepted start.
type CampaignStartLaunchItem struct {
	StartID     string            `json:"start_id"`
	Campaign    string            `json:"campaign"`
	Chief       string            `json:"chief"`
	Sensitivity string            `json:"sensitivity"`
	Project     string            `json:"project,omitempty"`
	Role        CampaignStartRole `json:"role"`
}

type CampaignStartLaunchList struct {
	Repo     string                    `json:"repo"`
	Launches []CampaignStartLaunchItem `json:"launches"`
}

type ClaimCampaignStartLaunchRequest struct {
	RequestID             string `json:"request_id"`
	Repo                  string `json:"repo,omitempty"`
	StartID               string `json:"start_id"`
	Role                  string `json:"role"`
	LeaseSeconds          int    `json:"lease_seconds,omitempty"`
	ExpectedBinding       string `json:"expected_binding,omitempty"`
	ExpectedNativeSession string `json:"expected_native_session,omitempty"`
}

type RenewCampaignStartLaunchRequest struct {
	RequestID    string `json:"request_id"`
	Repo         string `json:"repo,omitempty"`
	StartID      string `json:"start_id"`
	Role         string `json:"role"`
	AttemptID    string `json:"attempt_id"`
	LeaseSeconds int    `json:"lease_seconds,omitempty"`
}

type BindCampaignStartRoleRequest struct {
	RequestID   string `json:"request_id"`
	Repo        string `json:"repo,omitempty"`
	StartID     string `json:"start_id"`
	Role        string `json:"role"`
	AttemptID   string `json:"attempt_id,omitempty"`
	AgentID     string `json:"agent_id"`
	ExecutionID string `json:"execution_id"`
}

type FailCampaignStartRoleRequest struct {
	RequestID string `json:"request_id"`
	Repo      string `json:"repo,omitempty"`
	StartID   string `json:"start_id"`
	Role      string `json:"role"`
	AttemptID string `json:"attempt_id,omitempty"`
	// ExecutionID names the bound session execution whose terminal failure
	// (quota, failed first turn) the driver reports. Required once the role
	// is bound or enrolled, with the bound attempt as AttemptID.
	ExecutionID string `json:"execution_id,omitempty"`
	Code        string `json:"code"`
	Detail      string `json:"detail,omitempty"`
}

// CampaignStartLaunchClaim is the launcher's view after a claim or renewal:
// the start (objective and roster for the launch prompt) and the live claim.
type CampaignStartLaunchClaim struct {
	Start  CampaignStart       `json:"start"`
	Role   string              `json:"role"`
	Launch CampaignStartLaunch `json:"launch"`
}

func campaignStartLeaseTTL(seconds int) (time.Duration, error) {
	if seconds == 0 {
		return DefaultCampaignStartLaunchTTL, nil
	}
	ttl := time.Duration(seconds) * time.Second
	if ttl < MinCampaignStartLaunchTTL || ttl > MaxCampaignStartLaunchTTL {
		return 0, failure("INVALID_REQUEST", "lease_seconds must be 15-900")
	}
	return ttl, nil
}

// campaignStartLauncherOwnerTx returns the principal registered as owner of a
// continuing-role launcher, or "" when no launcher registry is installed or
// the launcher is unknown. The registry (CAIRN-1075) is optional here.
func campaignStartLauncherOwnerTx(ctx context.Context, tx pgx.Tx, repo, launcher string) (string, error) {
	if launcher == "" {
		return "", nil
	}
	var installed bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('cairn.campaign_launcher') IS NOT NULL`).Scan(&installed); err != nil || !installed {
		return "", err
	}
	var owner string
	err := tx.QueryRow(ctx, `SELECT owner FROM cairn.campaign_launcher WHERE repo=$1 AND name=$2`, repo, launcher).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return owner, err
}

// authorizeLauncher admits an operator or the registered owner of the
// continuing-role launcher the role was planned on. Ordinary chiefs request,
// retry and cancel starts, but do not attest host processes or bind sessions.
func (m *campaignStartTx) authorizeLauncher(r CampaignStartRole) error {
	if m.s.channel.Operator {
		return nil
	}
	owner, err := campaignStartLauncherOwnerTx(m.ctx, m.tx, m.st.Repo, r.LauncherID)
	if err != nil {
		return err
	}
	if owner != "" && owner == m.s.channel.Principal {
		return nil
	}
	return failure("AUTHORITY_DENIED", "only an operator or the role's configured launcher owner can drive this launch")
}

// launchable reports whether a headless role may be launched now. The lead
// launches first; every other role waits for acceptance so a declined lead
// never leaves idle sessions behind.
func (m *campaignStartTx) launchable(r CampaignStartRole) bool {
	if r.Mode != "headless" || !campaignStartOpen(m.st.State) {
		return false
	}
	if r.Role == "lead" {
		return m.st.AcceptedBy == "" && m.st.State == CampaignStartAwaitingLead
	}
	return m.st.AcceptedBy != ""
}

func leaseExpired(r CampaignStartRole) bool {
	return r.Launch != nil && !r.Launch.LeaseExpiresAt.After(time.Now())
}

// expireLaunches returns roles whose launch claim lapsed to planned.
func (m *campaignStartTx) expireLaunches() error {
	var expired []CampaignStartRole
	rows, err := m.tx.Query(m.ctx, `SELECT role FROM cairn.campaign_start_role WHERE repo=$1 AND start_id=$2 AND state='launching'
		AND launch_lease_expires_at<=clock_timestamp()`, m.st.Repo, m.st.StartID)
	if err != nil {
		return err
	}
	var names []string
	for rows.Next() {
		var n string
		if err = rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		names = append(names, n)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, n := range names {
		if r, ok := m.st.role(n); ok {
			expired = append(expired, r)
		}
	}
	for _, r := range expired {
		if err = m.markRole(r, CampaignRolePlanned, "launch_lease_expired", "attempt "+r.Launch.AttemptID+" lease lapsed", "", ""); err != nil {
			return err
		}
	}
	return m.reload()
}

// ListCampaignStartLaunches lists headless roles a launcher can claim now:
// planned roles and launching roles whose claim lapsed. Non-operators see
// only starts they requested or roles on launchers they own.
func (s *Store) ListCampaignStartLaunches(ctx context.Context, req CampaignStartLaunchQuery, dest Destination) (CampaignStartLaunchList, error) {
	var empty CampaignStartLaunchList
	if err := validEventDestination(dest); err != nil {
		return empty, err
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return empty, err
	}
	if req.Limit == 0 {
		req.Limit = 25
	}
	if req.Limit < 1 || req.Limit > MaxCampaignStartListLimit {
		return empty, failure("INVALID_REQUEST", "limit must be 1-100")
	}
	if req.LauncherID != "" && !validCampaignStartToken(req.LauncherID, 128) {
		return empty, failure("INVALID_REQUEST", "invalid launcher_id")
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT s.start_id::text FROM cairn.campaign_start_role r
		JOIN cairn.campaign_start s ON s.repo=r.repo AND s.start_id=r.start_id
		WHERE r.repo=$1 AND r.mode='headless' AND ($2='' OR r.launcher_id=$2) AND (s.sensitivity='shareable' OR $3)
		AND (r.state='planned' OR (r.state='launching' AND r.launch_lease_expires_at<=clock_timestamp()))
		AND s.state IN ('awaiting_lead','enrolling','partial')
		AND ((r.role='lead' AND s.accepted_by IS NULL) OR (r.role<>'lead' AND s.accepted_by IS NOT NULL))
		GROUP BY s.start_id, s.ordinal ORDER BY s.ordinal LIMIT $4`, repo, req.LauncherID, dest.AllowLocal, MaxCampaignStartListLimit)
	if err != nil {
		return empty, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return empty, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return empty, err
	}
	out := CampaignStartLaunchList{Repo: repo, Launches: []CampaignStartLaunchItem{}}
	for _, id := range ids {
		st, err := readCampaignStartTx(ctx, tx, repo, id, dest.AllowLocal, false)
		if err != nil {
			return empty, err
		}
		m := &campaignStartTx{s: s, ctx: ctx, tx: tx, dest: dest, st: st}
		for _, r := range st.Roles {
			if len(out.Launches) >= req.Limit {
				break
			}
			if !m.launchable(r) || (req.LauncherID != "" && r.LauncherID != req.LauncherID) ||
				!(r.State == CampaignRolePlanned || (r.State == CampaignRoleLaunching && leaseExpired(r))) {
				continue
			}
			if m.authorizeLauncher(r) != nil {
				continue
			}
			out.Launches = append(out.Launches, CampaignStartLaunchItem{StartID: st.StartID, Campaign: st.Campaign, Chief: st.Chief,
				Sensitivity: st.Sensitivity, Project: st.Project, Role: r})
		}
	}
	return out, tx.Commit(ctx)
}

func (s *Store) loadLaunchRoleTx(ctx context.Context, tx pgx.Tx, repo, startID, role string, dest Destination) (*campaignStartTx, CampaignStartRole, error) {
	m, err := s.loadCampaignStartTx(ctx, tx, repo, startID, dest)
	if err != nil {
		return nil, CampaignStartRole{}, err
	}
	r, ok := m.st.role(role)
	if !ok {
		return nil, r, failure("NOT_FOUND", "campaign start has no role "+role)
	}
	if err = m.authorizeLauncher(r); err != nil {
		return nil, r, err
	}
	return m, r, nil
}

func validateCampaignStartRoleName(role string) error {
	if _, ok := campaignStartRoleSpecFor(role); !ok {
		return failure("INVALID_REQUEST", "role must be lead, builder, reviewer, documentarian or dispatch")
	}
	return nil
}

func (m *campaignStartTx) claimResult(role string) (CampaignStartLaunchClaim, error) {
	st, err := m.finish()
	if err != nil {
		return CampaignStartLaunchClaim{}, err
	}
	r, _ := st.role(role)
	if r.Launch == nil {
		return CampaignStartLaunchClaim{}, failure("INTEGRITY_FAILURE", "claimed role has no launch")
	}
	return CampaignStartLaunchClaim{Start: st, Role: role, Launch: *r.Launch}, nil
}

// ClaimCampaignStartLaunch takes the launch of one headless role for a
// lease. One live claim exists per role; a lapsed claim can be taken over.
func (s *Store) ClaimCampaignStartLaunch(ctx context.Context, req ClaimCampaignStartLaunchRequest, dest Destination) (CampaignStartLaunchClaim, error) {
	var empty CampaignStartLaunchClaim
	repo, err := s.campaignStartScope(req.Repo, req.RequestID, req.StartID, dest)
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	if err = validateCampaignStartRoleName(req.Role); err != nil {
		return empty, err
	}
	ttl, err := campaignStartLeaseTTL(req.LeaseSeconds)
	if err != nil {
		return empty, err
	}
	if (req.ExpectedBinding != "" && !validCampaignStartToken(req.ExpectedBinding, 256)) ||
		(req.ExpectedNativeSession != "" && !validCampaignStartToken(req.ExpectedNativeSession, 256)) {
		return empty, failure("INVALID_REQUEST", "expected_binding and expected_native_session must be 1-256 byte tokens")
	}
	input := struct {
		ClaimCampaignStartLaunchRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	return mutate(ctx, s.eventTransaction(repo), "campaign-start-launch-claim", req.RequestID, input, func(tx pgx.Tx) (CampaignStartLaunchClaim, error) {
		m, r, err := s.loadLaunchRoleTx(ctx, tx, repo, req.StartID, req.Role, dest)
		if err != nil {
			return empty, err
		}
		if !m.launchable(r) {
			return empty, failure("INVALID_STATE", "role "+r.Role+" is not launchable while the start is "+m.st.State)
		}
		if !(r.State == CampaignRolePlanned || (r.State == CampaignRoleLaunching && leaseExpired(r))) {
			return empty, failure("INVALID_STATE", "role "+r.Role+" is "+r.State)
		}
		attempt := uuid.NewString()
		if _, err = tx.Exec(ctx, `UPDATE cairn.campaign_start_role SET state='launching',reason='',detail='',launch_attempt_id=$4,
			launch_claimed_by=$5,launch_claimed_at=clock_timestamp(),launch_lease_expires_at=clock_timestamp()+make_interval(secs=>$6),
			expected_binding=NULLIF($7,''),expected_native_session=NULLIF($8,''),updated_at=clock_timestamp()
			WHERE repo=$1 AND start_id=$2 AND role=$3`, repo, req.StartID, r.Role, attempt, s.channel.Principal, ttl.Seconds(),
			req.ExpectedBinding, req.ExpectedNativeSession); err != nil {
			return empty, err
		}
		reason := "attempt " + attempt
		if r.State == CampaignRoleLaunching {
			reason += " replaces lapsed attempt " + r.Launch.AttemptID
		}
		if err = m.transition(r.Role, r.State, CampaignRoleLaunching, reason); err != nil {
			return empty, err
		}
		return m.claimResult(r.Role)
	})
}

// RenewCampaignStartLaunch extends a live claim. A lapsed or replaced claim
// is refused with STALE_LEASE.
func (s *Store) RenewCampaignStartLaunch(ctx context.Context, req RenewCampaignStartLaunchRequest, dest Destination) (CampaignStartLaunchClaim, error) {
	var empty CampaignStartLaunchClaim
	repo, err := s.campaignStartScope(req.Repo, req.RequestID, req.StartID, dest)
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	if err = validateCampaignStartRoleName(req.Role); err != nil {
		return empty, err
	}
	if validID(req.AttemptID) != nil {
		return empty, failure("INVALID_REQUEST", "attempt_id must be a canonical UUID")
	}
	ttl, err := campaignStartLeaseTTL(req.LeaseSeconds)
	if err != nil {
		return empty, err
	}
	input := struct {
		RenewCampaignStartLaunchRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	return mutate(ctx, s.eventTransaction(repo), "campaign-start-launch-renew", req.RequestID, input, func(tx pgx.Tx) (CampaignStartLaunchClaim, error) {
		m, r, err := s.loadLaunchRoleTx(ctx, tx, repo, req.StartID, req.Role, dest)
		if err != nil {
			return empty, err
		}
		if r.State != CampaignRoleLaunching || r.Launch == nil || r.Launch.AttemptID != req.AttemptID || leaseExpired(r) {
			return empty, failure("STALE_LEASE", "launch attempt is no longer the live claim for role "+r.Role)
		}
		if _, err = tx.Exec(ctx, `UPDATE cairn.campaign_start_role SET launch_lease_expires_at=clock_timestamp()+make_interval(secs=>$4),updated_at=clock_timestamp()
			WHERE repo=$1 AND start_id=$2 AND role=$3`, repo, req.StartID, r.Role, ttl.Seconds()); err != nil {
			return empty, err
		}
		return m.claimResult(r.Role)
	})
}

// checkLaunchAttempt accepts the live attempt (even past its lease while no
// one has replaced it) or, without an attempt, a role nobody claimed.
func checkLaunchAttempt(r CampaignStartRole, attemptID string) error {
	if attemptID == "" {
		if r.State != CampaignRolePlanned {
			return failure("STALE_LEASE", "role "+r.Role+" is "+r.State+"; name its launch attempt")
		}
		return nil
	}
	if r.State != CampaignRoleLaunching || r.Launch == nil || r.Launch.AttemptID != attemptID {
		return failure("STALE_LEASE", "launch attempt is no longer the live claim for role "+r.Role)
	}
	return nil
}

// BindCampaignStartRole records the real session a launch produced. Binding
// the lead asks it to accept; binding another role of an accepted start
// enrolls it at once.
func (s *Store) BindCampaignStartRole(ctx context.Context, req BindCampaignStartRoleRequest, dest Destination) (CampaignStart, error) {
	var empty CampaignStart
	repo, err := s.campaignStartScope(req.Repo, req.RequestID, req.StartID, dest)
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	if err = validateCampaignStartRoleName(req.Role); err != nil {
		return empty, err
	}
	if req.AttemptID != "" && validID(req.AttemptID) != nil {
		return empty, failure("INVALID_REQUEST", "attempt_id must be a canonical UUID")
	}
	if validID(req.AgentID) != nil || validID(req.ExecutionID) != nil {
		return empty, failure("INVALID_REQUEST", "agent_id and execution_id must be canonical UUIDs")
	}
	input := struct {
		BindCampaignStartRoleRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	return mutate(ctx, s.eventTransaction(repo), "campaign-start-launch-bind", req.RequestID, input, func(tx pgx.Tx) (CampaignStart, error) {
		m, r, err := s.loadLaunchRoleTx(ctx, tx, repo, req.StartID, req.Role, dest)
		if err != nil {
			return empty, err
		}
		if r.Mode != "headless" {
			return empty, failure("INVALID_STATE", "role "+r.Role+" is not a headless launch")
		}
		principal := "agent/" + req.AgentID
		if r.State == CampaignRoleBound || r.State == CampaignRoleEnrolled {
			return s.rebindCampaignStartRoleTx(ctx, tx, m, r, req, principal, dest)
		}
		if err = checkLaunchAttempt(r, req.AttemptID); err != nil {
			return empty, err
		}
		if !m.launchable(r) {
			return empty, failure("INVALID_STATE", "role "+r.Role+" is not launchable while the start is "+m.st.State)
		}
		sess, err := campaignStartSessionTx(ctx, tx, repo, req.AgentID, dest.AllowLocal)
		if err != nil {
			return empty, err
		}
		if !sess.Exists {
			return empty, failure("NOT_FOUND", "agent session not found")
		}
		if sess.ExecutionID != req.ExecutionID || !sess.Current {
			return empty, failure("STALE_SESSION", "bind the session's current execution")
		}
		if r.Launch != nil && ((r.Launch.ExpectedBinding != "" && r.Launch.ExpectedBinding != sess.Binding) ||
			(r.Launch.ExpectedNativeSession != "" && r.Launch.ExpectedNativeSession != sess.Native)) {
			return empty, failure("AUTHORITY_DENIED", "session does not match the binding the launch claimed")
		}
		if err = checkCampaignStartSessionDecision(r, sess); err != nil {
			return empty, err
		}
		if code, detail, err := m.sessionAvailability(principal, sess); err != nil {
			return empty, err
		} else if code != "" {
			return empty, failure("VERSION_CONFLICT", detail)
		}
		if detail, err := m.participantConflict(r.Role, principal); err != nil {
			return empty, err
		} else if detail != "" {
			return empty, failure("VERSION_CONFLICT", detail)
		}
		if err = m.markRole(r, CampaignRoleBound, "", "", principal, req.ExecutionID); err != nil {
			return empty, err
		}
		if err = m.reload(); err != nil {
			return empty, err
		}
		if r.Role == "lead" {
			if err = m.notifyLead(); err != nil {
				return empty, err
			}
		} else if err = m.enrollReady(); err != nil {
			return empty, err
		}
		if err = m.refreshState(); err != nil {
			return empty, err
		}
		if r.Role != "lead" {
			if err = m.notifyRootRosterUpdate(r.Role); err != nil {
				return empty, err
			}
		}
		if err = m.notifyChief(r.Role + " bound"); err != nil {
			return empty, err
		}
		return m.finish()
	})
}

func checkCampaignStartSessionWorkspace(roleWS, sessionWS string) error {
	if roleWS == "" {
		return nil
	}
	if sessionWS == "" {
		return failure("VERSION_CONFLICT", "session reports no workspace; the role runs in "+roleWS)
	}
	want, err := resolveStaffingWorkspace(roleWS)
	if err != nil {
		return err
	}
	got, err := resolveStaffingWorkspace(sessionWS)
	if err != nil {
		return failure("VERSION_CONFLICT", "session workspace is not a canonical absolute path")
	}
	if want != got {
		return failure("VERSION_CONFLICT", "session workspace "+sessionWS+" does not match role workspace "+roleWS)
	}
	return nil
}

// checkCampaignStartSessionDecision compares a session with the role's
// staffing decision: the decided harness must be the session's harness and
// the workspace its workspace. A reported model must name the decided model;
// a harness that reports none is not refused for it. Capacity is fixed by the
// claim: only the claimed launcher's owner binds its attempt.
func checkCampaignStartSessionDecision(r CampaignStartRole, sess campaignStartSession) error {
	if r.Harness != "" && !strings.EqualFold(r.Harness, sess.Harness) {
		got := sess.Harness
		if got == "" {
			got = "no harness"
		}
		return failure("VERSION_CONFLICT", "session reports "+got+"; role "+r.Role+" was staffed for harness "+r.Harness)
	}
	if r.Model != "" && sess.Model != "" && !campaignStartModelMatches(r.Model, sess.Model) {
		return failure("VERSION_CONFLICT", "session reports model "+sess.Model+"; role "+r.Role+" was staffed for model "+r.Model)
	}
	return checkCampaignStartSessionWorkspace(r.Workspace, sess.Workspace)
}

// The native hook's model setting is a shared default, not an observation.
// Compare observed identifiers in order, allowing punctuation differences,
// a bracketed context window, and whole-token aliases for short selectors.
func campaignStartModelMatches(decided, reported string) bool {
	if strings.EqualFold(decided, reported) {
		return true
	}
	split := func(v string) []string {
		if i := strings.LastIndexByte(v, '['); i > 0 && strings.HasSuffix(v, "]") {
			window := strings.ToLower(v[i+1 : len(v)-1])
			if len(window) > 1 && strings.ContainsAny(window[len(window)-1:], "km") && strings.Trim(window[:len(window)-1], "0123456789") == "" {
				v = v[:i]
			}
		}
		return strings.FieldsFunc(strings.ToLower(v), func(c rune) bool { return !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') })
	}
	want, have := split(decided), split(reported)
	if len(want) == 1 {
		return slices.Contains(have, want[0])
	}
	return len(want) > 0 && slices.Equal(want, have)
}

// rebindCampaignStartRoleTx allows an authorized launcher owner or operator to
// idempotently refresh a bound or enrolled headless role's execution_id after
// a host restart or single-turn resume without resetting the role state. It
// never changes the team: a member the root removed releases the role.
func (s *Store) rebindCampaignStartRoleTx(ctx context.Context, tx pgx.Tx, m *campaignStartTx, r CampaignStartRole, req BindCampaignStartRoleRequest, principal string, dest Destination) (CampaignStart, error) {
	var empty CampaignStart
	if !campaignStartOpen(m.st.State) && m.st.State != CampaignStartReady {
		return empty, failure("INVALID_STATE", "campaign start is "+m.st.State)
	}
	if req.AttemptID == "" || r.boundAttemptID == "" || req.AttemptID != r.boundAttemptID {
		return empty, failure("STALE_LEASE", "launch attempt does not match the bound attempt for role "+r.Role)
	}
	if r.Principal != principal {
		return empty, failure("VERSION_CONFLICT", "role "+r.Role+" is already bound to "+r.Principal)
	}
	sess, err := campaignStartSessionTx(ctx, tx, m.st.Repo, req.AgentID, dest.AllowLocal)
	if err != nil {
		return empty, err
	}
	if !sess.Exists {
		return empty, failure("NOT_FOUND", "agent session not found")
	}
	if sess.ExecutionID != req.ExecutionID || !sess.Current {
		return empty, failure("STALE_SESSION", "bind the session's current execution")
	}
	if (r.expectedBinding != "" && r.expectedBinding != sess.Binding) ||
		(r.expectedNativeSession != "" && r.expectedNativeSession != sess.Native) {
		return empty, failure("AUTHORITY_DENIED", "session does not match the binding the launch claimed")
	}
	if err = checkCampaignStartSessionDecision(r, sess); err != nil {
		return empty, err
	}
	// A rebind moves only the role's execution. The team stays as the root
	// left it: a rebind never reactivates, relabels or re-roles a member.
	if r.State == CampaignRoleEnrolled && r.Role != "lead" && m.st.AcceptedBy != "" {
		var active bool
		err = tx.QueryRow(ctx, `SELECT active FROM cairn.agent_team_member WHERE repo=$1 AND campaign=$2 AND member=$3`,
			m.st.Repo, m.st.Campaign, r.Principal).Scan(&active)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return empty, err
		}
		if !active {
			// The root removed (or replaced) the member: the start's role
			// is over, and the launcher retires the session.
			if err = m.markRole(r, CampaignRoleReleased, "membership_revoked", "the campaign root removed "+r.Principal+" from the team", "", ""); err != nil {
				return empty, err
			}
			if err = m.refreshState(); err != nil {
				return empty, err
			}
			if err = m.notifyChief(r.Role + " released: membership revoked by the campaign root"); err != nil {
				return empty, err
			}
			return m.finish()
		}
		if isSpecialRole(r.TeamRole) {
			// A special role the session still holds follows its new
			// execution, so current-execution fencing keeps working.
			tag, err := tx.Exec(ctx, `UPDATE cairn.campaign_role_binding SET holder_execution_id=$5::uuid,revision=revision+1,updated_at=clock_timestamp()
				WHERE repo=$1 AND campaign=$2 AND role_name=$3 AND holder_principal=$4 AND binding_active AND holder_execution_id IS DISTINCT FROM $5::uuid`,
				m.st.Repo, m.st.Campaign, r.TeamRole, r.Principal, req.ExecutionID)
			if err != nil {
				return empty, err
			}
			if tag.RowsAffected() > 0 {
				if err = touchSpecialRoleCampaignTx(ctx, tx, m.st.Repo, m.st.Campaign); err != nil {
					return empty, err
				}
			}
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE cairn.campaign_start_role SET execution_id=$4::uuid,updated_at=clock_timestamp()
		WHERE repo=$1 AND start_id=$2 AND role=$3`, m.st.Repo, req.StartID, r.Role, req.ExecutionID); err != nil {
		return empty, err
	}
	if r.ExecutionID != req.ExecutionID {
		if err = m.transition(r.Role, r.State, r.State, "rebound execution "+req.ExecutionID); err != nil {
			return empty, err
		}
	}
	return m.finish()
}

// FailCampaignStartRole records a launch that cannot produce a session, or
// the terminal failure of the session it bound. The role releases its
// capacity; the chief or root retries it.
func (s *Store) FailCampaignStartRole(ctx context.Context, req FailCampaignStartRoleRequest, dest Destination) (CampaignStart, error) {
	var empty CampaignStart
	repo, err := s.campaignStartScope(req.Repo, req.RequestID, req.StartID, dest)
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	if err = validateCampaignStartRoleName(req.Role); err != nil {
		return empty, err
	}
	if req.AttemptID != "" && validID(req.AttemptID) != nil {
		return empty, failure("INVALID_REQUEST", "attempt_id must be a canonical UUID")
	}
	if req.ExecutionID != "" && validID(req.ExecutionID) != nil {
		return empty, failure("INVALID_REQUEST", "execution_id must be a canonical UUID")
	}
	if !validCampaignStartToken(req.Code, 64) || strings.ContainsAny(req.Code, "/") {
		return empty, failure("INVALID_REQUEST", "code must be a 1-64 byte token")
	}
	if !validCampaignStartText(req.Detail, maxCampaignStartDetailBytes) {
		return empty, failure("INVALID_REQUEST", "detail must be valid UTF-8 of at most 2048 bytes")
	}
	input := struct {
		FailCampaignStartRoleRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	return mutate(ctx, s.eventTransaction(repo), "campaign-start-launch-fail", req.RequestID, input, func(tx pgx.Tx) (CampaignStart, error) {
		m, r, err := s.loadLaunchRoleTx(ctx, tx, repo, req.StartID, req.Role, dest)
		if err != nil {
			return empty, err
		}
		if r.Mode != "headless" {
			return empty, failure("INVALID_STATE", "role "+r.Role+" is not a headless launch")
		}
		if r.State == CampaignRoleBound || r.State == CampaignRoleEnrolled {
			return m.failBoundRole(r, req)
		}
		if err = checkLaunchAttempt(r, req.AttemptID); err != nil {
			return empty, err
		}
		if err = m.markRole(r, CampaignRoleFailed, req.Code, req.Detail, "", ""); err != nil {
			return empty, err
		}
		if err = m.refreshState(); err != nil {
			return empty, err
		}
		if err = m.notifyChief(r.Role + " launch failed"); err != nil {
			return empty, err
		}
		return m.finish()
	})
}

// failBoundRole records the terminal failure of a session a launch already
// bound: quota exhaustion or a failed first turn. Only the driver of the
// role's current attempt and execution can report it. A newer execution of
// the session, rebound into the role or registered and not yet rebound,
// keeps the role. The failed member leaves the team unless it is the
// campaign root: moving the root stays with the coordinator handoff policy.
func (m *campaignStartTx) failBoundRole(r CampaignStartRole, req FailCampaignStartRoleRequest) (CampaignStart, error) {
	var empty CampaignStart
	if !campaignStartOpen(m.st.State) && m.st.State != CampaignStartReady {
		return empty, failure("INVALID_STATE", "campaign start is "+m.st.State)
	}
	if req.AttemptID == "" || r.boundAttemptID == "" || req.AttemptID != r.boundAttemptID {
		return empty, failure("STALE_LEASE", "launch attempt does not match the bound attempt for role "+r.Role)
	}
	if req.ExecutionID == "" {
		return empty, failure("INVALID_REQUEST", "execution_id is required to fail bound role "+r.Role)
	}
	// The session's newest execution holds the role: the bound one, or a
	// restart registered under the same attempt and not yet rebound. The
	// row lock orders this report against a concurrent re-registration.
	// The registry read is a guard, not a read for the caller, so a local
	// session's newer execution keeps the role as well.
	sess, err := campaignStartSessionTx(m.ctx, m.tx, m.st.Repo, strings.TrimPrefix(r.Principal, "agent/"), true)
	if err != nil {
		return empty, err
	}
	current := r.ExecutionID
	if sess.Exists {
		current = sess.ExecutionID
	}
	if req.ExecutionID != current {
		return empty, failure("STALE_SESSION", "execution "+req.ExecutionID+" is not the current execution of role "+r.Role)
	}
	root := r.Principal != "" && r.Principal == m.root
	if r.State == CampaignRoleEnrolled && !root {
		if err = m.retireMember(r); err != nil {
			return empty, err
		}
	}
	if err = m.markRole(r, CampaignRoleFailed, req.Code, req.Detail, "", ""); err != nil {
		return empty, err
	}
	if err = m.reload(); err != nil {
		return empty, err
	}
	if err = m.releaseHandedOffLead(); err != nil {
		return empty, err
	}
	// A ready start reopens: the role is missing again and can be retried.
	if m.st.State == CampaignStartReady {
		m.st.State = CampaignStartPartial
		state, reason := m.aggregate()
		m.st.State = CampaignStartReady
		if err = m.setStartState(state, reason); err != nil {
			return empty, err
		}
	} else if err = m.refreshState(); err != nil {
		return empty, err
	}
	if r.Role != "lead" && !root {
		if err = m.notifyRootRosterUpdate(r.Role); err != nil {
			return empty, err
		}
	}
	headline := r.Role + " session failed (" + req.Code + ")"
	if root {
		headline += "; the campaign root needs a coordinator handoff"
	}
	// A failed session always needs the chief's (or root's) decision: retry
	// the role, or hand off the root.
	if err = m.notifyChiefAction(headline, "decide"); err != nil {
		return empty, err
	}
	return m.finish()
}

// retireMember deactivates the team member a failed role enrolled while it
// still holds that role. The start enrolled it under the root's acceptance,
// so it retires exactly that member and nothing else; the campaign root is
// never retired here.
func (m *campaignStartTx) retireMember(r CampaignStartRole) error {
	if m.st.AcceptedBy == "" || r.Principal == "" || r.Principal == m.root {
		return nil
	}
	var role string
	err := m.tx.QueryRow(m.ctx, `SELECT role FROM cairn.agent_team_member WHERE repo=$1 AND campaign=$2 AND member=$3 AND active`,
		m.st.Repo, m.st.Campaign, r.Principal).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if role != r.TeamRole {
		return nil
	}
	var expectedRev int64
	if isSpecialRole(r.TeamRole) {
		b, err := loadSpecialRoleBindingTx(m.ctx, m.tx, m.st.Repo, m.st.Campaign, r.TeamRole, true, true)
		if err != nil {
			return err
		}
		if b == nil || b.Holder != r.Principal {
			return nil
		}
		expectedRev = b.Revision
	}
	nested, err := m.tx.Begin(m.ctx)
	if err != nil {
		return err
	}
	inactive := false
	if _, err = m.s.setTeamMemberTx(m.ctx, nested, SetTeamMemberRequest{
		Repo: m.st.Repo, Campaign: m.st.Campaign, Member: r.Principal, Active: &inactive, ExpectedBindingRevision: expectedRev,
	}, m.dest, teamActor{Principal: m.s.channel.Principal, Operator: m.s.channel.Operator, RootDelegated: true}); err != nil {
		_ = nested.Rollback(m.ctx)
		return err
	}
	if err = nested.Commit(m.ctx); err != nil {
		return err
	}
	m.changed = true
	return nil
}

// releaseHandedOffLead closes a failed lead of an accepted start once a
// coordinator handoff has moved the campaign root to another session. The
// team has a root again, so the start no longer waits for its lead; a
// launcher or the chief never moves the root itself.
func (m *campaignStartTx) releaseHandedOffLead() error {
	lead, ok := m.st.role("lead")
	if !ok || m.st.AcceptedBy == "" || lead.State != CampaignRoleFailed || m.root == "" || m.root == lead.Principal {
		return nil
	}
	if err := m.markRole(lead, CampaignRoleReleased, "root_handed_off", "campaign root is now "+m.root, "", ""); err != nil {
		return err
	}
	return m.reload()
}
