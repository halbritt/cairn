package core

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// AgentMetadata is reported context, except for the store-derived LedgerSummary.
// None of these fields authenticate the caller or establish capability.
type AgentMetadata struct {
	Harness        string   `json:"harness"`
	Model          string   `json:"model,omitempty"`
	ObservedModel  string   `json:"observed_model,omitempty"`
	Project        string   `json:"project"`
	ProjectAliases []string `json:"project_aliases,omitempty"`
	Workspace      string   `json:"workspace"`
	TaskSummary    string   `json:"task_summary,omitempty"`
	LedgerSummary  string   `json:"ledger_summary,omitempty"`
	State          string   `json:"state"`
	DeliveryMode   string   `json:"delivery_mode"`
}

// SpecialRoleHolding reports one active special-role binding in a campaign
// the session belongs to. Current is true only for the bound execution.
type SpecialRoleHolding struct {
	Campaign string `json:"campaign"`
	Role     string `json:"role"`
	Current  bool   `json:"current"`
}

type AgentInstance struct {
	DocumentarianCampaign string               `json:"documentarian_campaign,omitempty"`
	DocumentarianEditor   bool                 `json:"documentarian_editor,omitempty"`
	SpecialRoles          []SpecialRoleHolding `json:"special_roles,omitempty"`
	LedgerCampaign        string               `json:"ledger_campaign,omitempty"`
	ProfileOwner          string               `json:"-"`
	MachineID             string               `json:"machine_id,omitempty"`
	AgentID               string               `json:"agent_id"`
	Ordinal               int64                `json:"ordinal"`
	DisplayName           string               `json:"display_name"`
	NativeSessionID       string               `json:"native_session_id"`
	MetadataSource        string               `json:"metadata_source"`
	Inbox                 string               `json:"inbox"`
	Repo                  string               `json:"repo"`
	ExecutionID           string               `json:"execution_id"`
	DatabaseGeneration    int64                `json:"database_generation"`
	ContextRevision       int64                `json:"context_revision"`
	Metadata              AgentMetadata        `json:"metadata"`
	StartedAt             time.Time            `json:"started_at"`
	CompactionCount       int                  `json:"compaction_count"`
	LastSeen              time.Time            `json:"last_seen"`
	ExpiresAt             time.Time            `json:"expires_at"`
	Stopped               bool                 `json:"stopped"`
	Online                bool                 `json:"online"`
}

type RegisterAgentRequest struct {
	RequestID       string        `json:"request_id"`
	Repo            string        `json:"repo,omitempty"`
	Binding         string        `json:"binding"`
	NativeSessionID string        `json:"native_session_id"`
	LaunchID        string        `json:"launch_id,omitempty"`
	RoleAttemptID   string        `json:"role_attempt_id,omitempty"`
	Metadata        AgentMetadata `json:"metadata"`
}

type AgentSessionRef struct {
	AgentID     string `json:"agent_id"`
	ExecutionID string `json:"execution_id"`
}

type LeaveAgentRequest struct {
	AgentSessionRef
	IfInboxEmpty bool `json:"if_inbox_empty,omitempty"`
}

type agentSessionChannel struct {
	Ref         AgentSessionRef
	Profile     string
	Destination Destination
}

// ForAgentSession borrows the profile's connection pool for session inbox work.
// Every transaction checks the registered association and execution generation.
// The UUID selects a session within the existing profile; it is not a credential.
// Closing this view does not close the profile's pool.
func (s *Store) ForAgentSession(ref AgentSessionRef, dest Destination) (*Store, error) {
	if err := validEventDestination(dest); err != nil {
		return nil, err
	}
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	if s.session != nil || s.channel.Instrumented {
		return nil, failure("INVALID_REQUEST", "select an agent session from an ordinary base profile")
	}
	view := *s
	view.session = &agentSessionChannel{Ref: ref, Profile: s.channel.Principal, Destination: dest}
	view.channel = Channel{Principal: "agent/" + ref.AgentID, Repo: s.channel.Repo, SourceOpeningBinding: s.channel.SourceOpeningBinding}
	return &view, nil
}

type UpdateAgentRequest struct {
	RequestID        string          `json:"request_id"`
	Session          AgentSessionRef `json:"session"`
	ExpectedRevision int64           `json:"expected_revision"`
	Compacted        bool            `json:"compacted,omitempty"`
	Metadata         AgentMetadata   `json:"metadata"`
}

type AgentDirectoryQuery struct {
	MachineID       string   `json:"machine_id,omitempty"`
	OwnerPrincipals []string `json:"-"`
	Repo            string   `json:"repo,omitempty"`
	AgentID         string   `json:"agent_id,omitempty"`
	Harness         string   `json:"harness,omitempty"`
	Project         string   `json:"project,omitempty"`
	Model           string   `json:"model,omitempty"`
	Workspace       string   `json:"workspace,omitempty"`
	State           string   `json:"state,omitempty"`
	DeliveryMode    string   `json:"delivery_mode,omitempty"`
	IncludeOffline  bool     `json:"include_offline,omitempty"`
	After           int64    `json:"after,omitempty"`
	Limit           int      `json:"limit,omitempty"`
}

type AgentDirectoryPage struct {
	Agents    []AgentInstance `json:"agents"`
	NextAfter int64           `json:"next_after,omitempty"`
	More      bool            `json:"more"`
}

func (r AgentSessionRef) Validate() error {
	if validID(r.AgentID) != nil || validID(r.ExecutionID) != nil {
		return failure("INVALID_REQUEST", "agent and execution UUIDs required")
	}
	return nil
}

func (m AgentMetadata) validate() error {
	if len(m.ProjectAliases) > 8 {
		return failure("INVALID_REQUEST", "at most eight project aliases allowed")
	}
	seen := map[string]bool{strings.ToLower(m.Project): true}
	for _, alias := range m.ProjectAliases {
		key := strings.ToLower(alias)
		if strings.TrimSpace(alias) != alias || alias == "" || len(alias) > 256 || strings.ContainsRune(alias, 0) || seen[key] {
			return failure("INVALID_REQUEST", "project aliases must be distinct bounded names")
		}
		seen[key] = true
	}

	if !eventName.MatchString(m.Harness) || strings.TrimSpace(m.Project) == "" || !filepath.IsAbs(m.Workspace) || (m.State != "idle" && m.State != "busy") || (m.DeliveryMode != "existing-session" && m.DeliveryMode != "fresh-worker") {
		return failure("INVALID_REQUEST", "agent metadata needs harness, project, absolute workspace, idle/busy state and delivery mode")
	}
	for _, field := range []struct {
		value string
		limit int
	}{{m.Model, 256}, {m.ObservedModel, 256}, {m.Project, 256}, {m.Workspace, 4096}, {m.TaskSummary, 1024}} {
		if len(field.value) > field.limit || strings.ContainsRune(field.value, 0) {
			return failure("INVALID_REQUEST", "agent metadata field is oversized or contains NUL")
		}
	}
	return nil
}

const agentSessionColumns = `owner,agent_id::text,ordinal,native_session_id,repo,execution_id::text,database_generation,context_revision,metadata,started_at,compaction_count,last_seen,expires_at,stopped,(NOT stopped AND expires_at>clock_timestamp() AND database_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton))`

func scanAgentSession(row pgx.Row) (AgentInstance, error) {
	var a AgentInstance
	err := row.Scan(&a.ProfileOwner, &a.AgentID, &a.Ordinal, &a.NativeSessionID, &a.Repo, &a.ExecutionID, &a.DatabaseGeneration, &a.ContextRevision, &a.Metadata, &a.StartedAt, &a.CompactionCount, &a.LastSeen, &a.ExpiresAt, &a.Stopped, &a.Online)
	if err == nil {
		a.Inbox = "agent/" + a.AgentID
		a.DisplayName = "agent-" + strconv.FormatInt(a.Ordinal, 10)
		a.MetadataSource = "reported"
	}
	return a, err
}

func (s *Store) RegisterAgent(ctx context.Context, req RegisterAgentRequest, dest Destination) (AgentInstance, error) {
	if err := validEventDestination(dest); err != nil {
		return AgentInstance{}, err
	}
	var err error
	if req.Repo, err = s.eventScope(req.Repo, ""); err != nil {
		return AgentInstance{}, err
	}
	if !eventName.MatchString(req.Binding) || strings.TrimSpace(req.NativeSessionID) == "" || len(req.NativeSessionID) > 256 || strings.ContainsRune(req.NativeSessionID, 0) {
		return AgentInstance{}, failure("INVALID_REQUEST", "bounded launcher binding and native session ID required")
	}
	if req.RoleAttemptID != "" && validID(req.RoleAttemptID) != nil {
		return AgentInstance{}, failure("INVALID_REQUEST", "role_attempt_id must be a canonical UUID")
	}
	// Ignore any echoed or caller-supplied ledger value before hashing the intent.
	req.Metadata.LedgerSummary = ""
	if err := req.Metadata.validate(); err != nil {
		return AgentInstance{}, err
	}
	guard := func(tx pgx.Tx) error {
		generation, err := retrievalGeneration(ctx, tx)
		if err != nil {
			return err
		}
		var previousGeneration int64
		err = tx.QueryRow(ctx, `SELECT (response->>'database_generation')::bigint FROM cairn.mutation_request WHERE caller=$1 AND operation='agent-register' AND request_id=$2`, s.channel.Principal, req.RequestID).Scan(&previousGeneration)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err == nil && previousGeneration != generation {
			return failure("STALE_SESSION", "registration predates restore; register with a new request ID")
		}
		return err
	}
	store := s
	if req.RoleAttemptID != "" {
		// Managed resumes may move ledger custody. Use the same lock order
		// as ledger writers: repository event gate before the session row.
		store = s.eventTransaction(req.Repo)
	}
	instance, err := mutate(ctx, store, "agent-register", req.RequestID, struct {
		Request     RegisterAgentRequest
		Destination Destination
	}{req, dest}, func(tx pgx.Tx) (AgentInstance, error) {
		if err := lock(ctx, tx, "agent-session:"+req.Repo+":"+s.channel.Principal+":"+req.Binding+":"+req.NativeSessionID); err != nil {
			return AgentInstance{}, err
		}
		generation, err := retrievalGeneration(ctx, tx)
		if err != nil {
			return AgentInstance{}, err
		}
		var existing string
		err = tx.QueryRow(ctx, `SELECT agent_id::text FROM cairn.agent_session WHERE repo=$1 AND owner=$2 AND binding=$3 AND native_session_id=$4 FOR UPDATE`, req.Repo, s.channel.Principal, req.Binding, req.NativeSessionID).Scan(&existing)
		var instance AgentInstance
		if errors.Is(err, pgx.ErrNoRows) {
			instance, err = scanAgentSession(tx.QueryRow(ctx, `INSERT INTO cairn.agent_session(agent_id,repo,binding,native_session_id,visibility,execution_id,database_generation,metadata) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+agentSessionColumns, uuid.NewString(), req.Repo, req.Binding, req.NativeSessionID, dest.Name, uuid.NewString(), generation, req.Metadata))
		} else if err == nil {
			var held bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cairn.agent_wake_attempt WHERE repo=$1 AND (consumer=$2 OR agent_id=$3) AND finished_at IS NULL) OR EXISTS(SELECT 1 FROM cairn.agent_session_attempt WHERE agent_id=$3 AND finished_at IS NULL)`, req.Repo, "agent/"+existing, existing).Scan(&held); err != nil {
				return AgentInstance{}, err
			}
			if held {
				return AgentInstance{}, failure("AGENT_BUSY", "reconcile the active delivery attempt before resuming this agent")
			}
			// Presence expiry permits ordinary registration, but it is not
			// ledger expiry. Keep the role match for a managed wake even
			// when its prior execution has missed a heartbeat.
			var roleAttempt, campaign, priorExecution string
			// Membership qualifies custody only. Every online managed role
			// can still fence an unrelated resume before or after enrollment.
			var online, custodyEligible bool
			var role CampaignStartRole
			// Prefer the current campaign over residual enrollment rows.
			// Residual rows still guard resumes when no live role supersedes them.
			roleErr := tx.QueryRow(ctx, `SELECT r.bound_attempt_id::text,s.campaign,a.execution_id::text,a.expires_at>clock_timestamp(),
				r.role,COALESCE(r.harness,''),COALESCE(r.model,''),COALESCE(r.workspace,''),
				COALESCE(r.expected_binding,''),COALESCE(r.expected_native_session,''),m.member IS NOT NULL
				FROM cairn.agent_session a
				JOIN cairn.campaign_start_role r ON r.repo=a.repo AND r.principal='agent/'||a.agent_id::text
				JOIN cairn.campaign_start s ON s.repo=r.repo AND s.start_id=r.start_id
				LEFT JOIN cairn.agent_team_campaign c ON c.repo=s.repo AND c.campaign=s.campaign
				LEFT JOIN cairn.agent_team_member m ON m.repo=c.repo AND m.campaign=c.campaign
				  AND c.active AND m.member=r.principal AND m.active
				WHERE a.agent_id=$1
				  AND NOT a.stopped
				  AND a.database_generation=$2
				  AND r.mode='headless'
				  AND r.state IN ('bound','enrolled')
				  AND r.bound_attempt_id IS NOT NULL
				  AND s.state IN ('awaiting_lead','lead_unavailable','enrolling','partial','ready')
				ORDER BY (m.member IS NOT NULL OR
				          (r.state='bound' AND COALESCE(c.active,s.accepted_by IS NULL))) DESC,
				         COALESCE(c.active,false) DESC,(r.bound_attempt_id::text=$3) DESC,s.start_id,r.role
				LIMIT 1`, existing, generation, req.RoleAttemptID).Scan(&roleAttempt, &campaign, &priorExecution, &online, &role.Role, &role.Harness, &role.Model,
				&role.Workspace, &role.expectedBinding, &role.expectedNativeSession, &custodyEligible)
			if roleErr != nil && !errors.Is(roleErr, pgx.ErrNoRows) {
				return AgentInstance{}, roleErr
			}
			if online && roleAttempt != "" && req.RoleAttemptID != roleAttempt {
				return AgentInstance{}, failure("AGENT_BUSY", "session is held by active headless campaign role attempt")
			}
			instance, err = scanAgentSession(tx.QueryRow(ctx, `UPDATE cairn.agent_session SET execution_id=$2,database_generation=$3,metadata=$4,visibility=$5,context_revision=context_revision+1,last_seen=clock_timestamp(),expires_at=clock_timestamp()+interval '90 seconds',stopped=false WHERE agent_id=$1 RETURNING `+agentSessionColumns, existing, uuid.NewString(), generation, req.Metadata, dest.Name))
			if err == nil && custodyEligible && roleAttempt == req.RoleAttemptID &&
				(role.expectedBinding == "" || role.expectedBinding == req.Binding) &&
				(role.expectedNativeSession == "" || role.expectedNativeSession == req.NativeSessionID) {
				decision := campaignStartSession{
					Harness: instance.Metadata.Harness, Model: instance.Metadata.ObservedModel,
					Workspace: instance.Metadata.Workspace,
				}
				if checkCampaignStartSessionDecision(role, decision) == nil {
					err = transferManagedLedgerCustodyTx(ctx, tx, req.Repo, campaign, instance.Inbox, priorExecution, instance.ExecutionID)
				}
			}
		}
		if err != nil {
			return AgentInstance{}, err
		}

		if req.LaunchID != "" {
			if err := s.checkWorkWriterSupport("next-turn-notices/1"); err != nil {
				return AgentInstance{}, err
			}
			if err := validID(req.LaunchID); err != nil {
				return AgentInstance{}, err
			}
			var lRepo, lOwner, lBinding, lStatus string
			var lGen int64
			err = tx.QueryRow(ctx, `SELECT repo, profile_principal, binding, status, restore_generation FROM cairn.agent_native_owner_launch WHERE launch_id = $1`, req.LaunchID).Scan(&lRepo, &lOwner, &lBinding, &lStatus, &lGen)
			if errors.Is(err, pgx.ErrNoRows) || lStatus != "active" {
				return AgentInstance{}, failure("AUTHORITY_DENIED", "native owner launch not found or inactive")
			}
			if err != nil {
				return AgentInstance{}, err
			}
			if lGen != generation {
				return AgentInstance{}, failure("STALE_SESSION", "launch registration predates restore")
			}
			if lOwner != s.channel.Principal || lRepo != req.Repo || lBinding != req.Binding {
				return AgentInstance{}, failure("AUTHORITY_DENIED", "launch parameters do not match agent session")
			}
			var dummyAgentID string
			err = tx.QueryRow(ctx, `SELECT agent_id::text FROM cairn.agent_native_owner_session_binding WHERE launch_id = $1 AND native_session_id = $2 FOR UPDATE`, req.LaunchID, req.NativeSessionID).Scan(&dummyAgentID)
			if errors.Is(err, pgx.ErrNoRows) {
				_, err = tx.Exec(ctx, `INSERT INTO cairn.agent_native_owner_session_binding(launch_id, native_session_id, repo, agent_id, execution_id, restore_generation, state, reserved_at) VALUES($1, $2, $3, $4, $5, $6, 'pending', clock_timestamp())`,
					req.LaunchID, req.NativeSessionID, req.Repo, instance.AgentID, instance.ExecutionID, generation)
				if err != nil {
					return AgentInstance{}, err
				}
			} else if err != nil {
				return AgentInstance{}, err
			}
			// If already present, never rebind to a new execution!
		}
		return instance, nil
	}, guard)
	return s.withDocumentarianHint(ctx, instance, dest, err)
}

func currentAgentSession(ctx context.Context, tx pgx.Tx, ref AgentSessionRef, owner, repo string, update bool, dest Destination) (AgentInstance, error) {
	generation, err := retrievalGeneration(ctx, tx)
	if err != nil {
		return AgentInstance{}, err
	}
	rowLock := " FOR SHARE"
	if update {
		rowLock = " FOR UPDATE"
	}
	a, err := scanAgentSession(tx.QueryRow(ctx, `SELECT `+agentSessionColumns+` FROM cairn.agent_session WHERE agent_id=$1 AND owner=$2 AND ($3='' OR repo=$3) AND (visibility='hosted' OR $4)`+rowLock, ref.AgentID, owner, repo, dest.AllowLocal))
	if errors.Is(err, pgx.ErrNoRows) {
		return a, failure("NOT_FOUND", "session is not registered to this profile")
	}
	if err == nil && (a.ExecutionID != ref.ExecutionID || a.DatabaseGeneration != generation) {
		return a, failure("STALE_SESSION", "execution was replaced or predates restore; resume registration")
	}
	return a, err
}

func activeAgent(a AgentInstance) error {
	if a.Stopped {
		return failure("STALE_SESSION", "session has left; resume registration")
	}
	return nil
}

func (s *Store) UpdateAgent(ctx context.Context, req UpdateAgentRequest, dest Destination) (AgentInstance, error) {
	if err := validEventDestination(dest); err != nil {
		return AgentInstance{}, err
	}
	if err := req.Session.Validate(); err != nil {
		return AgentInstance{}, err
	}
	// Ignore any echoed or caller-supplied ledger value before hashing the intent.
	req.Metadata.LedgerSummary = ""
	if err := req.Metadata.validate(); err != nil {
		return AgentInstance{}, err
	}
	if req.ExpectedRevision < 1 {
		return AgentInstance{}, failure("INVALID_REQUEST", "expected context revision required")
	}
	var current AgentInstance
	guard := func(tx pgx.Tx) error {
		var err error
		current, err = currentAgentSession(ctx, tx, req.Session, s.channel.Principal, s.channel.Repo, true, dest)
		if err != nil {
			return err
		}
		return activeAgent(current)
	}
	instance, err := mutate(ctx, s, "agent-context", req.RequestID, struct {
		Request     UpdateAgentRequest
		Destination Destination
	}{req, dest}, func(tx pgx.Tx) (AgentInstance, error) {
		if current.ContextRevision != req.ExpectedRevision {
			return AgentInstance{}, failure("VERSION_CONFLICT", "agent context changed; read current presence before updating")
		}
		metadata := req.Metadata
		metadata.LedgerSummary = current.Metadata.LedgerSummary
		return scanAgentSession(tx.QueryRow(ctx, `UPDATE cairn.agent_session SET metadata=$2,compaction_count=compaction_count+CASE WHEN $3 THEN 1 ELSE 0 END,first_compacted_at=COALESCE(first_compacted_at,CASE WHEN $3 THEN clock_timestamp() ELSE NULL END),context_revision=context_revision+1,last_seen=clock_timestamp(),expires_at=clock_timestamp()+interval '90 seconds' WHERE agent_id=$1 RETURNING `+agentSessionColumns, req.Session.AgentID, metadata, req.Compacted))
	}, guard)
	return s.withDocumentarianHint(ctx, instance, dest, err)
}

func (s *Store) HeartbeatAgent(ctx context.Context, ref AgentSessionRef, dest Destination) (AgentInstance, error) {
	instance, err := s.agentPresence(ctx, ref, false, false, dest)
	return s.withDocumentarianHint(ctx, instance, dest, err)
}

// The hint only selects sessions for optional lifecycle calls. Those operations
// verify the current execution, membership and destination again at the store.
func (s *Store) withDocumentarianHint(ctx context.Context, a AgentInstance, dest Destination, presenceErr error) (AgentInstance, error) {
	if presenceErr != nil || a.Stopped {
		return a, presenceErr
	}
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	var campaign string
	var editor bool
	err := s.pool.QueryRow(ctx, `SELECT m.campaign, b.holder_principal=m.member AND b.holder_execution_id=a.execution_id
		FROM cairn.agent_team_member m
		JOIN cairn.agent_team_campaign c USING(repo,campaign)
		JOIN cairn.campaign_role_binding b USING(repo,campaign)
		JOIN cairn.agent_session a ON a.agent_id=$3 AND a.execution_id=$4 AND a.repo=m.repo
		WHERE m.repo=$1 AND m.member=$2 AND m.active AND c.active AND (c.sensitivity='shareable' OR $5)
		  AND b.role_name='documentarian' AND b.binding_active AND NOT a.stopped
		  AND a.database_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)`,
		a.Repo, a.Inbox, a.AgentID, a.ExecutionID, dest.AllowLocal).Scan(&campaign, &editor)
	if err == nil {
		a.DocumentarianCampaign, a.DocumentarianEditor = campaign, editor
	}
	roleRows, rErr := s.pool.Query(ctx, `SELECT m.campaign, b.role_name, b.holder_principal=m.member AND b.holder_execution_id=a.execution_id
		FROM cairn.agent_team_member m
		JOIN cairn.agent_team_campaign c USING(repo,campaign)
		JOIN cairn.campaign_role_binding b USING(repo,campaign)
		JOIN cairn.agent_session a ON a.agent_id=$3 AND a.execution_id=$4 AND a.repo=m.repo
		WHERE m.repo=$1 AND m.member=$2 AND m.active AND c.active AND (c.sensitivity='shareable' OR $5)
		  AND b.role_name IN ('documentarian','dispatch') AND b.binding_active AND NOT a.stopped
		  AND a.database_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)
		ORDER BY m.campaign, b.role_name`,
		a.Repo, a.Inbox, a.AgentID, a.ExecutionID, dest.AllowLocal)
	if rErr == nil {
		for roleRows.Next() {
			var h SpecialRoleHolding
			if roleRows.Scan(&h.Campaign, &h.Role, &h.Current) == nil {
				a.SpecialRoles = append(a.SpecialRoles, h)
			}
		}
		roleRows.Close()
	}
	// LedgerCampaign is the CAIRN-1058 wake hint: any active campaign this
	// session belongs to, not only documentarian-bound ones. The delta and
	// ack operations recheck membership and destination server-side.
	var ledgerCampaign string
	err = s.pool.QueryRow(ctx, `SELECT c.campaign
		FROM cairn.agent_team_campaign c
		JOIN cairn.agent_session a ON a.agent_id=$3 AND a.execution_id=$4 AND a.repo=c.repo
		WHERE c.repo=$1 AND c.active AND (c.sensitivity='shareable' OR $5)
		  AND NOT a.stopped AND a.database_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)
		  AND (c.root_agent=$2 OR EXISTS(SELECT 1 FROM cairn.agent_team_member m WHERE m.repo=c.repo AND m.campaign=c.campaign AND m.member=$2 AND m.active))
		ORDER BY c.campaign LIMIT 1`,
		a.Repo, a.Inbox, a.AgentID, a.ExecutionID, dest.AllowLocal).Scan(&ledgerCampaign)
	if err == nil {
		a.LedgerCampaign = ledgerCampaign
	}
	return a, nil
}

func (s *Store) LeaveAgent(ctx context.Context, ref AgentSessionRef, dest Destination) (AgentInstance, error) {
	return s.agentPresence(ctx, ref, true, false, dest)
}

// LeaveAgentIfInboxEmpty leaves a finished conversation online while it has
// queued or held work. An unchanged session with Stopped=false means deferred.
func (s *Store) LeaveAgentIfInboxEmpty(ctx context.Context, ref AgentSessionRef, dest Destination) (AgentInstance, error) {
	return s.agentPresence(ctx, ref, true, true, dest)
}

func (s *Store) agentPresence(ctx context.Context, ref AgentSessionRef, leaving, ifInboxEmpty bool, dest Destination) (AgentInstance, error) {
	if err := validEventDestination(dest); err != nil {
		return AgentInstance{}, err
	}
	if err := ref.Validate(); err != nil {
		return AgentInstance{}, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return AgentInstance{}, err
	}
	defer tx.Rollback(ctx)
	a, err := currentAgentSession(ctx, tx, ref, s.channel.Principal, s.channel.Repo, true, dest)
	if err != nil {
		return a, err
	}
	if !leaving {
		if err = activeAgent(a); err != nil {
			return a, err
		}
	}
	if ifInboxEmpty {
		if a.Stopped {
			return a, tx.Commit(ctx)
		}
		// The session lock also guards native and session-scoped manual claims
		// and publication through a live session resolution.
		var occupied bool
		err = tx.QueryRow(ctx, `SELECT `+unfinishedNativeByAgent+` OR `+unfinishedWakeByInbox+`
			OR EXISTS(SELECT 1 FROM cairn.agent_delivery WHERE consumer=$2 AND state IN ('pending','leased'))`, a.AgentID, a.Inbox).Scan(&occupied)
		if err != nil {
			return a, err
		}
		if occupied {
			return a, tx.Commit(ctx)
		}
	}
	a, err = scanAgentSession(tx.QueryRow(ctx, `UPDATE cairn.agent_session SET stopped=$2,last_seen=clock_timestamp(),expires_at=clock_timestamp()+CASE WHEN $2 THEN interval '0 seconds' ELSE interval '90 seconds' END WHERE agent_id=$1 RETURNING `+agentSessionColumns, ref.AgentID, leaving))
	if err != nil {
		return a, err
	}
	return a, tx.Commit(ctx)
}

func (s *Store) AgentDirectory(ctx context.Context, req AgentDirectoryQuery, dest Destination) (AgentDirectoryPage, error) {
	out := AgentDirectoryPage{Agents: []AgentInstance{}}
	if err := validEventDestination(dest); err != nil {
		return out, err
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return out, err
	}
	limit, err := eventLimit(req.Limit)
	if err != nil {
		return out, err
	}
	if req.MachineID != "" || req.After < 0 || (req.AgentID != "" && validID(req.AgentID) != nil) || (req.Harness != "" && !eventName.MatchString(req.Harness)) || (req.Workspace != "" && !filepath.IsAbs(req.Workspace)) || (req.State != "" && req.State != "idle" && req.State != "busy") || (req.DeliveryMode != "" && req.DeliveryMode != "existing-session" && req.DeliveryMode != "fresh-worker") {
		return out, failure("INVALID_REQUEST", "invalid agent directory selector")
	}
	for _, text := range []string{req.Project, req.Model, req.Workspace} {
		if len(text) > 4096 || strings.ContainsRune(text, 0) || (text != "" && strings.TrimSpace(text) == "") {
			return out, failure("INVALID_REQUEST", "invalid agent directory text")
		}
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	generation, err := retrievalGeneration(ctx, tx)
	if err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `SELECT `+agentSessionColumns+` FROM cairn.agent_session
	 WHERE repo=$1 AND (visibility='hosted' OR $2)
	 AND ($4 OR (NOT stopped AND expires_at>clock_timestamp() AND database_generation=$3))
	 AND ($5='' OR agent_id=NULLIF($5,'')::uuid)
	 AND ($6='' OR lower(metadata->>'harness')=lower($6))
	 AND ($7='' OR lower(metadata->>'project')=lower($7) OR EXISTS(SELECT 1 FROM jsonb_array_elements_text(COALESCE(metadata->'project_aliases','[]'::jsonb)) alias WHERE lower(alias)=lower($7)))
	 AND ($8='' OR COALESCE(NULLIF(metadata->>'observed_model',''),metadata->>'model')=$8)
	 AND ($9='' OR metadata->>'workspace'=$9)
	 AND ($10='' OR metadata->>'state'=$10)
	 AND ($11='' OR metadata->>'delivery_mode'=$11)
	 AND ($14::text[] IS NULL OR owner=ANY($14))
	 AND ordinal>$12 ORDER BY ordinal LIMIT $13`, repo, dest.AllowLocal, generation, req.IncludeOffline, req.AgentID, req.Harness, req.Project, req.Model, req.Workspace, req.State, req.DeliveryMode, req.After, limit+1, req.OwnerPrincipals)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		a, err := scanAgentSession(rows)
		if err != nil {
			rows.Close()
			return out, err
		}
		out.Agents = append(out.Agents, a)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	if len(out.Agents) > limit {
		out.More = true
		out.Agents = out.Agents[:limit]
	}
	if len(out.Agents) > 0 {
		out.NextAfter = out.Agents[len(out.Agents)-1].Ordinal
	}
	return out, tx.Commit(ctx)
}
