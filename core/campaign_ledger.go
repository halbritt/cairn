package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	CampaignLedgerSchema       = "cairn.campaign-ledger/1"
	MaxCampaignLedgerItems     = 512
	MaxCampaignLedgerDetailLen = 2048
)

type CampaignLedgerItem struct {
	Custody    *CampaignLedgerCustody `json:"custody,omitempty"`
	Repo       string                 `json:"repo"`
	Campaign   string                 `json:"campaign"`
	Kind       string                 `json:"kind"`
	ItemKey    string                 `json:"item_key"`
	Owner      string                 `json:"owner"`
	Status     string                 `json:"status"`
	Summary    string                 `json:"summary"`
	Detail     string                 `json:"detail,omitempty"`
	Source     *RecordVersionRef      `json:"source,omitempty"`
	EventID    string                 `json:"event_id,omitempty"`
	DeliveryID string                 `json:"delivery_id,omitempty"`
	Result     *RecordVersionRef      `json:"result,omitempty"`
	ResultRole string                 `json:"result_role"`
	DueAt      *time.Time             `json:"due_at,omitempty"`
	// Constraint-only fields (kind == "constraint"); empty for other kinds.
	ExpiresAt   *time.Time               `json:"expires_at,omitempty"`
	CloseReason string                   `json:"close_reason,omitempty"`
	Replaces    string                   `json:"replaces,omitempty"`
	Supersedes  *ConstraintSupersedesRef `json:"supersedes,omitempty"`
	// EffectiveStatus is the read-time status for constraints: a stored
	// active constraint past its expiry reads "expired" before the sweep.
	EffectiveStatus string    `json:"effective_status,omitempty"`
	Revision        int64     `json:"revision"`
	UpdatedBy       string    `json:"updated_by"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	// CompletedAt is populated only by the Swarm Line read, from the 097
	// transition journal; never from updated_at.
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

func validResultRole(role string) bool {
	return role == "deliverable" || role == "evidence"
}

type SetCampaignLedgerItemRequest struct {
	Ticket     bool              `json:"ticket,omitempty"`
	CreateOnly bool              `json:"create_only,omitempty"`
	RequestID  string            `json:"request_id"`
	Repo       string            `json:"repo,omitempty"`
	Campaign   string            `json:"campaign"`
	Kind       string            `json:"kind"`
	ItemKey    string            `json:"item_key"`
	Owner      string            `json:"owner,omitempty"`
	Status     string            `json:"status,omitempty"`
	Summary    string            `json:"summary,omitempty"`
	Detail     *string           `json:"detail,omitempty"`
	Source     *RecordVersionRef `json:"source,omitempty"`
	EventID    string            `json:"event_id,omitempty"`
	DeliveryID string            `json:"delivery_id,omitempty"`
	Result     *RecordVersionRef `json:"result,omitempty"`
	ResultRole string            `json:"result_role,omitempty"`
	DueAt      *time.Time        `json:"due_at,omitempty"`
	// Constraint-only request fields. ExpiresAt sets expiry; ClearExpiresAt
	// removes it (an omitted ExpiresAt alone keeps the stored value).
	ExpiresAt        *time.Time               `json:"expires_at,omitempty"`
	ClearExpiresAt   bool                     `json:"clear_expires_at,omitempty"`
	CloseReason      *string                  `json:"close_reason,omitempty"`
	Replaces         *string                  `json:"replaces,omitempty"`
	Supersedes       *ConstraintSupersedesRef `json:"supersedes,omitempty"`
	ExpectedRevision int64                    `json:"expected_revision,omitempty"`
}

type CampaignOperationEntry struct {
	Repo            string            `json:"repo"`
	Campaign        string            `json:"campaign"`
	Caller          string            `json:"caller"`
	OpKey           string            `json:"op_key"`
	Operation       string            `json:"operation"`
	State           string            `json:"state"`
	SourceRequestID string            `json:"source_request_id,omitempty"`
	ActionRequestID string            `json:"action_request_id"`
	ReplyRequestID  string            `json:"reply_request_id,omitempty"`
	Source          *RecordVersionRef `json:"source,omitempty"`
	DeliveryID      string            `json:"delivery_id,omitempty"`
	EventID         string            `json:"event_id,omitempty"`
	ReplyEventID    string            `json:"reply_event_id,omitempty"`
	CreatedAt       time.Time         `json:"created_at"`
	UpdatedAt       time.Time         `json:"updated_at"`
}

type CampaignLedgerCounts struct {
	ActiveAssignments    int `json:"active_assignments"`
	CompletedAssignments int `json:"completed_assignments"`
	OpenDecisions        int `json:"open_decisions"`
	OpenBlockers         int `json:"open_blockers"`
	ActiveHolds          int `json:"active_holds"`
	ActiveConstraints    int `json:"active_constraints"`
}

type CampaignLedgerSnapshot struct {
	Schema                string                   `json:"schema"`
	Campaign              TeamCampaign             `json:"campaign"`
	DerivedContextSummary string                   `json:"derived_context_summary"`
	Counts                CampaignLedgerCounts     `json:"counts"`
	Assignments           []CampaignLedgerItem     `json:"assignments"`
	Decisions             []CampaignLedgerItem     `json:"decisions"`
	Blockers              []CampaignLedgerItem     `json:"blockers"`
	Holds                 []CampaignLedgerItem     `json:"holds"`
	Constraints           []CampaignLedgerItem     `json:"constraints"`
	Operations            []CampaignOperationEntry `json:"operations"`
}

type GetCampaignLedgerRequest struct {
	Repo       string `json:"repo,omitempty"`
	Campaign   string `json:"campaign"`
	Kind       string `json:"kind,omitempty"`
	Status     string `json:"status,omitempty"`
	Owner      string `json:"owner,omitempty"`
	ResultRole string `json:"result_role,omitempty"`
	OpLimit    int    `json:"op_limit,omitempty"`
}

type SyncCampaignContextRequest struct {
	RequestID string           `json:"request_id"`
	Repo      string           `json:"repo,omitempty"`
	Campaign  string           `json:"campaign"`
	Session   *AgentSessionRef `json:"session,omitempty"`
}

type SyncCampaignContextResult struct {
	Repo                  string         `json:"repo"`
	Campaign              string         `json:"campaign"`
	Principal             string         `json:"principal"`
	DerivedContextSummary string         `json:"derived_context_summary"`
	Agent                 *AgentInstance `json:"agent,omitempty"`
}

// LedgerStatusSet lists the accepted statuses for one ledger item kind.
type LedgerStatusSet struct {
	Kind     string
	Statuses []string
}

var ledgerStatusSets = []LedgerStatusSet{
	{Kind: "assignment", Statuses: []string{"planned", "dispatched", "in_progress", "review", "completed", "cancelled"}},
	{Kind: "decision", Statuses: []string{"open", "settled", "superseded"}},
	{Kind: "blocker", Statuses: []string{"open", "escalated", "resolved"}},
	{Kind: "hold", Statuses: []string{"active", "released"}},
	{Kind: "constraint", Statuses: []string{"active", "superseded", "expired", "closed"}},
}

// LedgerStatusSets returns the ledger kinds and accepted statuses in help order.
func LedgerStatusSets() []LedgerStatusSet {
	sets := slices.Clone(ledgerStatusSets)
	for i := range sets {
		sets[i].Statuses = slices.Clone(sets[i].Statuses)
	}
	return sets
}

func ledgerStatuses(kind string) []string {
	for _, set := range ledgerStatusSets {
		if set.Kind == kind {
			return set.Statuses
		}
	}
	return nil
}

func validLedgerKindAndStatus(kind, status string) bool {
	return slices.Contains(ledgerStatuses(kind), status)
}

func invalidLedgerStatus(kind string) error {
	return failure("INVALID_REQUEST", "invalid status for ledger item kind "+kind+
		" (valid statuses are "+strings.Join(ledgerStatuses(kind), ", ")+")")
}

func isActiveLedgerItem(item CampaignLedgerItem) bool {
	switch item.Kind {
	case "assignment":
		return item.Status != "completed" && item.Status != "cancelled"
	case "decision":
		return item.Status == "open"
	case "blocker":
		return item.Status == "open" || item.Status == "escalated"
	case "hold":
		return item.Status == "active"
	case "constraint":
		return constraintEffectiveStatus(item, time.Now()) == "active"
	default:
		return false
	}
}

func canCloseLedgerItemWithInactiveOwner(camp TeamCampaign, existing CampaignLedgerItem, owner, status string) bool {
	if existing.Owner != owner || !isActiveLedgerItem(existing) || !validLedgerKindAndStatus(existing.Kind, status) {
		return false
	}
	if isActiveLedgerItem(CampaignLedgerItem{Kind: existing.Kind, Status: status}) {
		return false
	}
	for _, member := range camp.Members {
		if member.Member == owner && !member.Active {
			return true
		}
	}
	return false
}

func computeLedgerCounts(items []CampaignLedgerItem) CampaignLedgerCounts {
	var c CampaignLedgerCounts
	for _, it := range items {
		switch it.Kind {
		case "assignment":
			if it.Status == "completed" {
				c.CompletedAssignments++
			} else if it.Status != "cancelled" {
				c.ActiveAssignments++
			}
		case "decision":
			if it.Status == "open" {
				c.OpenDecisions++
			}
		case "blocker":
			if it.Status == "open" || it.Status == "escalated" {
				c.OpenBlockers++
			}
		case "hold":
			if it.Status == "active" {
				c.ActiveHolds++
			}
		case "constraint":
			if isActiveLedgerItem(it) {
				c.ActiveConstraints++
			}
		}
	}
	return c
}

// DeriveCampaignAgentSummary computes a deterministic bounded (<= 1024 byte)
// ledger summary for the given principal. Session reports are independent.
func DeriveCampaignAgentSummary(camp TeamCampaign, principal string, items []CampaignLedgerItem) string {
	counts := computeLedgerCounts(items)
	role, lead, roleRelevant := campaignRoleRelevance(camp, principal)
	roleDesc := role
	if lead != "" {
		roleDesc = role + ", lead=" + lead
	}
	header := fmt.Sprintf("campaign %s [%s]: %d active assignments (%d completed), %d open blockers, %d open decisions, %d active holds",
		camp.Campaign, roleDesc, counts.ActiveAssignments, counts.CompletedAssignments, counts.OpenBlockers, counts.OpenDecisions, counts.ActiveHolds)

	relevant := func(it CampaignLedgerItem) bool {
		return isActiveLedgerItem(it) && roleRelevant(it)
	}

	var highlights []string
	for _, wantKind := range []string{"constraint", "blocker", "decision", "hold", "assignment"} {
		for _, it := range items {
			if it.Kind != wantKind || !relevant(it) {
				continue
			}
			highlights = append(highlights, fmt.Sprintf("%s:%s(%s->%s) %s", it.Kind, it.ItemKey, it.Owner, it.Status, it.Summary))
			if len(highlights) >= 6 {
				break
			}
		}
		if len(highlights) >= 6 {
			break
		}
	}
	full := header
	if len(highlights) > 0 {
		full += " | " + strings.Join(highlights, "; ")
	}
	if len(full) <= 1024 {
		return full
	}
	prefix, _, _ := TruncateCleanUTF8(full, 1020)
	return prefix + "..."
}

const campaignLedgerItemColumns = `repo, campaign, kind, item_key, owner, status, summary, detail, source_record_id::text, source_version, COALESCE(event_id::text, ''), COALESCE(delivery_id::text, ''), result_record_id::text, result_version, due_at, revision, updated_by, created_at, updated_at, result_role, expires_at, close_reason, replaces, supersedes_key, supersedes_revision`

func scanCampaignLedgerItem(row pgx.Row) (CampaignLedgerItem, error) {
	return scanLedgerRow(row, false)
}

func scanLedgerRow(row pgx.Row, withCustody bool) (CampaignLedgerItem, error) {
	var it CampaignLedgerItem
	var srcID, resID, supKey *string
	var srcVer, resVer *int
	var supRev *int64
	fields := []any{
		&it.Repo, &it.Campaign, &it.Kind, &it.ItemKey, &it.Owner, &it.Status, &it.Summary, &it.Detail,
		&srcID, &srcVer, &it.EventID, &it.DeliveryID, &resID, &resVer, &it.DueAt,
		&it.Revision, &it.UpdatedBy, &it.CreatedAt, &it.UpdatedAt, &it.ResultRole,
		&it.ExpiresAt, &it.CloseReason, &it.Replaces, &supKey, &supRev,
	}
	var leaseUntil *time.Time
	if withCustody {
		fields = append(fields, &leaseUntil)
	}
	err := row.Scan(fields...)
	if withCustody && it.Kind != "constraint" && isActiveLedgerItem(it) {
		it.Custody = &CampaignLedgerCustody{Available: leaseUntil == nil, LeaseUntil: leaseUntil}
		if leaseUntil != nil {
			it.Custody.Holder = it.Owner
		}
	}
	if srcID != nil && srcVer != nil {
		it.Source = &RecordVersionRef{RecordID: *srcID, Version: *srcVer}
	}
	if resID != nil && resVer != nil {
		it.Result = &RecordVersionRef{RecordID: *resID, Version: *resVer}
	}
	if supKey != nil && supRev != nil {
		it.Supersedes = &ConstraintSupersedesRef{ItemKey: *supKey, Revision: *supRev}
	}
	applyConstraintEffectiveStatus(&it, time.Now())
	return it, err
}

func validAnyLedgerStatus(status string) bool {
	for _, set := range ledgerStatusSets {
		if slices.Contains(set.Statuses, status) {
			return true
		}
	}
	return false
}

func validLedgerKind(kind string) bool {
	return ledgerStatuses(kind) != nil
}

func loadCampaignLedgerItemsTx(ctx context.Context, tx pgx.Tx, repo, campaign string, allowLocal bool) ([]CampaignLedgerItem, error) {
	rows, err := tx.Query(ctx, `SELECT i.repo, i.campaign, i.kind, i.item_key, i.owner, i.status, i.summary, i.detail,
		CASE WHEN sm.record_id IS NOT NULL AND sm.lifecycle='active' AND sv.payload_deleted_by IS NULL AND (sm.sensitivity='shareable' OR $3) THEN i.source_record_id::text END,
		CASE WHEN sm.record_id IS NOT NULL AND sm.lifecycle='active' AND sv.payload_deleted_by IS NULL AND (sm.sensitivity='shareable' OR $3) THEN i.source_version END,
		COALESCE(CASE WHEN ev.event_id IS NOT NULL AND (ev.sensitivity='shareable' OR $3) THEN i.event_id::text END, ''),
		COALESCE(CASE WHEN de.event_id IS NOT NULL AND (de.sensitivity='shareable' OR $3) THEN i.delivery_id::text END, ''),
		CASE WHEN rm.record_id IS NOT NULL AND rm.lifecycle='active' AND rv.payload_deleted_by IS NULL AND (rm.sensitivity='shareable' OR $3) THEN i.result_record_id::text END,
		CASE WHEN rm.record_id IS NOT NULL AND rm.lifecycle='active' AND rv.payload_deleted_by IS NULL AND (rm.sensitivity='shareable' OR $3) THEN i.result_version END,
		i.due_at, i.revision, i.updated_by, i.created_at, i.updated_at, i.result_role, i.expires_at, i.close_reason, i.replaces, i.supersedes_key, i.supersedes_revision, `+ledgerLeaseSQL+`
		FROM cairn.campaign_ledger_item i
		LEFT JOIN cairn.memory_record sm ON sm.record_id = i.source_record_id
		LEFT JOIN cairn.record_version sv ON sv.record_id = i.source_record_id AND sv.version = i.source_version
		LEFT JOIN cairn.agent_event ev ON ev.event_id = i.event_id
		LEFT JOIN cairn.agent_delivery dl ON dl.delivery_id = i.delivery_id
		LEFT JOIN cairn.agent_event de ON de.event_id = dl.event_id
		LEFT JOIN cairn.memory_record rm ON rm.record_id = i.result_record_id
		LEFT JOIN cairn.record_version rv ON rv.record_id = i.result_record_id AND rv.version = i.result_version
		WHERE i.repo=$1 AND i.campaign=$2 ORDER BY i.kind, i.item_key`, repo, campaign, allowLocal)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CampaignLedgerItem{}
	for rows.Next() {
		it, sErr := scanLedgerRow(rows, true)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func checkLedgerRefSensitivityTx(ctx context.Context, tx pgx.Tx, repo, campSens string, allowLocal bool, ref *RecordVersionRef, label string) error {
	if ref == nil {
		return nil
	}
	if validID(ref.RecordID) != nil || ref.Version < 1 {
		return failure("INVALID_REQUEST", "invalid "+label+" record version reference")
	}
	var recSens string
	err := tx.QueryRow(ctx, `SELECT m.sensitivity FROM cairn.memory_record m JOIN cairn.record_version v USING(record_id) WHERE m.record_id=$1 AND v.version=$2 AND v.repo=$3 AND m.lifecycle='active' AND v.payload_deleted_by IS NULL AND (m.sensitivity='shareable' OR $4)`, ref.RecordID, ref.Version, repo, allowLocal).Scan(&recSens)
	if errors.Is(err, pgx.ErrNoRows) {
		return failure("NOT_FOUND", label+" record version unavailable")
	}
	if err != nil {
		return err
	}
	if campSens == "shareable" && recSens == "local" {
		return failure("DESTINATION_PROHIBITED", "shareable campaign ledger cannot reference a local "+label+" record")
	}
	return nil
}

func syncCampaignAgentSummariesTx(ctx context.Context, tx pgx.Tx, camp TeamCampaign, items []CampaignLedgerItem) error {
	if !camp.Active {
		return nil
	}
	members := make([]string, 0, len(camp.Members)+1)
	members = append(members, camp.RootAgent)
	for _, m := range camp.Members {
		if m.Active {
			members = append(members, m.Member)
		}
	}
	seen := map[string]bool{}
	for _, p := range members {
		if !strings.HasPrefix(p, "agent/") || seen[p] {
			continue
		}
		seen[p] = true
		agentID := strings.TrimPrefix(p, "agent/")
		if validID(agentID) != nil {
			continue
		}
		summary := DeriveCampaignAgentSummary(camp, p, items)
		_, err := tx.Exec(ctx, `UPDATE cairn.agent_session SET metadata = jsonb_set(metadata, '{ledger_summary}', to_jsonb($2::text), true), context_revision = context_revision + 1 WHERE agent_id = $1 AND repo = $3 AND NOT stopped AND ($4 = 'shareable' OR visibility = 'local')`,
			agentID, summary, camp.Repo, camp.Sensitivity)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) SetCampaignLedgerItem(ctx context.Context, req SetCampaignLedgerItemRequest, dest Destination) (CampaignLedgerItem, error) {
	var empty CampaignLedgerItem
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
	if !workstreamNamePattern.MatchString(req.Campaign) {
		return empty, failure("INVALID_REQUEST", "campaign must be 1..64 ASCII letters, digits or _.-")
	}
	if !validLedgerKind(req.Kind) {
		return empty, failure("INVALID_REQUEST", "kind must be assignment, decision, blocker, hold or constraint")
	}
	if !noticeSupersedesKey.MatchString(req.ItemKey) {
		return empty, failure("INVALID_REQUEST", "item_key must be 1..128 ASCII letters, digits or _.:/-")
	}
	if req.Owner != "" && !validTeamPrincipal(req.Owner) {
		return empty, failure("INVALID_REQUEST", "invalid owner principal")
	}
	if req.Status != "" && !validLedgerKindAndStatus(req.Kind, req.Status) {
		return empty, invalidLedgerStatus(req.Kind)
	}
	if req.ResultRole != "" && !validResultRole(req.ResultRole) {
		return empty, failure("INVALID_REQUEST", "result_role must be deliverable or evidence")
	}
	if err := ValidateEventSummary(req.Summary); err != nil {
		return empty, err
	}
	if req.Detail != nil {
		if !utf8.ValidString(*req.Detail) || strings.ContainsRune(*req.Detail, 0) {
			return empty, failure("INVALID_REQUEST", "invalid UTF-8 text in detail")
		}
		if len(*req.Detail) > MaxCampaignLedgerDetailLen {
			return empty, failure("BUDGET_REFUSED", fmt.Sprintf("detail is %d bytes; the limit is %d", len(*req.Detail), MaxCampaignLedgerDetailLen))
		}
	}
	if req.EventID != "" && validID(req.EventID) != nil {
		return empty, failure("INVALID_REQUEST", "event_id must be a UUID")
	}
	if req.DeliveryID != "" && validID(req.DeliveryID) != nil {
		return empty, failure("INVALID_REQUEST", "delivery_id must be a UUID")
	}
	if req.DueAt != nil && (req.DueAt.IsZero() || req.DueAt.Year() < 1 || req.DueAt.Year() > 9999) {
		return empty, failure("INVALID_REQUEST", "due_at must be a valid timestamp")
	}
	if req.ExpectedRevision < 0 {
		return empty, failure("INVALID_REQUEST", "expected_revision must be nonnegative")
	}
	if req.Kind == "constraint" {
		if req.Ticket {
			return empty, failure("INVALID_REQUEST", "ticket mode does not apply to constraints")
		}
		if req.DueAt != nil {
			return empty, failure("INVALID_REQUEST", "constraints use expires_at, not due_at")
		}
		if req.ExpiresAt != nil && req.ClearExpiresAt {
			return empty, failure("INVALID_REQUEST", "expires_at and clear_expires_at conflict")
		}
		if req.ExpiresAt != nil && (req.ExpiresAt.IsZero() || req.ExpiresAt.Year() < 1 || req.ExpiresAt.Year() > 9999) {
			return empty, failure("INVALID_REQUEST", "expires_at must be a valid timestamp")
		}
		for _, f := range []struct {
			v     *string
			label string
			max   int
		}{{req.CloseReason, "close_reason", MaxCampaignCloseReasonBytes}, {req.Replaces, "replaces", MaxCampaignConstraintProse}} {
			if f.v == nil {
				continue
			}
			if !utf8.ValidString(*f.v) || strings.ContainsRune(*f.v, 0) {
				return empty, failure("INVALID_REQUEST", "invalid UTF-8 text in "+f.label)
			}
			if len(*f.v) > f.max {
				return empty, failure("BUDGET_REFUSED", fmt.Sprintf("%s is %d bytes; the limit is %d", f.label, len(*f.v), f.max))
			}
		}
		if req.CloseReason != nil && strings.ContainsAny(*req.CloseReason, "\r\n") {
			return empty, failure("INVALID_REQUEST", "close_reason must be single-line")
		}
		if req.Supersedes != nil {
			if !noticeSupersedesKey.MatchString(req.Supersedes.ItemKey) || req.Supersedes.Revision < 1 {
				return empty, failure("INVALID_REQUEST", "supersedes requires an item_key and positive revision")
			}
			if req.Supersedes.ItemKey == req.ItemKey {
				return empty, failure("INVALID_REQUEST", "a constraint cannot supersede itself")
			}
		}
	} else if req.ExpiresAt != nil || req.ClearExpiresAt || req.CloseReason != nil || req.Replaces != nil || req.Supersedes != nil {
		return empty, failure("INVALID_REQUEST", "expires_at, close_reason, replaces and supersedes apply only to constraints")
	}
	input := struct {
		SetCampaignLedgerItemRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	guard := func(tx pgx.Tx) error {
		var curSens string
		err := tx.QueryRow(ctx, `SELECT sensitivity FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2`, req.Repo, req.Campaign).Scan(&curSens)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if curSens == "local" && !dest.AllowLocal {
			return failure("NOT_FOUND", "team campaign not found")
		}
		return nil
	}
	return mutate(ctx, s.eventTransaction(req.Repo), "ledger-item-set", req.RequestID, input, func(tx pgx.Tx) (CampaignLedgerItem, error) {
		return s.upsertCampaignLedgerItemTx(ctx, tx, req, dest, false)
	}, guard)
}

func (s *Store) upsertCampaignLedgerItemTx(ctx context.Context, tx pgx.Tx, req SetCampaignLedgerItemRequest, dest Destination, journal bool) (CampaignLedgerItem, error) {
	var empty CampaignLedgerItem
	camp, err := readTeamCampaignTx(ctx, tx, req.Repo, req.Campaign, dest.AllowLocal, true)
	if err != nil {
		return empty, err
	}
	if !camp.Active {
		return empty, failure("INVALID_REQUEST", "cannot modify ledger of an inactive campaign")
	}
	nodes := make(map[string]teamNode, len(camp.Members))
	for _, m := range camp.Members {
		if m.Active {
			nodes[m.Member] = teamNode{lead: m.Lead, role: m.Role}
		}
	}
	caller := s.channel.Principal
	if err = s.authorizeDispatchExecutionTx(ctx, tx, req.Repo); err != nil {
		return empty, err
	}
	if req.Kind == "constraint" && journal {
		return empty, failure("INVALID_REQUEST", "constraints cannot be written through journal linking; use ledger-item-set")
	}
	// Constraint authorization runs before every CAS outcome below, so a
	// conflict payload can never reach an unauthorized writer. Only the
	// authenticated campaign root or the operator override writes
	// constraints; no delegated mandate is inferred from any role string.
	if req.Kind == "constraint" && !(s.channel.Operator || caller == camp.RootAgent) {
		return empty, failure("AUTHORITY_DENIED", "only the campaign root or operator can write campaign constraints")
	}
	existing, err := scanCampaignLedgerItem(tx.QueryRow(ctx, `SELECT `+campaignLedgerItemColumns+` FROM cairn.campaign_ledger_item WHERE repo=$1 AND campaign=$2 AND kind=$3 AND item_key=$4 FOR UPDATE`, req.Repo, req.Campaign, req.Kind, req.ItemKey))
	existed := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return empty, err
	}
	conflictWith := func(item CampaignLedgerItem, msg string) error {
		e := &Error{Code: "VERSION_CONFLICT", Message: msg}
		if req.Kind != "constraint" {
			return e
		}
		if items, lErr := loadCampaignLedgerItemsTx(ctx, tx, req.Repo, req.Campaign, dest.AllowLocal); lErr == nil {
			for _, it := range items {
				if it.Kind == item.Kind && it.ItemKey == item.ItemKey {
					cp := it
					e.Conflict = &VersionConflictDetail{LedgerItem: &cp}
					break
				}
			}
		}
		return e
	}
	if existed && req.CreateOnly {
		return empty, conflictWith(existing, "campaign item key already exists")
	}
	if !existed {
		if req.ExpectedRevision > 0 {
			return empty, failure("VERSION_CONFLICT", "campaign ledger item does not exist for expected_revision")
		}
		var count int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM cairn.campaign_ledger_item WHERE repo=$1 AND campaign=$2`, req.Repo, req.Campaign).Scan(&count); err != nil {
			return empty, err
		}
		if count >= MaxCampaignLedgerItems {
			return empty, failure("BUDGET_REFUSED", "campaign ledger exceeds maximum item limit (512)")
		}
	} else if req.ExpectedRevision > 0 && req.ExpectedRevision != existing.Revision {
		return empty, conflictWith(existing, "campaign ledger item revision changed")
	}
	if existed && req.Kind == "constraint" {
		if isTerminalConstraintStatus(constraintEffectiveStatus(existing, time.Now())) {
			return empty, failure("INVALID_REQUEST", "a terminal constraint cannot be modified; create a new correction")
		}
		if req.ExpectedRevision == 0 {
			return empty, failure("INVALID_REQUEST", "expected_revision is required to update an existing constraint")
		}
	}

	owner := req.Owner
	if owner == "" {
		if existed {
			owner = existing.Owner
		} else if s.channel.Operator {
			owner = camp.RootAgent
		} else {
			owner = caller
		}
	}
	if !validTeamPrincipal(owner) {
		return empty, failure("INVALID_REQUEST", "ledger item owner must be an agent principal")
	}
	status := req.Status
	if status == "" {
		if existed {
			status = existing.Status
		} else {
			switch req.Kind {
			case "assignment":
				status = "planned"
			case "decision", "blocker":
				status = "open"
			case "hold", "constraint":
				status = "active"
			}
		}
	}
	if !validLedgerKindAndStatus(req.Kind, status) {
		return empty, invalidLedgerStatus(req.Kind)
	}
	summary := req.Summary
	if summary == "" && existed {
		summary = existing.Summary
	}
	if summary == "" {
		return empty, failure("INVALID_REQUEST", "summary is required for new campaign ledger items")
	}
	detail := ""
	if existed {
		detail = existing.Detail
	}
	if req.Detail != nil {
		detail = *req.Detail
	}
	src := existing.Source
	if req.Source != nil {
		src = req.Source
	}
	res := existing.Result
	if req.Result != nil {
		res = req.Result
	}
	eventID := existing.EventID
	if req.EventID != "" {
		eventID = req.EventID
	}
	deliveryID := existing.DeliveryID
	if req.DeliveryID != "" {
		deliveryID = req.DeliveryID
	}
	dueAt := existing.DueAt
	if req.DueAt != nil {
		dueAt = req.DueAt
	}
	if req.ResultRole != "" && !validResultRole(req.ResultRole) {
		return empty, failure("INVALID_REQUEST", "result_role must be deliverable or evidence")
	}
	resultRole := req.ResultRole
	if resultRole == "" {
		if existed && existing.ResultRole != "" && (req.Result == nil || existing.Result != nil && *req.Result == *existing.Result) {
			resultRole = existing.ResultRole
		} else {
			resultRole = "evidence"
		}
	}
	if resultRole == "deliverable" {
		if req.Kind != "assignment" {
			return empty, failure("INVALID_REQUEST", "only an assignment result can be a deliverable")
		}
		if res == nil {
			return empty, failure("INVALID_REQUEST", "a deliverable requires a result")
		}
	}

	// Constraint fields: omitted pointers keep the stored value; expiry is
	// cleared only by the explicit ClearExpiresAt flag.
	expiresAt := existing.ExpiresAt
	if req.ClearExpiresAt {
		expiresAt = nil
	}
	if req.ExpiresAt != nil {
		expiresAt = req.ExpiresAt
	}
	closeReason := existing.CloseReason
	if req.CloseReason != nil {
		closeReason = *req.CloseReason
	}
	replacesProse := existing.Replaces
	if req.Replaces != nil {
		replacesProse = *req.Replaces
	}
	supersedes := existing.Supersedes
	if req.Supersedes != nil {
		supersedes = req.Supersedes
	}
	var supersedeKey string
	if req.Kind == "constraint" {
		if status == "active" && strings.TrimSpace(closeReason) != "" {
			return empty, failure("INVALID_REQUEST", "an active constraint cannot carry a close_reason")
		}
		if isTerminalConstraintStatus(status) && strings.TrimSpace(closeReason) == "" {
			if status == "expired" {
				closeReason = "expired"
			} else {
				return empty, failure("INVALID_REQUEST", "a terminal constraint requires a close_reason")
			}
		}
		if req.Supersedes != nil {
			pred, pErr := scanCampaignLedgerItem(tx.QueryRow(ctx, `SELECT `+campaignLedgerItemColumns+` FROM cairn.campaign_ledger_item WHERE repo=$1 AND campaign=$2 AND kind='constraint' AND item_key=$3 FOR UPDATE`, req.Repo, req.Campaign, req.Supersedes.ItemKey))
			if errors.Is(pErr, pgx.ErrNoRows) {
				return empty, failure("NOT_FOUND", "superseded constraint not found in this campaign")
			}
			if pErr != nil {
				return empty, pErr
			}
			if pred.Revision != req.Supersedes.Revision {
				return empty, conflictWith(pred, "superseded constraint revision changed")
			}
			if constraintEffectiveStatus(pred, time.Now()) != "active" {
				return empty, failure("INVALID_REQUEST", "superseded constraint is not active")
			}
			for cur, hops := pred, 0; cur.Supersedes != nil; hops++ {
				if cur.Supersedes.ItemKey == req.ItemKey || hops >= MaxCampaignLedgerItems {
					return empty, failure("INVALID_REQUEST", "cyclic constraint supersession")
				}
				next, nErr := scanCampaignLedgerItem(tx.QueryRow(ctx, `SELECT `+campaignLedgerItemColumns+` FROM cairn.campaign_ledger_item WHERE repo=$1 AND campaign=$2 AND kind='constraint' AND item_key=$3`, req.Repo, req.Campaign, cur.Supersedes.ItemKey))
				if nErr != nil {
					break
				}
				cur = next
			}
			supersedeKey = pred.ItemKey
		}
	}

	authorized := s.channel.Operator || caller == camp.RootAgent
	if !authorized {
		if callerNode, ok := nodes[caller]; ok {
			switch callerNode.role {
			case "lead", "dispatch":
				prevOK := !existed || isAncestorOrSelf(caller, existing.Owner, nodes)
				escalating := isStrictAncestor(owner, caller, nodes) && ((req.Kind == "decision" && status == "open") || (req.Kind == "blocker" && (status == "open" || status == "escalated")))
				newOK := isAncestorOrSelf(caller, owner, nodes) || escalating
				authorized = prevOK && newOK
			case "worker":
				if req.Kind == "assignment" {
					authorized = existed && existing.Owner == caller && owner == caller
					if req.Ticket {
						authorized = (owner == caller && (!existed || existing.Owner == caller)) || (existed && existing.Owner == caller && owner == callerNode.lead)
					}
				} else if req.Kind == "blocker" || req.Kind == "hold" {
					authorized = (!existed || existing.Owner == caller) && owner == caller
				}
			}
		}
	}
	if !authorized {
		return empty, failure("AUTHORITY_DENIED", "caller is not authorized to modify this campaign ledger item")
	}
	_, enrolled := nodes[owner]
	activeOwner := enrolled || owner == camp.RootAgent

	if journal && activeOwner && !isActiveLedgerItem(existing) {
		if _, typed := existing.TicketDetail(); typed {
			// Late journal settlement records its own result and event.
			// The ticket retains the exact evidence the Lead accepted.
			return existing, nil
		}
	}

	status, err = applyDispatchLedgerGuard(camp, nodes, caller, s.channel.Operator, req.Kind, status, journal)
	if err != nil {
		return empty, err
	}

	status, detail, err = applyCampaignTicket(req, existing, existed, journal, status, detail)
	if err != nil {
		return empty, err
	}
	if !activeOwner && !canCloseLedgerItemWithInactiveOwner(camp, existing, owner, status) {
		return empty, failure("INVALID_REQUEST", "ledger item owner must be an active member of this campaign")
	}

	if err = checkLedgerRefSensitivityTx(ctx, tx, req.Repo, camp.Sensitivity, dest.AllowLocal, src, "source"); err != nil {
		return empty, err
	}
	if err = checkLedgerRefSensitivityTx(ctx, tx, req.Repo, camp.Sensitivity, dest.AllowLocal, res, "result"); err != nil {
		return empty, err
	}
	// An unchanged inherited reference was validated when it was linked;
	// revalidating party visibility here would stop an authorized ancestor
	// (the Lead accepting brokered work) from updating the item at all.
	if eventID != "" && !(existed && eventID == existing.EventID) {
		var evSens string
		err = tx.QueryRow(ctx, `SELECT e.sensitivity FROM cairn.agent_event e WHERE e.event_id=$1 AND e.repo=$4 AND (`+eventVisible+` OR $5)`,
			eventID, caller, dest.AllowLocal, req.Repo, s.channel.Operator).Scan(&evSens)
		if errors.Is(err, pgx.ErrNoRows) {
			return empty, failure("NOT_FOUND", "referenced event not found")
		}
		if err != nil {
			return empty, err
		}
		if camp.Sensitivity == "shareable" && evSens == "local" {
			return empty, failure("DESTINATION_PROHIBITED", "shareable campaign ledger cannot reference a local event")
		}
	}
	if deliveryID != "" && !(existed && deliveryID == existing.DeliveryID) {
		var delivSens string
		err = tx.QueryRow(ctx, `SELECT e.sensitivity FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) WHERE d.delivery_id=$1 AND e.repo=$4 AND (e.sensitivity='shareable' OR $3) AND (d.consumer=$2 OR e.publisher=$2 OR $5)`,
			deliveryID, caller, dest.AllowLocal, req.Repo, s.channel.Operator).Scan(&delivSens)
		if errors.Is(err, pgx.ErrNoRows) {
			return empty, failure("NOT_FOUND", "referenced delivery not found")
		}
		if err != nil {
			return empty, err
		}
		if camp.Sensitivity == "shareable" && delivSens == "local" {
			return empty, failure("DESTINATION_PROHIBITED", "shareable campaign ledger cannot reference a local delivery")
		}
	}

	var srcID, resID *string
	var srcVer, resVer *int
	if src != nil {
		srcID, srcVer = &src.RecordID, &src.Version
	}
	if res != nil {
		resID, resVer = &res.RecordID, &res.Version
	}
	var supKeyPtr *string
	var supRevPtr *int64
	if supersedes != nil {
		supKeyPtr, supRevPtr = &supersedes.ItemKey, &supersedes.Revision
	}
	resetCustody, err := s.checkLedgerCustodyTx(ctx, tx, existing, req, owner, status)
	if err != nil {
		return empty, err
	}
	// Permission to report progress on an assignment does not let a
	// worker grant itself another lease after the old one returned.
	if resetCustody && owner == caller && nodes[caller].role == "worker" && !s.channel.Operator {
		return empty, failure("AUTHORITY_DENIED", "ask a campaign lead to reassign returned custody")
	}
	var out CampaignLedgerItem
	if !existed {
		out, err = scanCampaignLedgerItem(tx.QueryRow(ctx, `INSERT INTO cairn.campaign_ledger_item(repo, campaign, kind, item_key, owner, status, summary, detail, source_record_id, source_version, event_id, delivery_id, result_record_id, result_version, due_at, revision, updated_by, result_role, expires_at, close_reason, replaces, supersedes_key, supersedes_revision) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9::uuid,$10,NULLIF($11,'')::uuid,NULLIF($12,'')::uuid,$13::uuid,$14,$15,1,$16,$17,$18,$19,$20,$21,$22) RETURNING `+campaignLedgerItemColumns,
			req.Repo, req.Campaign, req.Kind, req.ItemKey, owner, status, summary, detail, srcID, srcVer, eventID, deliveryID, resID, resVer, dueAt, caller, resultRole, expiresAt, closeReason, replacesProse, supKeyPtr, supRevPtr))
	} else {
		out, err = scanCampaignLedgerItem(tx.QueryRow(ctx, `UPDATE cairn.campaign_ledger_item SET owner=$5, status=$6, summary=$7, detail=$8, source_record_id=$9::uuid, source_version=$10, event_id=NULLIF($11,'')::uuid, delivery_id=NULLIF($12,'')::uuid, result_record_id=$13::uuid, result_version=$14, due_at=$15, revision=revision+1, updated_by=$16, result_role=$17, expires_at=$18, close_reason=$19, replaces=$20, supersedes_key=$21, supersedes_revision=$22, custody_until=CASE WHEN $23 THEN NULL ELSE custody_until END, updated_at=clock_timestamp() WHERE repo=$1 AND campaign=$2 AND kind=$3 AND item_key=$4 RETURNING `+campaignLedgerItemColumns,
			req.Repo, req.Campaign, req.Kind, req.ItemKey, owner, status, summary, detail, srcID, srcVer, eventID, deliveryID, resID, resVer, dueAt, caller, resultRole, expiresAt, closeReason, replacesProse, supKeyPtr, supRevPtr, resetCustody))
	}
	if err != nil {
		return empty, err
	}
	if supersedeKey != "" {
		predItem, pErr := scanCampaignLedgerItem(tx.QueryRow(ctx, `UPDATE cairn.campaign_ledger_item SET status='superseded', close_reason=$5, revision=revision+1, updated_by=$6, updated_at=clock_timestamp() WHERE repo=$1 AND campaign=$2 AND kind='constraint' AND item_key=$3 AND revision=$4 RETURNING `+campaignLedgerItemColumns,
			req.Repo, req.Campaign, supersedeKey, req.Supersedes.Revision, "superseded by "+req.ItemKey, caller))
		if errors.Is(pErr, pgx.ErrNoRows) {
			return empty, failure("VERSION_CONFLICT", "superseded constraint revision changed")
		}
		if pErr != nil {
			return empty, pErr
		}
		if err = s.absorbOwnCampaignLedgerWriteTx(ctx, tx, predItem, true); err != nil {
			return empty, err
		}
	}
	allItems, err := loadCampaignLedgerItemsTx(ctx, tx, req.Repo, req.Campaign, dest.AllowLocal)
	if err != nil {
		return empty, err
	}
	if err = syncCampaignAgentSummariesTx(ctx, tx, camp, allItems); err != nil {
		return empty, err
	}
	if err = s.absorbOwnCampaignLedgerWriteTx(ctx, tx, out, existed); err != nil {
		return empty, err
	}
	return out, nil
}

func (s *Store) GetCampaignLedger(ctx context.Context, req GetCampaignLedgerRequest, dest Destination) (CampaignLedgerSnapshot, error) {
	out := CampaignLedgerSnapshot{
		Schema:      CampaignLedgerSchema,
		Assignments: []CampaignLedgerItem{},
		Decisions:   []CampaignLedgerItem{},
		Blockers:    []CampaignLedgerItem{},
		Holds:       []CampaignLedgerItem{},
		Constraints: []CampaignLedgerItem{},
		Operations:  []CampaignOperationEntry{},
	}
	if err := validEventDestination(dest); err != nil {
		return out, err
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return out, err
	}
	if !workstreamNamePattern.MatchString(req.Campaign) {
		return out, failure("INVALID_REQUEST", "campaign must be 1..64 ASCII letters, digits or _.-")
	}
	if req.Kind != "" && !validLedgerKind(req.Kind) {
		return out, failure("INVALID_REQUEST", "kind must be assignment, decision, blocker, hold or constraint")
	}
	if req.Status != "" {
		if (req.Kind != "" && !validLedgerKindAndStatus(req.Kind, req.Status)) || (req.Kind == "" && !validAnyLedgerStatus(req.Status)) {
			return out, failure("INVALID_REQUEST", "invalid ledger item status filter")
		}
	}
	if req.Owner != "" && !validTeamPrincipal(req.Owner) {
		return out, failure("INVALID_REQUEST", "invalid owner principal")
	}
	if req.ResultRole != "" && !validResultRole(req.ResultRole) {
		return out, failure("INVALID_REQUEST", "result_role must be deliverable or evidence")
	}
	opLimit, err := eventLimit(req.OpLimit)
	if err != nil {
		return out, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	camp, err := readTeamCampaignTx(ctx, tx, repo, req.Campaign, dest.AllowLocal, true)
	if err != nil {
		return out, err
	}
	out.Campaign = camp
	allItems, err := loadCampaignLedgerItemsTx(ctx, tx, repo, req.Campaign, dest.AllowLocal)
	if err != nil {
		return out, err
	}
	out.Counts = computeLedgerCounts(allItems)
	out.DerivedContextSummary = DeriveCampaignAgentSummary(camp, s.channel.Principal, allItems)
	for _, it := range allItems {
		if req.Kind != "" && it.Kind != req.Kind {
			continue
		}
		// Constraint status filters use the read-time effective status, so
		// an unswept expiry matches "expired" and never "active".
		itemStatus := it.Status
		if it.Kind == "constraint" && it.EffectiveStatus != "" {
			itemStatus = it.EffectiveStatus
		}
		if req.Status != "" && itemStatus != req.Status {
			continue
		}
		if req.Owner != "" && it.Owner != req.Owner {
			continue
		}
		if req.ResultRole != "" && it.ResultRole != req.ResultRole {
			continue
		}
		switch it.Kind {
		case "assignment":
			out.Assignments = append(out.Assignments, it)
		case "decision":
			out.Decisions = append(out.Decisions, it)
		case "blocker":
			out.Blockers = append(out.Blockers, it)
		case "hold":
			out.Holds = append(out.Holds, it)
		case "constraint":
			out.Constraints = append(out.Constraints, it)
		}
	}
	caller := s.channel.Principal
	seeAllOps := s.channel.Operator || caller == camp.RootAgent
	rows, err := tx.Query(ctx, `SELECT j.repo, j.campaign, j.caller, j.op_key, j.operation, j.state, COALESCE(j.source_request_id::text,''), j.action_request_id::text, COALESCE(j.reply_request_id::text,''), CASE WHEN m.record_id IS NOT NULL AND m.lifecycle='active' AND sv.payload_deleted_by IS NULL AND (m.sensitivity='shareable' OR $5) THEN j.source_record_id::text END, CASE WHEN m.record_id IS NOT NULL AND m.lifecycle='active' AND sv.payload_deleted_by IS NULL AND (m.sensitivity='shareable' OR $5) THEN j.source_version END, COALESCE(CASE WHEN de.event_id IS NOT NULL AND (de.sensitivity='shareable' OR $5) THEN j.delivery_id::text END,''), COALESCE(CASE WHEN e.event_id IS NOT NULL AND (e.sensitivity='shareable' OR $5) THEN j.event_id::text END,''), COALESCE(CASE WHEN re.event_id IS NOT NULL AND (re.sensitivity='shareable' OR $5) THEN j.reply_event_id::text END,''), j.created_at, j.updated_at FROM cairn.campaign_operation_journal j LEFT JOIN cairn.memory_record m ON m.record_id=j.source_record_id LEFT JOIN cairn.record_version sv ON sv.record_id=j.source_record_id AND sv.version=j.source_version LEFT JOIN cairn.agent_delivery dl ON dl.delivery_id=j.delivery_id LEFT JOIN cairn.agent_event de ON de.event_id=dl.event_id LEFT JOIN cairn.agent_event e ON e.event_id=j.event_id LEFT JOIN cairn.agent_event re ON re.event_id=j.reply_event_id WHERE j.repo=$1 AND j.campaign=$2 AND ($3 OR j.caller=$4) AND (j.sensitivity='shareable' OR $5) ORDER BY j.updated_at DESC, j.op_key LIMIT $6`,
		repo, req.Campaign, seeAllOps, caller, dest.AllowLocal, opLimit)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var op CampaignOperationEntry
		var srcID *string
		var srcVer *int
		if err = rows.Scan(&op.Repo, &op.Campaign, &op.Caller, &op.OpKey, &op.Operation, &op.State, &op.SourceRequestID, &op.ActionRequestID, &op.ReplyRequestID, &srcID, &srcVer, &op.DeliveryID, &op.EventID, &op.ReplyEventID, &op.CreatedAt, &op.UpdatedAt); err != nil {
			return out, err
		}
		if srcID != nil && srcVer != nil {
			op.Source = &RecordVersionRef{RecordID: *srcID, Version: *srcVer}
		}
		out.Operations = append(out.Operations, op)
	}
	return out, rows.Err()
}

func (s *Store) SyncCampaignContext(ctx context.Context, req SyncCampaignContextRequest, dest Destination) (SyncCampaignContextResult, error) {
	var empty SyncCampaignContextResult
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
	if !workstreamNamePattern.MatchString(req.Campaign) {
		return empty, failure("INVALID_REQUEST", "campaign must be 1..64 ASCII letters, digits or _.-")
	}
	if req.Session != nil && s.session != nil && *req.Session != s.session.Ref {
		return empty, failure("INVALID_REQUEST", "conflicting session identity")
	}
	sessionRef := req.Session
	if sessionRef == nil && s.session != nil {
		cp := s.session.Ref
		sessionRef = &cp
	}
	if sessionRef != nil {
		if err := sessionRef.Validate(); err != nil {
			return empty, err
		}
	}
	req.Session = sessionRef
	input := struct {
		SyncCampaignContextRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	guard := func(tx pgx.Tx) error {
		var curSens string
		err := tx.QueryRow(ctx, `SELECT sensitivity FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2`, req.Repo, req.Campaign).Scan(&curSens)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if curSens == "local" && !dest.AllowLocal {
			return failure("NOT_FOUND", "team campaign not found")
		}
		return nil
	}
	return mutate(ctx, s.eventTransaction(req.Repo), "ledger-sync-context", req.RequestID, input, func(tx pgx.Tx) (SyncCampaignContextResult, error) {
		camp, err := readTeamCampaignTx(ctx, tx, req.Repo, req.Campaign, dest.AllowLocal, true)
		if err != nil {
			return empty, err
		}
		items, err := loadCampaignLedgerItemsTx(ctx, tx, req.Repo, req.Campaign, dest.AllowLocal)
		if err != nil {
			return empty, err
		}
		principal := s.channel.Principal
		if sessionRef != nil {
			principal = "agent/" + sessionRef.AgentID
		}
		summary := DeriveCampaignAgentSummary(camp, principal, items)
		res := SyncCampaignContextResult{
			Repo:                  req.Repo,
			Campaign:              req.Campaign,
			Principal:             principal,
			DerivedContextSummary: summary,
		}
		if sessionRef != nil {
			if !camp.Active {
				return empty, failure("INVALID_REQUEST", "cannot sync session context from an inactive campaign")
			}
			enrolled := principal == camp.RootAgent
			for _, m := range camp.Members {
				if m.Active && m.Member == principal {
					enrolled = true
					break
				}
			}
			if !enrolled {
				return empty, failure("AUTHORITY_DENIED", "session is not an active member of this campaign")
			}
			ownerPrincipal := s.channel.Principal
			if s.session != nil {
				ownerPrincipal = s.session.Profile
			}
			cur, err := currentAgentSession(ctx, tx, *sessionRef, ownerPrincipal, s.channel.Repo, true, dest)
			if err != nil {
				return empty, err
			}
			if err = activeAgent(cur); err != nil {
				return empty, err
			}
			if camp.Sensitivity == "local" && !dest.AllowLocal {
				return empty, failure("NOT_FOUND", "team campaign not found")
			}
			var sessVis string
			if err = tx.QueryRow(ctx, `SELECT visibility FROM cairn.agent_session WHERE agent_id=$1`, sessionRef.AgentID).Scan(&sessVis); err != nil {
				return empty, err
			}
			if camp.Sensitivity == "local" && sessVis != "local" {
				return empty, failure("DESTINATION_PROHIBITED", "cannot write local campaign summary into hosted session metadata")
			}
			cur.Metadata.LedgerSummary = summary
			updated, err := scanAgentSession(tx.QueryRow(ctx, `UPDATE cairn.agent_session SET metadata=$2,context_revision=context_revision+1,last_seen=clock_timestamp(),expires_at=clock_timestamp()+interval '90 seconds' WHERE agent_id=$1 RETURNING `+agentSessionColumns, sessionRef.AgentID, cur.Metadata))
			if err != nil {
				return empty, err
			}
			res.Agent = &updated
		}
		return res, nil
	}, guard)
}

var _ = sha256.New
var _ = hex.EncodeToString
var _ = json.Marshal
var _ = uuid.NewString
