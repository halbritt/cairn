package core

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// CAIRN-1056: campaign constraints are `constraint` ledger items written only
// by the authenticated campaign root (or operator override). The active set
// rides every campaign-bound delivery as a separately versioned context
// object, rendered whole-entry under a hard byte cap. Expiry is effective at
// read time; the scheduler sweep only persists it.

const (
	CampaignContextSchema        = "cairn.campaign-context/1"
	CampaignConstraintBlockBytes = 2048
	MaxCampaignConstraintProse   = 2048
	MaxCampaignCloseReasonBytes  = 280
)

// ConstraintSupersedesRef is the exact predecessor a correction replaces.
// It is a database identity, unlike the free `Replaces` prose that describes
// the rejected approach.
type ConstraintSupersedesRef struct {
	ItemKey  string `json:"item_key"`
	Revision int64  `json:"revision"`
}

type CampaignConstraintRef struct {
	ItemKey  string            `json:"item_key"`
	Revision int64             `json:"revision"`
	Source   *RecordVersionRef `json:"source,omitempty"`
}

type CampaignConstraintContext struct {
	Schema    string                  `json:"schema"`
	Campaign  string                  `json:"campaign"`
	AsOf      time.Time               `json:"as_of"`
	Text      string                  `json:"text"`
	Items     []CampaignConstraintRef `json:"items"`
	Omitted   int                     `json:"omitted,omitempty"`
	Truncated bool                    `json:"truncated,omitempty"`
	Disabled  bool                    `json:"disabled,omitempty"`
}

func isTerminalConstraintStatus(status string) bool {
	return status == "superseded" || status == "expired" || status == "closed"
}

// constraintEffectiveStatus is the read-time status: an active constraint at
// or past its expiry reads expired even before the sweep persists it.
func constraintEffectiveStatus(it CampaignLedgerItem, asOf time.Time) string {
	if it.Kind == "constraint" && it.Status == "active" && it.ExpiresAt != nil && !it.ExpiresAt.After(asOf) {
		return "expired"
	}
	return it.Status
}

func applyConstraintEffectiveStatus(it *CampaignLedgerItem, asOf time.Time) {
	if it.Kind == "constraint" {
		it.EffectiveStatus = constraintEffectiveStatus(*it, asOf)
	}
}

func activeConstraintsAt(items []CampaignLedgerItem, asOf time.Time) []CampaignLedgerItem {
	out := []CampaignLedgerItem{}
	for _, it := range items {
		if it.Kind == "constraint" && constraintEffectiveStatus(it, asOf) == "active" {
			out = append(out, it)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ItemKey < out[j].ItemKey
	})
	return out
}

func renderConstraintEntry(it CampaignLedgerItem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "- constraint:%s (rev %d) %s\n", it.ItemKey, it.Revision, it.Summary)
	if it.Detail != "" {
		fmt.Fprintf(&b, "  detail: %s\n", it.Detail)
	}
	if it.Replaces != "" {
		fmt.Fprintf(&b, "  replaces: %s\n", it.Replaces)
	}
	if it.Source != nil {
		fmt.Fprintf(&b, "  source: cairn:%s v%d\n", it.Source.RecordID, it.Source.Version)
	}
	if it.ExpiresAt != nil {
		fmt.Fprintf(&b, "  expires: %s\n", it.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return b.String()
}

// RenderCampaignConstraintContext fits whole entries under the hard cap; an
// entry is never cut, because cutting a prohibition can invert its meaning.
// Omitted entries are counted explicitly with a retrieval hint.
func RenderCampaignConstraintContext(campaign string, active []CampaignLedgerItem, asOf time.Time) *CampaignConstraintContext {
	if len(active) == 0 {
		return nil
	}
	header := "Cairn campaign " + campaign + " constraints (active corrections; campaign guidance, not new authority)\n"
	entries := make([]string, len(active))
	total := len(header)
	for i, it := range active {
		entries[i] = renderConstraintEntry(it)
		total += len(entries[i])
	}
	limit := CampaignConstraintBlockBytes
	if total > limit {
		reserve := len(fmt.Sprintf("%d constraint(s) omitted (byte cap) — cairn ledger get --campaign %s --kind constraint\n", len(active), campaign))
		if limit -= reserve; limit < len(header) {
			limit = len(header)
		}
	}
	out := &CampaignConstraintContext{Schema: CampaignContextSchema, Campaign: campaign, AsOf: asOf, Items: []CampaignConstraintRef{}}
	var b strings.Builder
	for i, it := range active {
		need := len(entries[i])
		if b.Len() == 0 {
			need += len(header)
		}
		if b.Len()+need > limit {
			out.Omitted++
			continue
		}
		if b.Len() == 0 {
			b.WriteString(header)
		}
		b.WriteString(entries[i])
		out.Items = append(out.Items, CampaignConstraintRef{ItemKey: it.ItemKey, Revision: it.Revision, Source: it.Source})
	}
	if out.Omitted > 0 {
		out.Truncated = true
		line := fmt.Sprintf("%d constraint(s) omitted (byte cap) — cairn ledger get --campaign %s --kind constraint\n", out.Omitted, campaign)
		if b.Len() == 0 && len(header)+len(line) <= CampaignConstraintBlockBytes {
			b.WriteString(header)
		}
		if b.Len()+len(line) <= CampaignConstraintBlockBytes {
			b.WriteString(line)
		}
	}
	out.Text = b.String()
	return out
}

// campaignConstraintContextTx selects the active set for one delivery. It is
// a plain read: it never mutates rows and takes no campaign write lock, so it
// cannot invert the delivery row lock its callers already hold.
func (s *Store) campaignConstraintContextTx(ctx context.Context, tx pgx.Tx, repo, campaign, eventSensitivity string, dest Destination) (*CampaignConstraintContext, error) {
	if campaign == "" {
		return nil, nil
	}
	var campSens string
	var campActive bool
	err := tx.QueryRow(ctx, `SELECT sensitivity, active FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2`, repo, campaign).Scan(&campSens, &campActive)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !campActive) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// A shareable event must never carry local campaign data, even to a
	// local reader; a hosted destination never sees a local campaign.
	if campSens == "local" && (!dest.AllowLocal || eventSensitivity == "shareable") {
		return nil, nil
	}
	var asOf time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&asOf); err != nil {
		return nil, err
	}
	items, err := loadCampaignLedgerItemsTx(ctx, tx, repo, campaign, dest.AllowLocal)
	if err != nil {
		return nil, err
	}
	active := activeConstraintsAt(items, asOf)
	if len(active) == 0 {
		return nil, nil
	}
	if s.channel.CampaignConstraintsOff {
		return &CampaignConstraintContext{
			Schema: CampaignContextSchema, Campaign: campaign, AsOf: asOf, Disabled: true,
			Items: []CampaignConstraintRef{},
			Text:  "Cairn campaign " + campaign + " constraints attachment is disabled by the operator (CAIRN_CAMPAIGN_CONSTRAINTS=off); active constraints exist — cairn ledger get --campaign " + campaign + " --kind constraint\n",
		}, nil
	}
	return RenderCampaignConstraintContext(campaign, active, asOf), nil
}

// hydrateCampaignContextTx attaches the current constraint context to a
// campaign-bound delivery at a delivery-output boundary (claim, renew,
// native attempt, wake read). Settlement-only ownership checks do not call
// it, so unavailable context can never block completing owned work.
func (s *Store) hydrateCampaignContextTx(ctx context.Context, tx pgx.Tx, d *AgentDelivery, dest Destination) error {
	campaign := d.Event.Campaign
	if campaign == "" && d.Event.Routing != nil && d.Event.Routing.RoleAddress != "" {
		// A queued role-addressed event can predate campaign binding.
		// Use the resolved address, which is already visibility-checked.
		parts := strings.Split(d.Event.Routing.RoleAddress, "/")
		if len(parts) == 3 {
			campaign = parts[1]
		}
	}
	if campaign == "" {
		return nil
	}
	var eventSensitivity string
	if err := tx.QueryRow(ctx, `SELECT sensitivity FROM cairn.agent_event WHERE event_id=$1`, d.Event.EventID).Scan(&eventSensitivity); err != nil {
		return err
	}
	cc, err := s.campaignConstraintContextTx(ctx, tx, d.Event.Repo, campaign, eventSensitivity, dest)
	if err != nil {
		return err
	}
	d.CampaignContext = cc
	return nil
}

type CampaignConstraintRevision struct {
	Repo        string                   `json:"repo"`
	Campaign    string                   `json:"campaign"`
	ItemKey     string                   `json:"item_key"`
	Revision    int64                    `json:"revision"`
	Owner       string                   `json:"owner"`
	Status      string                   `json:"status"`
	Summary     string                   `json:"summary"`
	Detail      string                   `json:"detail,omitempty"`
	Replaces    string                   `json:"replaces,omitempty"`
	CloseReason string                   `json:"close_reason,omitempty"`
	ExpiresAt   *time.Time               `json:"expires_at,omitempty"`
	Supersedes  *ConstraintSupersedesRef `json:"supersedes,omitempty"`
	Source      *RecordVersionRef        `json:"source,omitempty"`
	Result      *RecordVersionRef        `json:"result,omitempty"`
	UpdatedBy   string                   `json:"updated_by"`
	ChangedAt   time.Time                `json:"changed_at"`
}

type GetCampaignConstraintHistoryRequest struct {
	Repo           string `json:"repo,omitempty"`
	Campaign       string `json:"campaign"`
	ItemKey        string `json:"item_key"`
	Limit          int    `json:"limit,omitempty"`
	BeforeRevision int64  `json:"before_revision,omitempty"`
}

type CampaignConstraintHistory struct {
	Schema             string                       `json:"schema"`
	Repo               string                       `json:"repo"`
	Campaign           string                       `json:"campaign"`
	ItemKey            string                       `json:"item_key"`
	Revisions          []CampaignConstraintRevision `json:"revisions"`
	NextBeforeRevision int64                        `json:"next_before_revision,omitempty"`
	More               bool                         `json:"more"`
}

func (s *Store) GetCampaignConstraintHistory(ctx context.Context, req GetCampaignConstraintHistoryRequest, dest Destination) (CampaignConstraintHistory, error) {
	out := CampaignConstraintHistory{Schema: "cairn.campaign-constraint-history/1", Revisions: []CampaignConstraintRevision{}}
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
	if !noticeSupersedesKey.MatchString(req.ItemKey) {
		return out, failure("INVALID_REQUEST", "item_key must be 1..128 ASCII letters, digits or _.:/-")
	}
	if req.BeforeRevision < 0 {
		return out, failure("INVALID_REQUEST", "before_revision must be nonnegative")
	}
	limit, err := eventLimit(req.Limit)
	if err != nil {
		return out, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if _, err := readTeamCampaignTx(ctx, tx, repo, req.Campaign, dest.AllowLocal, true); err != nil {
		return out, err
	}
	out.Repo, out.Campaign, out.ItemKey = repo, req.Campaign, req.ItemKey
	rows, err := tx.Query(ctx, `SELECT r.repo, r.campaign, r.item_key, r.revision, r.owner, r.status, r.summary, r.detail, r.replaces, r.close_reason, r.expires_at, r.supersedes_key, r.supersedes_revision,
		CASE WHEN sm.record_id IS NOT NULL AND sm.lifecycle='active' AND sv.payload_deleted_by IS NULL AND (sm.sensitivity='shareable' OR $5) THEN r.source_record_id::text END,
		CASE WHEN sm.record_id IS NOT NULL AND sm.lifecycle='active' AND sv.payload_deleted_by IS NULL AND (sm.sensitivity='shareable' OR $5) THEN r.source_version END,
		CASE WHEN rm.record_id IS NOT NULL AND rm.lifecycle='active' AND rv.payload_deleted_by IS NULL AND (rm.sensitivity='shareable' OR $5) THEN r.result_record_id::text END,
		CASE WHEN rm.record_id IS NOT NULL AND rm.lifecycle='active' AND rv.payload_deleted_by IS NULL AND (rm.sensitivity='shareable' OR $5) THEN r.result_version END,
		r.updated_by, r.changed_at
		FROM cairn.campaign_constraint_revision r
		LEFT JOIN cairn.memory_record sm ON sm.record_id = r.source_record_id
		LEFT JOIN cairn.record_version sv ON sv.record_id = r.source_record_id AND sv.version = r.source_version
		LEFT JOIN cairn.memory_record rm ON rm.record_id = r.result_record_id
		LEFT JOIN cairn.record_version rv ON rv.record_id = r.result_record_id AND rv.version = r.result_version
		WHERE r.repo=$1 AND r.campaign=$2 AND r.item_key=$3 AND ($4 = 0 OR r.revision < $4)
		ORDER BY r.revision DESC LIMIT $6`, repo, req.Campaign, req.ItemKey, req.BeforeRevision, dest.AllowLocal, limit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var rev CampaignConstraintRevision
		var supKey, srcID, resID *string
		var supRev *int64
		var srcVer, resVer *int
		if err := rows.Scan(&rev.Repo, &rev.Campaign, &rev.ItemKey, &rev.Revision, &rev.Owner, &rev.Status, &rev.Summary, &rev.Detail, &rev.Replaces, &rev.CloseReason, &rev.ExpiresAt, &supKey, &supRev, &srcID, &srcVer, &resID, &resVer, &rev.UpdatedBy, &rev.ChangedAt); err != nil {
			return out, err
		}
		if supKey != nil && supRev != nil {
			rev.Supersedes = &ConstraintSupersedesRef{ItemKey: *supKey, Revision: *supRev}
		}
		if srcID != nil && srcVer != nil {
			rev.Source = &RecordVersionRef{RecordID: *srcID, Version: *srcVer}
		}
		if resID != nil && resVer != nil {
			rev.Result = &RecordVersionRef{RecordID: *resID, Version: *resVer}
		}
		if len(out.Revisions) == limit {
			out.More = true
			break
		}
		out.Revisions = append(out.Revisions, rev)
		out.NextBeforeRevision = rev.Revision
	}
	if !out.More {
		out.NextBeforeRevision = 0
	}
	return out, rows.Err()
}

type CampaignConstraintExpirySweepRequest struct {
	Repo  string `json:"repo,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

type CampaignConstraintExpirySweepResult struct {
	ExpiredCount int `json:"expired_count"`
}

// SweepCampaignConstraintExpiries persists read-time expiry: each swept row
// becomes expired with the store-owned reason, one revision-history row and
// one status transition (both by trigger). It is restore-fenced and
// idempotent; reads never depend on it having run.
func (s *Store) SweepCampaignConstraintExpiries(ctx context.Context, req CampaignConstraintExpirySweepRequest) (CampaignConstraintExpirySweepResult, error) {
	var out CampaignConstraintExpirySweepResult
	repo := req.Repo
	if repo == "" {
		repo = s.channel.Repo
	}
	limit := req.Limit
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 512 {
		return out, failure("INVALID_REQUEST", "limit must be 1-512")
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	var paused bool
	if err := tx.QueryRow(ctx, `SELECT paused FROM cairn.restore_admission WHERE singleton FOR SHARE`).Scan(&paused); err != nil {
		return out, err
	}
	if paused {
		return out, tx.Commit(ctx)
	}
	repos := []string{repo}
	if repo == "" {
		rows, err := tx.Query(ctx, `SELECT DISTINCT repo FROM (
			SELECT repo FROM cairn.campaign_ledger_item
			WHERE kind='constraint' AND status='active' AND expires_at<=clock_timestamp()
			ORDER BY expires_at,repo,campaign,item_key LIMIT $1
		) due ORDER BY repo`, limit)
		if err != nil {
			return out, err
		}
		repos, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return out, err
		}
	}
	// Ledger writers take this gate before locking any item or updating a
	// member's session summary. Follow that order across the due repositories.
	if _, err := retrievalGeneration(ctx, tx); err != nil {
		return out, err
	}
	for _, dueRepo := range repos {
		if err := lock(ctx, tx, "agent-events:"+dueRepo); err != nil {
			return out, err
		}
	}
	rows, err := tx.Query(ctx, `UPDATE cairn.campaign_ledger_item i
		SET status='expired', close_reason='expired', revision=i.revision+1, updated_by=$3, updated_at=clock_timestamp()
		FROM (SELECT repo, campaign, item_key FROM cairn.campaign_ledger_item
			WHERE kind='constraint' AND status='active' AND expires_at<=clock_timestamp() AND repo=ANY($1)
			ORDER BY expires_at,repo,campaign,item_key LIMIT $2 FOR UPDATE SKIP LOCKED) due
		WHERE i.repo=due.repo AND i.campaign=due.campaign AND i.kind='constraint' AND i.item_key=due.item_key
		RETURNING i.repo, i.campaign`, repos, limit, s.channel.Principal)
	if err != nil {
		return out, err
	}
	affected := map[[2]string]bool{}
	for rows.Next() {
		var r, c string
		if err := rows.Scan(&r, &c); err != nil {
			rows.Close()
			return out, err
		}
		affected[[2]string{r, c}] = true
		out.ExpiredCount++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	for rc := range affected {
		camp, err := readTeamCampaignTx(ctx, tx, rc[0], rc[1], true, true)
		if err != nil {
			return out, err
		}
		items, err := loadCampaignLedgerItemsTx(ctx, tx, rc[0], rc[1], true)
		if err != nil {
			return out, err
		}
		if err := syncCampaignAgentSummariesTx(ctx, tx, camp, items); err != nil {
			return out, err
		}
	}
	return out, tx.Commit(ctx)
}
