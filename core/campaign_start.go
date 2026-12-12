package core

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// CampaignStartSchema names the wire shape of a durable campaign start.
const CampaignStartSchema = "cairn.campaign-start/1"

const (
	MaxCampaignStartSnapshotBytes  = 262144
	MaxCampaignStartTransitions    = 256
	MaxCampaignStartListLimit      = 100
	DefaultCampaignStartLaunchTTL  = 120 * time.Second
	MinCampaignStartLaunchTTL      = 15 * time.Second
	MaxCampaignStartLaunchTTL      = 900 * time.Second
	maxCampaignStartReasonBytes    = 128
	maxCampaignStartDetailBytes    = 2048
	maxCampaignStartObjectiveBytes = 2048
)

// Start states. Open states keep the campaign name reserved.
const (
	CampaignStartAwaitingLead    = "awaiting_lead"
	CampaignStartLeadUnavailable = "lead_unavailable"
	CampaignStartEnrolling       = "enrolling"
	CampaignStartReady           = "ready"
	CampaignStartPartial         = "partial"
	CampaignStartCancelled       = "cancelled"
	CampaignStartCompleted       = "completed"
)

// Role states.
const (
	CampaignRoleBlocked   = "blocked"
	CampaignRolePlanned   = "planned"
	CampaignRoleLaunching = "launching"
	CampaignRoleBound     = "bound"
	CampaignRoleEnrolled  = "enrolled"
	CampaignRoleFailed    = "failed"
	CampaignRoleDeclined  = "declined"
	CampaignRoleReleased  = "released"
)

// campaignStartRoleSpec maps a staffing role onto the team hierarchy. Dispatch
// is opt-in. Once requested, it counts toward readiness like every other role.
type campaignStartRoleSpec struct {
	Role, TeamRole, Label string
	Required              bool
}

var campaignStartRoleSpecs = []campaignStartRoleSpec{
	{Role: "lead", TeamRole: "root", Label: "lead", Required: true},
	{Role: "builder", TeamRole: "worker", Label: "builder", Required: true},
	{Role: "reviewer", TeamRole: "worker", Label: "independent reviewer", Required: true},
	{Role: "documentarian", TeamRole: "documentarian", Label: "documentarian", Required: true},
	{Role: "dispatch", TeamRole: "dispatch", Label: "dispatch", Required: true},
}

func campaignStartRoleSpecFor(role string) (campaignStartRoleSpec, bool) {
	for _, spec := range campaignStartRoleSpecs {
		if spec.Role == role {
			return spec, true
		}
	}
	return campaignStartRoleSpec{}, false
}

// CampaignStartTarget says how the start reaches one inventory candidate.
// An existing target names a registered session; a headless target names the
// continuing-role launcher that will create one.
type CampaignStartTarget struct {
	Mode       string `json:"mode"`
	AgentID    string `json:"agent_id,omitempty"`
	LauncherID string `json:"launcher_id,omitempty"`
	Workspace  string `json:"workspace,omitempty"`
}

// CampaignStartInventory is trusted server-side launch inventory. It is a
// separate argument to the start methods and never part of requester JSON.
type CampaignStartInventory struct {
	Candidates []CampaignStaffingCandidate    `json:"candidates"`
	Targets    map[string]CampaignStartTarget `json:"targets"`
}

type CampaignStartRequest struct {
	RequestID          string                  `json:"request_id"`
	Repo               string                  `json:"repo,omitempty"`
	Campaign           string                  `json:"campaign"`
	Description        string                  `json:"description,omitempty"`
	Sensitivity        string                  `json:"sensitivity,omitempty"`
	Staffing           CampaignStaffingRequest `json:"staffing"`
	ExpectedSnapshotID string                  `json:"expected_snapshot_id,omitempty"`
	ReplyTo            string                  `json:"reply_to,omitempty"`
}

type CampaignStartDecisionRequest struct {
	RequestID string `json:"request_id"`
	Repo      string `json:"repo,omitempty"`
	StartID   string `json:"start_id"`
	Decline   bool   `json:"decline,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type CampaignStartRetryRequest struct {
	RequestID          string                   `json:"request_id"`
	Repo               string                   `json:"repo,omitempty"`
	StartID            string                   `json:"start_id"`
	Roles              []string                 `json:"roles,omitempty"`
	Staffing           *CampaignStaffingRequest `json:"staffing,omitempty"`
	ExpectedSnapshotID string                   `json:"expected_snapshot_id,omitempty"`
}

type CampaignStartCancelRequest struct {
	RequestID string `json:"request_id"`
	Repo      string `json:"repo,omitempty"`
	StartID   string `json:"start_id"`
	Reason    string `json:"reason,omitempty"`
}

type CampaignStartReconcileRequest struct {
	RequestID string `json:"request_id"`
	Repo      string `json:"repo,omitempty"`
	StartID   string `json:"start_id"`
}

type CampaignStartResultRequest struct {
	RequestID string           `json:"request_id"`
	Repo      string           `json:"repo,omitempty"`
	StartID   string           `json:"start_id"`
	Outcome   string           `json:"outcome"`
	Result    RecordVersionRef `json:"result"`
	Summary   string           `json:"summary,omitempty"`
}

type GetCampaignStartRequest struct {
	Repo     string `json:"repo,omitempty"`
	StartID  string `json:"start_id,omitempty"`
	Campaign string `json:"campaign,omitempty"`
	// Snapshots includes each decision snapshot's preview and inventory.
	Snapshots bool `json:"snapshots,omitempty"`
}

type ListCampaignStartsRequest struct {
	Repo  string `json:"repo,omitempty"`
	Chief string `json:"chief,omitempty"`
	State string `json:"state,omitempty"`
	After int64  `json:"after,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

type CampaignStartCapacityRequest struct {
	Repo string `json:"repo,omitempty"`
}

// CampaignStartLaunch is the live claim on a headless role launch.
type CampaignStartLaunch struct {
	AttemptID             string    `json:"attempt_id"`
	ClaimedBy             string    `json:"claimed_by"`
	ClaimedAt             time.Time `json:"claimed_at"`
	LeaseExpiresAt        time.Time `json:"lease_expires_at"`
	ExpectedBinding       string    `json:"expected_binding,omitempty"`
	ExpectedNativeSession string    `json:"expected_native_session,omitempty"`
}

type CampaignStartRole struct {
	Role                  string               `json:"role"`
	TeamRole              string               `json:"team_role"`
	RoleLabel             string               `json:"role_label"`
	Required              bool                 `json:"required"`
	State                 string               `json:"state"`
	Reason                string               `json:"reason,omitempty"`
	Detail                string               `json:"detail,omitempty"`
	Mode                  string               `json:"mode,omitempty"`
	CandidateID           string               `json:"candidate_id,omitempty"`
	CapacityKey           string               `json:"capacity_key,omitempty"`
	RouteID               string               `json:"route_id,omitempty"`
	Harness               string               `json:"harness,omitempty"`
	Model                 string               `json:"model,omitempty"`
	LauncherID            string               `json:"launcher_id,omitempty"`
	Workspace             string               `json:"workspace,omitempty"`
	SelectionSeq          int                  `json:"selection_seq"`
	Attempt               int                  `json:"attempt"`
	Principal             string               `json:"principal,omitempty"`
	ExecutionID           string               `json:"execution_id,omitempty"`
	SessionCurrent        bool                 `json:"session_current"`
	Launch                *CampaignStartLaunch `json:"launch,omitempty"`
	EnrolledAt            *time.Time           `json:"enrolled_at,omitempty"`
	UpdatedAt             time.Time            `json:"updated_at"`
	boundAttemptID        string
	expectedBinding       string
	expectedNativeSession string
}

type CampaignStartSelection struct {
	Seq        int             `json:"seq"`
	SnapshotID string          `json:"snapshot_id"`
	Roles      []string        `json:"roles"`
	SelectedBy string          `json:"selected_by"`
	CreatedAt  time.Time       `json:"created_at"`
	Snapshot   json.RawMessage `json:"snapshot,omitempty"`
	Inventory  json.RawMessage `json:"inventory,omitempty"`
}

type CampaignStartTransition struct {
	Seq       int       `json:"seq"`
	Actor     string    `json:"actor"`
	Role      string    `json:"role,omitempty"`
	From      string    `json:"from,omitempty"`
	To        string    `json:"to"`
	Reason    string    `json:"reason,omitempty"`
	EventID   string    `json:"event_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type CampaignStartResult struct {
	Outcome    string           `json:"outcome"`
	Result     RecordVersionRef `json:"result"`
	Summary    string           `json:"summary,omitempty"`
	ReportedBy string           `json:"reported_by"`
	ReportedAt time.Time        `json:"reported_at"`
}

type CampaignStart struct {
	Schema              string                  `json:"schema"`
	Repo                string                  `json:"repo"`
	StartID             string                  `json:"start_id"`
	Ordinal             int64                   `json:"ordinal"`
	Campaign            string                  `json:"campaign"`
	Project             string                  `json:"project,omitempty"`
	Workspace           string                  `json:"workspace,omitempty"`
	Chief               string                  `json:"chief"`
	ChiefRequestID      string                  `json:"chief_request_id"`
	ReplyTo             string                  `json:"reply_to,omitempty"`
	Description         string                  `json:"description,omitempty"`
	Sensitivity         string                  `json:"sensitivity"`
	Staffing            CampaignStaffingRequest `json:"staffing"`
	State               string                  `json:"state"`
	StateReason         string                  `json:"state_reason,omitempty"`
	Open                bool                    `json:"open"`
	AcceptedBy          string                  `json:"accepted_by,omitempty"`
	AcceptedExecutionID string                  `json:"accepted_execution_id,omitempty"`
	AcceptedAt          *time.Time              `json:"accepted_at,omitempty"`
	SnapshotID          string                  `json:"snapshot_id"`
	SelectionSeq        int                     `json:"selection_seq"`
	LeadEventID         string                  `json:"lead_event_id,omitempty"`
	LastEventID         string                  `json:"last_event_id,omitempty"`
	// Declined lists sessions that declined this start; retries skip them.
	Declined    []string                  `json:"declined,omitempty"`
	Result      *CampaignStartResult      `json:"result,omitempty"`
	Roles       []CampaignStartRole       `json:"roles"`
	Selections  []CampaignStartSelection  `json:"selections,omitempty"`
	Transitions []CampaignStartTransition `json:"transitions,omitempty"`
	Revision    int64                     `json:"revision"`
	CreatedAt   time.Time                 `json:"created_at"`
	UpdatedAt   time.Time                 `json:"updated_at"`
}

type CampaignStartPage struct {
	Repo      string          `json:"repo"`
	Starts    []CampaignStart `json:"starts"`
	NextAfter int64           `json:"next_after,omitempty"`
	More      bool            `json:"more"`
}

type CampaignStartCapacityHold struct {
	CapacityKey string `json:"capacity_key"`
	StartID     string `json:"start_id,omitempty"`
	Campaign    string `json:"campaign,omitempty"`
	Role        string `json:"role"`
	State       string `json:"state"`
}

type CampaignStartCapacity struct {
	Repo  string                      `json:"repo"`
	Holds []CampaignStartCapacityHold `json:"holds"`
}

func campaignStartOpen(state string) bool {
	return state == CampaignStartAwaitingLead || state == CampaignStartLeadUnavailable ||
		state == CampaignStartEnrolling || state == CampaignStartPartial
}

func campaignRolePending(state string) bool {
	return state == CampaignRolePlanned || state == CampaignRoleLaunching || state == CampaignRoleBound
}

func campaignRoleRetryable(state string) bool {
	return state == CampaignRoleBlocked || state == CampaignRoleFailed || state == CampaignRoleDeclined
}

func validCampaignStartToken(v string, limit int) bool {
	if v == "" || len(v) > limit || !utf8.ValidString(v) {
		return false
	}
	return !strings.ContainsFunc(v, func(r rune) bool { return r <= ' ' || r == 0x7f })
}

func validCampaignStartText(v string, limit int) bool {
	return len(v) <= limit && utf8.ValidString(v) && !strings.ContainsRune(v, 0)
}

func validCampaignStartLine(v string, limit int) bool {
	return validCampaignStartText(v, limit) && !strings.ContainsAny(v, "\r\n")
}

func validCampaignWorkspace(v string) bool {
	return v == "" || (filepath.IsAbs(v) && filepath.Clean(v) == v && validCampaignStartText(v, 4096))
}

// agentInbox reports whether p names one registered session inbox.
func agentInbox(p string) bool {
	id, ok := strings.CutPrefix(p, "agent/")
	return ok && validID(id) == nil
}

// campaignLauncherCandidateName returns the registry launcher a launcher
// candidate ID names. The inventory loader builds launcher:NAME for a
// launcher and launcher:NAME:SLOT for one of its capacity slots.
func campaignLauncherCandidateName(id string) (string, bool) {
	rest, ok := strings.CutPrefix(id, "launcher:")
	if !ok {
		return "", false
	}
	name, _, _ := strings.Cut(rest, ":")
	return name, true
}

// normalizeCampaignStartInventory validates the trusted inventory shape the
// start relies on. Sol's resolver validates the candidates themselves.
func normalizeCampaignStartInventory(inv CampaignStartInventory) (CampaignStartInventory, error) {
	if len(inv.Candidates) > 256 {
		return inv, failure("BUDGET_REFUSED", "campaign start inventory exceeds 256 candidates")
	}
	ids := make(map[string]bool, len(inv.Candidates))
	for _, c := range inv.Candidates {
		ids[c.ID] = true
	}
	out := CampaignStartInventory{Candidates: inv.Candidates, Targets: make(map[string]CampaignStartTarget, len(inv.Targets))}
	if out.Candidates == nil {
		out.Candidates = []CampaignStaffingCandidate{}
	}
	for id, t := range inv.Targets {
		if !ids[id] {
			return inv, failure("INVALID_REQUEST", "inventory target names an unknown candidate")
		}
		switch t.Mode {
		case "existing":
			if validID(t.AgentID) != nil || t.LauncherID != "" {
				return inv, failure("INVALID_REQUEST", "an existing target names exactly one agent session UUID")
			}
		case "headless":
			if t.AgentID != "" || !validCampaignStartToken(t.LauncherID, 128) {
				return inv, failure("INVALID_REQUEST", "a headless target names exactly one launcher")
			}
		default:
			return inv, failure("INVALID_REQUEST", "inventory target mode must be existing or headless")
		}
		if !validCampaignWorkspace(t.Workspace) {
			return inv, failure("INVALID_REQUEST", "inventory target workspace must be a canonical absolute path")
		}
		if name, ok := campaignLauncherCandidateName(id); ok && (t.Mode != "headless" || t.LauncherID != name) {
			return inv, failure("INVALID_REQUEST", "launcher candidate "+id+" must be a headless target of launcher "+name)
		}
		out.Targets[id] = t
	}
	return out, nil
}

const campaignStartColumns = `s.repo,s.start_id::text,s.ordinal,s.campaign,s.project,s.workspace,s.chief,s.chief_request_id::text,
	COALESCE(s.reply_to,''),COALESCE(s.description,''),s.sensitivity,s.staffing,s.state,s.state_reason,
	COALESCE(s.accepted_by,''),COALESCE(s.accepted_execution_id::text,''),s.accepted_at,s.selection_seq,
	COALESCE(s.lead_event_id::text,''),COALESCE(s.last_event_id::text,''),
	COALESCE(s.result_outcome,''),COALESCE(s.result_record_id::text,''),COALESCE(s.result_version,0),
	COALESCE(s.result_summary,''),COALESCE(s.result_by,''),s.result_at,s.declined,s.revision,s.created_at,s.updated_at,
	COALESCE((SELECT x.snapshot_id FROM cairn.campaign_start_selection x WHERE x.repo=s.repo AND x.start_id=s.start_id ORDER BY x.seq DESC LIMIT 1),'')`

func scanCampaignStart(row pgx.Row) (CampaignStart, error) {
	var st CampaignStart
	var staffing []byte
	var outcome, resultID, resultSummary, resultBy string
	var resultVersion int
	var resultAt *time.Time
	err := row.Scan(&st.Repo, &st.StartID, &st.Ordinal, &st.Campaign, &st.Project, &st.Workspace, &st.Chief, &st.ChiefRequestID,
		&st.ReplyTo, &st.Description, &st.Sensitivity, &staffing, &st.State, &st.StateReason,
		&st.AcceptedBy, &st.AcceptedExecutionID, &st.AcceptedAt, &st.SelectionSeq,
		&st.LeadEventID, &st.LastEventID, &outcome, &resultID, &resultVersion, &resultSummary, &resultBy, &resultAt,
		&st.Declined, &st.Revision, &st.CreatedAt, &st.UpdatedAt, &st.SnapshotID)
	if err != nil {
		return st, err
	}
	if err = json.Unmarshal(staffing, &st.Staffing); err != nil {
		return st, err
	}
	st.Schema = CampaignStartSchema
	st.Open = campaignStartOpen(st.State)
	if outcome != "" && resultAt != nil {
		st.Result = &CampaignStartResult{Outcome: outcome, Result: RecordVersionRef{RecordID: resultID, Version: resultVersion},
			Summary: resultSummary, ReportedBy: resultBy, ReportedAt: *resultAt}
	}
	return st, nil
}

const campaignStartRoleColumns = `r.role,r.team_role,r.role_label,r.required,r.state,r.reason,r.detail,COALESCE(r.mode,''),
	COALESCE(r.candidate_id,''),COALESCE(r.capacity_key,''),COALESCE(r.route_id,''),COALESCE(r.harness,''),COALESCE(r.model,''),
	COALESCE(r.launcher_id,''),COALESCE(r.workspace,''),r.selection_seq,r.attempt,COALESCE(r.principal,''),COALESCE(r.execution_id::text,''),
	COALESCE(r.launch_attempt_id::text,''),COALESCE(r.launch_claimed_by,''),r.launch_claimed_at,r.launch_lease_expires_at,
	COALESCE(r.expected_binding,''),COALESCE(r.expected_native_session,''),COALESCE(r.bound_attempt_id::text,''),r.enrolled_at,r.updated_at,
	COALESCE((SELECT NOT a.stopped AND a.expires_at>clock_timestamp()
		AND a.database_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)
		FROM cairn.agent_session a WHERE a.repo=r.repo AND 'agent/'||a.agent_id::text=r.principal),false)`

func scanCampaignStartRole(row pgx.Row) (CampaignStartRole, error) {
	var r CampaignStartRole
	var attemptID, claimedBy, binding, native string
	var claimedAt, leaseAt *time.Time
	err := row.Scan(&r.Role, &r.TeamRole, &r.RoleLabel, &r.Required, &r.State, &r.Reason, &r.Detail, &r.Mode,
		&r.CandidateID, &r.CapacityKey, &r.RouteID, &r.Harness, &r.Model, &r.LauncherID, &r.Workspace,
		&r.SelectionSeq, &r.Attempt, &r.Principal, &r.ExecutionID, &attemptID, &claimedBy, &claimedAt, &leaseAt,
		&binding, &native, &r.boundAttemptID, &r.EnrolledAt, &r.UpdatedAt, &r.SessionCurrent)
	if err != nil {
		return r, err
	}
	r.expectedBinding = binding
	r.expectedNativeSession = native
	if attemptID != "" && claimedAt != nil && leaseAt != nil {
		r.Launch = &CampaignStartLaunch{AttemptID: attemptID, ClaimedBy: claimedBy, ClaimedAt: *claimedAt, LeaseExpiresAt: *leaseAt,
			ExpectedBinding: binding, ExpectedNativeSession: native}
	}
	return r, nil
}

func loadCampaignStartRolesTx(ctx context.Context, tx pgx.Tx, repo, startID string) ([]CampaignStartRole, error) {
	rows, err := tx.Query(ctx, `SELECT `+campaignStartRoleColumns+` FROM cairn.campaign_start_role r
		WHERE r.repo=$1 AND r.start_id=$2
		ORDER BY array_position(ARRAY['lead','builder','reviewer','documentarian','dispatch'], r.role)`, repo, startID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CampaignStartRole{}
	for rows.Next() {
		r, err := scanCampaignStartRole(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// readCampaignStartTx reads one start visible to dest. forUpdate locks the
// start row; every writer also holds the collection event lock.
func readCampaignStartTx(ctx context.Context, tx pgx.Tx, repo, startID string, allowLocal, forUpdate bool) (CampaignStart, error) {
	q := `SELECT ` + campaignStartColumns + ` FROM cairn.campaign_start s WHERE s.repo=$1 AND s.start_id=$2::uuid AND (s.sensitivity='shareable' OR $3)`
	if forUpdate {
		q += ` FOR UPDATE OF s`
	}
	st, err := scanCampaignStart(tx.QueryRow(ctx, q, repo, startID, allowLocal))
	if errors.Is(err, pgx.ErrNoRows) {
		return st, failure("NOT_FOUND", "campaign start not found")
	}
	if err != nil {
		return st, err
	}
	st.Roles, err = loadCampaignStartRolesTx(ctx, tx, repo, startID)
	return st, err
}

func (st CampaignStart) role(name string) (CampaignStartRole, bool) {
	for _, r := range st.Roles {
		if r.Role == name {
			return r, true
		}
	}
	return CampaignStartRole{}, false
}

func loadCampaignStartDetailTx(ctx context.Context, tx pgx.Tx, st *CampaignStart, snapshots bool) error {
	rows, err := tx.Query(ctx, `SELECT seq,snapshot_id,roles,selected_by,created_at,
		CASE WHEN $3 THEN snapshot END, CASE WHEN $3 THEN inventory END
		FROM cairn.campaign_start_selection WHERE repo=$1 AND start_id=$2 ORDER BY seq`, st.Repo, st.StartID, snapshots)
	if err != nil {
		return err
	}
	st.Selections = []CampaignStartSelection{}
	for rows.Next() {
		var sel CampaignStartSelection
		var snapshot, inventory []byte
		if err = rows.Scan(&sel.Seq, &sel.SnapshotID, &sel.Roles, &sel.SelectedBy, &sel.CreatedAt, &snapshot, &inventory); err != nil {
			rows.Close()
			return err
		}
		if snapshot != nil {
			sel.Snapshot = json.RawMessage(snapshot)
		}
		if inventory != nil {
			sel.Inventory = json.RawMessage(inventory)
		}
		st.Selections = append(st.Selections, sel)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `SELECT seq,actor,COALESCE(role,''),COALESCE(from_state,''),to_state,reason,COALESCE(event_id::text,''),created_at
		FROM (SELECT * FROM cairn.campaign_start_transition WHERE repo=$1 AND start_id=$2 ORDER BY seq DESC LIMIT $3) t ORDER BY seq`,
		st.Repo, st.StartID, MaxCampaignStartTransitions)
	if err != nil {
		return err
	}
	defer rows.Close()
	st.Transitions = []CampaignStartTransition{}
	for rows.Next() {
		var t CampaignStartTransition
		if err = rows.Scan(&t.Seq, &t.Actor, &t.Role, &t.From, &t.To, &t.Reason, &t.EventID, &t.CreatedAt); err != nil {
			return err
		}
		st.Transitions = append(st.Transitions, t)
	}
	return rows.Err()
}

// GetCampaignStart reads one start by ID, or the latest start of a campaign,
// with its roles, decision snapshots and recent transitions.
func (s *Store) GetCampaignStart(ctx context.Context, req GetCampaignStartRequest, dest Destination) (CampaignStart, error) {
	var empty CampaignStart
	if err := validEventDestination(dest); err != nil {
		return empty, err
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return empty, err
	}
	if (req.StartID == "") == (req.Campaign == "") {
		return empty, failure("INVALID_REQUEST", "name exactly one of start_id or campaign")
	}
	if req.StartID != "" && validID(req.StartID) != nil {
		return empty, failure("INVALID_REQUEST", "start_id must be a canonical UUID")
	}
	if req.Campaign != "" && !workstreamNamePattern.MatchString(req.Campaign) {
		return empty, failure("INVALID_REQUEST", "campaign must be 1..64 ASCII letters, digits or _.-")
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(ctx)
	startID := req.StartID
	if startID == "" {
		err = tx.QueryRow(ctx, `SELECT start_id::text FROM cairn.campaign_start WHERE repo=$1 AND campaign=$2 AND (sensitivity='shareable' OR $3)
			ORDER BY ordinal DESC LIMIT 1`, repo, req.Campaign, dest.AllowLocal).Scan(&startID)
		if errors.Is(err, pgx.ErrNoRows) {
			return empty, failure("NOT_FOUND", "campaign start not found")
		}
		if err != nil {
			return empty, err
		}
	}
	st, err := readCampaignStartTx(ctx, tx, repo, startID, dest.AllowLocal, false)
	if err != nil {
		return empty, err
	}
	if err = loadCampaignStartDetailTx(ctx, tx, &st, req.Snapshots); err != nil {
		return empty, err
	}
	return st, tx.Commit(ctx)
}

// ListCampaignStarts pages starts newest first, so a restarted chief can
// recover every start it requested.
func (s *Store) ListCampaignStarts(ctx context.Context, req ListCampaignStartsRequest, dest Destination) (CampaignStartPage, error) {
	var empty CampaignStartPage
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
	if req.After < 0 {
		return empty, failure("INVALID_REQUEST", "after must be nonnegative")
	}
	if req.State != "" && req.State != "open" && !slices.Contains([]string{CampaignStartAwaitingLead, CampaignStartLeadUnavailable,
		CampaignStartEnrolling, CampaignStartReady, CampaignStartPartial, CampaignStartCancelled, CampaignStartCompleted}, req.State) {
		return empty, failure("INVALID_REQUEST", "state must be open or a campaign start state")
	}
	if req.Chief != "" && !validCampaignStartToken(req.Chief, 256) {
		return empty, failure("INVALID_REQUEST", "invalid chief principal")
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT `+campaignStartColumns+` FROM cairn.campaign_start s
		WHERE s.repo=$1 AND (s.sensitivity='shareable' OR $2) AND ($3='' OR s.chief=$3)
		AND ($4='' OR ($4='open' AND s.state IN ('awaiting_lead','lead_unavailable','enrolling','partial')) OR s.state=$4)
		AND ($5=0 OR s.ordinal<$5)
		ORDER BY s.ordinal DESC LIMIT $6`, repo, dest.AllowLocal, req.Chief, req.State, req.After, req.Limit+1)
	if err != nil {
		return empty, err
	}
	page := CampaignStartPage{Repo: repo, Starts: []CampaignStart{}}
	for rows.Next() {
		st, err := scanCampaignStart(rows)
		if err != nil {
			rows.Close()
			return empty, err
		}
		page.Starts = append(page.Starts, st)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return empty, err
	}
	if len(page.Starts) > req.Limit {
		page.Starts = page.Starts[:req.Limit]
		page.More = true
		page.NextAfter = page.Starts[len(page.Starts)-1].Ordinal
	}
	for i := range page.Starts {
		if page.Starts[i].Roles, err = loadCampaignStartRolesTx(ctx, tx, repo, page.Starts[i].StartID); err != nil {
			return empty, err
		}
	}
	return page, tx.Commit(ctx)
}

// heldCampaignStartCapacityTx lists capacity a selection must not reuse:
// open reservations, and enrolled roles still active in an active campaign.
func heldCampaignStartCapacityTx(ctx context.Context, tx pgx.Tx, repo string, allowLocal bool) ([]CampaignStartCapacityHold, error) {
	rows, err := tx.Query(ctx, `SELECT v.capacity_key,v.start_id::text,s.campaign,v.role,r.state,s.sensitivity
		FROM cairn.campaign_start_reservation v
		JOIN cairn.campaign_start s ON s.repo=v.repo AND s.start_id=v.start_id
		JOIN cairn.campaign_start_role r ON r.repo=v.repo AND r.start_id=v.start_id AND r.role=v.role
		WHERE v.repo=$1 AND v.released_at IS NULL
		UNION
		SELECT r.capacity_key,r.start_id::text,s.campaign,r.role,r.state,s.sensitivity
		FROM cairn.campaign_start_role r
		JOIN cairn.campaign_start s ON s.repo=r.repo AND s.start_id=r.start_id
		JOIN cairn.agent_team_campaign c ON c.repo=s.repo AND c.campaign=s.campaign AND c.active
		JOIN cairn.agent_team_member m ON m.repo=r.repo AND m.campaign=s.campaign AND m.member=r.principal AND m.active
		WHERE r.repo=$1 AND r.state='enrolled' AND r.capacity_key IS NOT NULL
		ORDER BY 1,2,4`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CampaignStartCapacityHold{}
	for rows.Next() {
		var h CampaignStartCapacityHold
		var sensitivity string
		if err = rows.Scan(&h.CapacityKey, &h.StartID, &h.Campaign, &h.Role, &h.State, &sensitivity); err != nil {
			return nil, err
		}
		if sensitivity == "local" && !allowLocal {
			// The key stays held; a hosted reader does not learn which local
			// campaign holds it.
			h.StartID, h.Campaign = "", ""
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// CampaignStartCapacity reports held capacity keys. The trusted inventory
// loader marks routes on these keys not ready before a preview; StartCampaign
// still refuses a held key atomically.
func (s *Store) CampaignStartCapacity(ctx context.Context, req CampaignStartCapacityRequest, dest Destination) (CampaignStartCapacity, error) {
	var empty CampaignStartCapacity
	if err := validEventDestination(dest); err != nil {
		return empty, err
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return empty, err
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(ctx)
	holds, err := heldCampaignStartCapacityTx(ctx, tx, repo, dest.AllowLocal)
	if err != nil {
		return empty, err
	}
	return CampaignStartCapacity{Repo: repo, Holds: holds}, tx.Commit(ctx)
}
