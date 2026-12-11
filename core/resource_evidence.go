package core

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

const ResourceEvidenceSchema = "cairn.resource-evidence/1"
const MaxResourceEvidenceRows = 10000
const DefaultResourceEvidenceRows = 2000

type ResourceEvidenceRequest struct {
	Repo       string     `json:"repo"`
	Campaign   string     `json:"campaign"`
	Since      *time.Time `json:"since,omitempty"`
	Until      *time.Time `json:"until,omitempty"`
	ReceiptIDs []string   `json:"receipt_ids,omitempty"`
	MaxRows    int        `json:"max_rows,omitempty"`
}

type ResourceAssignment struct {
	ItemKey      string            `json:"item_key"`
	Owner        string            `json:"owner"`
	LedgerStatus string            `json:"ledger_status"`
	EventID      string            `json:"event_id,omitempty"`
	DeliveryID   string            `json:"delivery_id,omitempty"`
	Result       *RecordVersionRef `json:"result,omitempty"`
	Revision     int64             `json:"revision"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

type ResourceDelivery struct {
	DeliveryID  string            `json:"delivery_id"`
	EventID     string            `json:"event_id"`
	Consumer    string            `json:"consumer"`
	State       string            `json:"state"`
	Attempts    int               `json:"attempts"`
	Result      *RecordVersionRef `json:"result,omitempty"`
	CreatedAt   time.Time         `json:"available_at"`
	CompletedAt *time.Time        `json:"completed_at,omitempty"`
}

type ResourceAttempt struct {
	Namespace    string     `json:"namespace"`
	AttemptID    string     `json:"attempt_id"`
	DeliveryID   string     `json:"delivery_id,omitempty"`
	DeliveryIDs  []string   `json:"delivery_ids,omitempty"`
	ReceiptID    string     `json:"receipt_id,omitempty"`
	State        string     `json:"state"`
	ProcessState string     `json:"process_state,omitempty"`
	NativeTurnID string     `json:"native_turn_id,omitempty"`
	AgentID      string     `json:"agent_id,omitempty"`
	ExecutionID  string     `json:"execution_id,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
}

type ResourceReissue struct {
	DeliveryID string    `json:"delivery_id"`
	EventID    string    `json:"event_id"`
	Operator   string    `json:"operator"`
	At         time.Time `json:"at"`
}

type ResourceRun struct {
	ReceiptID           string    `json:"receipt_id"`
	TaskID              string    `json:"task_id"`
	RunID               string    `json:"run_id"`
	CompiledAt          time.Time `json:"compiled_at"`
	ProcessState        string    `json:"process_state"`
	DelegationAttemptID string    `json:"delegation_attempt_id,omitempty"`
}

type ResourceAssessment struct {
	ReceiptID      string    `json:"receipt_id"`
	Version        int       `json:"version"`
	TaskOutcome    string    `json:"task_outcome"`
	FailureDomain  string    `json:"failure_domain"`
	FailureKind    string    `json:"failure_kind"`
	Witness        string    `json:"witness"`
	Method         string    `json:"method,omitempty"`
	ErrorSignature string    `json:"error_signature_sha256,omitempty"`
	ObservedAt     time.Time `json:"observed_at"`
}

type ResourceSelectorCall struct {
	Ordinal                  int     `json:"ordinal"`
	Stage                    string  `json:"stage"`
	Outcome                  string  `json:"outcome"`
	Model                    *string `json:"model"`
	ModelSource              *string `json:"model_source"`
	InputTokens              *int64  `json:"input_tokens"`
	OutputTokens             *int64  `json:"output_tokens"`
	CacheCreationInputTokens *int64  `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int64  `json:"cache_read_input_tokens"`
	ReasoningTokens          *int64  `json:"reasoning_tokens"`
	PartialUsage             *bool   `json:"partial_usage"`
	CostUSD                  *string `json:"cost_usd"`
}

type ResourceRecallObservation struct {
	ObservationID string                 `json:"observation_id"`
	Harness       string                 `json:"harness"`
	Status        string                 `json:"status"`
	Method        string                 `json:"method"`
	Caller        string                 `json:"caller"`
	ObservedAt    time.Time              `json:"observed_at"`
	ReceiptIDs    []string               `json:"receipt_ids"`
	AttemptID     string                 `json:"attempt_id,omitempty"`
	DeliveryID    string                 `json:"delivery_id,omitempty"`
	SelectorCalls []ResourceSelectorCall `json:"selector_calls"`
}

type ResourceCaptureObservation struct {
	ObservationID            string    `json:"observation_id"`
	Harness                  string    `json:"harness"`
	Method                   string    `json:"method"`
	Caller                   string    `json:"caller"`
	SessionSHA256            string    `json:"session_sha256"`
	Outcome                  string    `json:"outcome"`
	SelectorOutcome          *string   `json:"selector_outcome"`
	RequestedModel           *string   `json:"requested_model"`
	ReportedModel            *string   `json:"reported_model"`
	InputTokens              *int64    `json:"input_tokens"`
	OutputTokens             *int64    `json:"output_tokens"`
	CacheCreationInputTokens *int64    `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int64    `json:"cache_read_input_tokens"`
	ReasoningTokens          *int64    `json:"reasoning_tokens"`
	PartialUsage             *bool     `json:"partial_usage"`
	CostUSD                  *string   `json:"cost_usd"`
	AttemptID                string    `json:"attempt_id,omitempty"`
	DeliveryID               string    `json:"delivery_id,omitempty"`
	ObservedAt               time.Time `json:"observed_at"`
}

type ResourceEvidenceCounts struct {
	Assignments                int `json:"assignments"`
	Deliveries                 int `json:"deliveries"`
	UnlinkedDispatchDeliveries int `json:"unlinked_dispatch_deliveries"`
	Attempts                   int `json:"attempts"`
	Reissues                   int `json:"reissues"`
	Runs                       int `json:"runs"`
	Assessments                int `json:"assessments"`
	RecallObservations         int `json:"recall_observations"`
	SelectorCalls              int `json:"selector_calls"`
	CaptureObservations        int `json:"capture_observations"`
	UnlinkedRecallInWindow     int `json:"unlinked_recall_observations_in_window"`
}

type ResourceEvidence struct {
	Schema      string               `json:"schema"`
	Repo        string               `json:"repo"`
	Campaign    string               `json:"campaign"`
	SnapshotAt  time.Time            `json:"snapshot_at"`
	Since       *time.Time           `json:"since,omitempty"`
	Until       *time.Time           `json:"until,omitempty"`
	Assignments []ResourceAssignment `json:"assignments"`
	Deliveries  []ResourceDelivery   `json:"deliveries"`
	// UnlinkedDispatchDeliveries are deliveries of journaled campaign
	// send/publish events in the window that no current ledger item names.
	// A re-dispatch under the same item key overwrites the item's event and
	// delivery, so earlier dispatches survive only here.
	UnlinkedDispatchDeliveries []ResourceDelivery           `json:"unlinked_dispatch_deliveries"`
	Attempts                   []ResourceAttempt            `json:"attempts"`
	Reissues                   []ResourceReissue            `json:"reissues"`
	Runs                       []ResourceRun                `json:"runs"`
	Assessments                []ResourceAssessment         `json:"assessments"`
	RecallObservations         []ResourceRecallObservation  `json:"recall_observations"`
	CaptureObservations        []ResourceCaptureObservation `json:"capture_observations"`
	RunRetrievals              []ResourceRunRetrieval       `json:"run_retrievals"`
	Counts                     ResourceEvidenceCounts       `json:"counts"`
	Gaps                       []string                     `json:"gaps"`
	Interpretation             string                       `json:"interpretation"`
}

// resourceRowBudget bounds every exported row, including selector calls and
// delegation attempts. Each query asks for at most one row past the remaining
// budget, so overflow is detected without loading an unbounded result.
type resourceRowBudget struct {
	used, max int
}

func (b *resourceRowBudget) limit() int {
	return b.max - b.used + 1
}

func (b *resourceRowBudget) take(n int) error {
	b.used += n
	if b.used > b.max {
		return failure("BUDGET_REFUSED", "resource evidence exceeds max_rows bound; narrow the window or raise max_rows")
	}
	return nil
}

type ResourceRunRetrieval struct {
	RunReceiptID       string `json:"run_receipt_id"`
	RetrievalReceiptID string `json:"retrieval_receipt_id"`
	Method             string `json:"method"`
	Observer           string `json:"observer"`
}

// ResourceEvidence is a bounded, payload-free, local-operator export of the
// retained rows an offline run-resource report may join. It never exposes
// summaries, detail, reasons, prompts, commands, or lease identifiers.
func (s *Store) ResourceEvidence(ctx context.Context, req ResourceEvidenceRequest) (ResourceEvidence, error) {
	out := ResourceEvidence{Schema: ResourceEvidenceSchema, Assignments: []ResourceAssignment{}, Deliveries: []ResourceDelivery{}, UnlinkedDispatchDeliveries: []ResourceDelivery{}, Attempts: []ResourceAttempt{}, Reissues: []ResourceReissue{}, Runs: []ResourceRun{}, Assessments: []ResourceAssessment{}, RecallObservations: []ResourceRecallObservation{}, CaptureObservations: []ResourceCaptureObservation{}, RunRetrievals: []ResourceRunRetrieval{}, Gaps: []string{}}
	if !s.channel.Operator || s.channel.Repo != "" {
		return out, failure("AUTHORITY_DENIED", "resource evidence export requires an unscoped operator channel")
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return out, err
	}
	if !workstreamNamePattern.MatchString(req.Campaign) {
		return out, failure("INVALID_REQUEST", "campaign must be 1..64 ASCII letters, digits or _.-")
	}
	if req.Since != nil && req.Until != nil && !req.Since.Before(*req.Until) {
		return out, failure("INVALID_REQUEST", "since must be before until")
	}
	maxRows := req.MaxRows
	if maxRows == 0 {
		maxRows = DefaultResourceEvidenceRows
	}
	if maxRows < 1 || maxRows > MaxResourceEvidenceRows {
		return out, failure("INVALID_REQUEST", "max_rows must be 1..10000")
	}
	for _, id := range req.ReceiptIDs {
		if validID(id) != nil {
			return out, failure("INVALID_REQUEST", "receipt_ids must be UUIDs")
		}
	}
	if len(req.ReceiptIDs) > 512 {
		return out, failure("INVALID_REQUEST", "receipt_ids exceeds 512 entries")
	}
	out.Repo, out.Campaign, out.Since, out.Until = repo, req.Campaign, req.Since, req.Until
	out.Interpretation = "Payload-free retained evidence for offline campaign accounting. Ledger status and delivery state are process state, not acceptance; only a versioned run assessment in this export may classify an assignment as accepted. Selector usage is hook testimony with nullable fields: null means unobserved, never zero. Unlinked dispatch deliveries belong to journaled campaign sends or publishes that no current ledger item names (for example an earlier dispatch of a re-dispatched item); their attempts and selector usage are exported but not attributed to an assignment."

	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(context.Background())
	if err := tx.QueryRow(ctx, `SELECT transaction_timestamp()`).Scan(&out.SnapshotAt); err != nil {
		return out, err
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2)`, repo, req.Campaign).Scan(&exists); err != nil {
		return out, err
	}
	if !exists {
		return out, failure("NOT_FOUND", "team campaign not found in repository")
	}
	budget := &resourceRowBudget{max: maxRows}
	gap := func(g string) {
		for _, e := range out.Gaps {
			if e == g {
				return
			}
		}
		out.Gaps = append(out.Gaps, g)
	}

	rows, err := tx.Query(ctx, `SELECT item_key,owner,status,COALESCE(event_id::text,''),COALESCE(delivery_id::text,''),result_record_id::text,result_version,revision,created_at,updated_at FROM cairn.campaign_ledger_item WHERE repo=$1 AND campaign=$2 AND kind='assignment' AND ($3::timestamptz IS NULL OR created_at>=$3) AND ($4::timestamptz IS NULL OR created_at<$4) ORDER BY created_at,item_key LIMIT $5`, repo, req.Campaign, req.Since, req.Until, budget.limit())
	if err != nil {
		return out, err
	}
	for rows.Next() {
		if err := budget.take(1); err != nil {
			rows.Close()
			return out, err
		}
		var a ResourceAssignment
		var resID *string
		var resVer *int
		if err := rows.Scan(&a.ItemKey, &a.Owner, &a.LedgerStatus, &a.EventID, &a.DeliveryID, &resID, &resVer, &a.Revision, &a.CreatedAt, &a.UpdatedAt); err != nil {
			rows.Close()
			return out, err
		}
		if resID != nil && resVer != nil {
			a.Result = &RecordVersionRef{*resID, *resVer}
		}
		out.Assignments = append(out.Assignments, a)
		if a.DeliveryID == "" && a.EventID == "" {
			gap("assignment_without_delivery_or_event")
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	rows.Close()

	eventIDs, deliveryIDs := []string{}, []string{}
	for _, a := range out.Assignments {
		if a.EventID != "" {
			eventIDs = append(eventIDs, a.EventID)
		}
		if a.DeliveryID != "" {
			deliveryIDs = append(deliveryIDs, a.DeliveryID)
		}
	}
	drows, err := tx.Query(ctx, `SELECT d.delivery_id::text,d.event_id::text,d.consumer,d.state,d.attempts,d.result_id::text,d.result_version,d.available_at,d.completed_at FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) WHERE e.repo=$1 AND (d.delivery_id::text=ANY($2::text[]) OR d.event_id::text=ANY($3::text[])) ORDER BY d.available_at,d.delivery_id LIMIT $4`, repo, deliveryIDs, eventIDs, budget.limit())
	if err != nil {
		return out, err
	}
	if out.Deliveries, err = scanResourceDeliveries(drows, budget); err != nil {
		return out, err
	}
	seenDelivery := map[string]bool{}
	for _, d := range out.Deliveries {
		seenDelivery[d.DeliveryID] = true
		if !containsStr(deliveryIDs, d.DeliveryID) {
			deliveryIDs = append(deliveryIDs, d.DeliveryID)
		}
	}
	for _, a := range out.Assignments {
		if a.DeliveryID != "" && !seenDelivery[a.DeliveryID] {
			gap("assignment_delivery_not_in_repository")
		}
	}
	// The ledger keeps only an item's current event and delivery, so a
	// re-dispatch under the same item key hides the earlier dispatch. Include
	// journaled sends/publications and campaign-bound requests published
	// directly through the event API, without inferring any assignment link.
	urows, err := tx.Query(ctx, `SELECT d.delivery_id::text,d.event_id::text,d.consumer,d.state,d.attempts,d.result_id::text,d.result_version,d.available_at,d.completed_at
		FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
		WHERE e.repo=$1 AND ((e.campaign=$2 AND e.kind='request') OR d.event_id IN (
			SELECT j.event_id FROM cairn.campaign_operation_journal j
			WHERE j.repo=$1 AND j.campaign=$2 AND j.operation IN ('send','publish') AND j.event_id IS NOT NULL))
		AND NOT EXISTS (SELECT 1 FROM cairn.campaign_ledger_item i WHERE i.repo=$1 AND i.campaign=$2 AND i.event_id=d.event_id)
		AND ($3::timestamptz IS NULL OR e.created_at>=$3) AND ($4::timestamptz IS NULL OR e.created_at<$4)
		AND d.delivery_id::text<>ALL($5::text[]) ORDER BY d.available_at,d.delivery_id LIMIT $6`,
		repo, req.Campaign, req.Since, req.Until, deliveryIDs, budget.limit())
	if err != nil {
		return out, err
	}
	if out.UnlinkedDispatchDeliveries, err = scanResourceDeliveries(urows, budget); err != nil {
		return out, err
	}
	for _, d := range out.UnlinkedDispatchDeliveries {
		deliveryIDs = append(deliveryIDs, d.DeliveryID)
	}
	if len(out.UnlinkedDispatchDeliveries) > 0 {
		gap("campaign_dispatch_events_not_linked_to_current_items")
	}
	if err := loadResourceAttempts(ctx, tx, repo, deliveryIDs, req.Until, &out, budget); err != nil {
		return out, err
	}
	// Reissues for the selected deliveries.
	rrows, err := tx.Query(ctx, `SELECT delivery_id::text,event_id::text,reissued_by,reissued_at FROM cairn.agent_event_reissue WHERE delivery_id::text=ANY($1::text[]) AND ($2::timestamptz IS NULL OR reissued_at<$2) ORDER BY reissued_at,delivery_id LIMIT $3`, deliveryIDs, req.Until, budget.limit())
	if err != nil {
		return out, err
	}
	for rrows.Next() {
		if err := budget.take(1); err != nil {
			rrows.Close()
			return out, err
		}
		var r ResourceReissue
		if err := rrows.Scan(&r.DeliveryID, &r.EventID, &r.Operator, &r.At); err != nil {
			rrows.Close()
			return out, err
		}
		out.Reissues = append(out.Reissues, r)
	}
	if err := rrows.Err(); err != nil {
		return out, err
	}
	rrows.Close()

	receiptSet := map[string]bool{}
	for _, id := range req.ReceiptIDs {
		receiptSet[id] = true
	}
	for _, at := range out.Attempts {
		if at.ReceiptID != "" {
			receiptSet[at.ReceiptID] = true
		}
	}
	receiptIDs := keysOf(receiptSet)
	if err := loadResourceRuns(ctx, tx, repo, receiptIDs, req.Until, &out, gap, budget); err != nil {
		return out, err
	}
	// Selector observations linked to exported runs or their linked retrievals,
	// plus those correlating to selected deliveries/attempts. Direct queries
	// keep zero-exposure and failed observations that latest-only joins drop.
	linkedReceipts := map[string]bool{}
	for _, id := range receiptIDs {
		linkedReceipts[id] = true
	}
	for _, rr := range out.RunRetrievals {
		linkedReceipts[rr.RetrievalReceiptID] = true
	}
	if err := loadResourceRecall(ctx, tx, repo, keysOf(linkedReceipts), deliveryIDs, req.Since, req.Until, &out, budget); err != nil {
		return out, err
	}
	if err := loadResourceCapture(ctx, tx, repo, deliveryIDs, req.Since, req.Until, &out, budget); err != nil {
		return out, err
	}
	var unlinked int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM cairn.recall_observation o WHERE o.repo=$1 AND ($2::timestamptz IS NULL OR o.observed_at>=$2) AND ($3::timestamptz IS NULL OR o.observed_at<$3) AND NOT EXISTS(SELECT 1 FROM cairn.recall_observation_receipt r WHERE r.observation_id=o.observation_id AND r.receipt_id::text=ANY($4::text[])) AND (o.delivery_id IS NULL OR o.delivery_id::text<>ALL($5::text[]))`, repo, req.Since, req.Until, keysOf(linkedReceipts), deliveryIDs).Scan(&unlinked); err != nil {
		return out, err
	}
	out.Counts.UnlinkedRecallInWindow = unlinked
	if unlinked > 0 {
		gap("recall_observations_in_window_not_linked_to_campaign")
	}
	assessed := map[string]bool{}
	for _, a := range out.Assessments {
		assessed[a.ReceiptID] = true
	}
	for _, r := range out.Runs {
		if !assessed[r.ReceiptID] {
			gap("run_without_assessment")
		}
	}
	if len(out.Runs) == 0 && len(out.Assignments) > 0 {
		gap("no_run_receipts_linked_to_assignments")
	}
	sort.Strings(out.Gaps)
	out.Counts.Assignments = len(out.Assignments)
	out.Counts.Deliveries = len(out.Deliveries)
	out.Counts.UnlinkedDispatchDeliveries = len(out.UnlinkedDispatchDeliveries)
	out.Counts.Attempts = len(out.Attempts)
	out.Counts.Reissues = len(out.Reissues)
	out.Counts.Runs = len(out.Runs)
	out.Counts.Assessments = len(out.Assessments)
	out.Counts.RecallObservations = len(out.RecallObservations)
	for _, o := range out.RecallObservations {
		out.Counts.SelectorCalls += len(o.SelectorCalls)
	}
	out.Counts.CaptureObservations = len(out.CaptureObservations)
	if err := tx.Commit(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		return out, err
	}
	return out, nil
}

func scanResourceDeliveries(rows pgx.Rows, budget *resourceRowBudget) ([]ResourceDelivery, error) {
	defer rows.Close()
	out := []ResourceDelivery{}
	for rows.Next() {
		if err := budget.take(1); err != nil {
			return out, err
		}
		var d ResourceDelivery
		var resID *string
		var resVer *int
		if err := rows.Scan(&d.DeliveryID, &d.EventID, &d.Consumer, &d.State, &d.Attempts, &resID, &resVer, &d.CreatedAt, &d.CompletedAt); err != nil {
			return out, err
		}
		if resID != nil && resVer != nil {
			d.Result = &RecordVersionRef{*resID, *resVer}
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func containsStr(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func loadResourceAttempts(ctx context.Context, tx pgx.Tx, repo string, deliveryIDs []string, until *time.Time, out *ResourceEvidence, budget *resourceRowBudget) error {
	wrows, err := tx.Query(ctx, `SELECT attempt_id::text,delivery_id::text,COALESCE(receipt_id::text,''),state,process_state,created_at,finished_at FROM cairn.agent_wake_attempt WHERE repo=$1 AND delivery_id::text=ANY($2::text[]) AND ($3::timestamptz IS NULL OR created_at<$3) ORDER BY created_at,attempt_id LIMIT $4`, repo, deliveryIDs, until, budget.limit())
	if err != nil {
		return err
	}
	for wrows.Next() {
		if err := budget.take(1); err != nil {
			wrows.Close()
			return err
		}
		var at ResourceAttempt
		at.Namespace = "wake"
		if err := wrows.Scan(&at.AttemptID, &at.DeliveryID, &at.ReceiptID, &at.State, &at.ProcessState, &at.CreatedAt, &at.FinishedAt); err != nil {
			wrows.Close()
			return err
		}
		at.DeliveryIDs = []string{at.DeliveryID}
		out.Attempts = append(out.Attempts, at)
	}
	if err := wrows.Err(); err != nil {
		return err
	}
	wrows.Close()
	nrows, err := tx.Query(ctx, `SELECT n.attempt_id::text,n.delivery_id::text,n.agent_id::text,n.execution_id::text,n.native_turn_id,n.created_at,n.finished_at,COALESCE((SELECT array_agg(di.delivery_id::text ORDER BY di.ordinal) FROM cairn.agent_session_digest_item di WHERE di.attempt_id=n.attempt_id),ARRAY[]::text[]) FROM cairn.agent_session_attempt n WHERE (n.delivery_id::text=ANY($1::text[]) OR EXISTS(SELECT 1 FROM cairn.agent_session_digest_item di WHERE di.attempt_id=n.attempt_id AND di.delivery_id::text=ANY($1::text[]))) AND ($2::timestamptz IS NULL OR n.created_at<$2) ORDER BY n.created_at,n.attempt_id LIMIT $3`, deliveryIDs, until, budget.limit())
	if err != nil {
		return err
	}
	for nrows.Next() {
		if err := budget.take(1); err != nil {
			nrows.Close()
			return err
		}
		var at ResourceAttempt
		at.Namespace = "native"
		var digest []string
		if err := nrows.Scan(&at.AttemptID, &at.DeliveryID, &at.AgentID, &at.ExecutionID, &at.NativeTurnID, &at.CreatedAt, &at.FinishedAt, &digest); err != nil {
			nrows.Close()
			return err
		}
		at.State = "running"
		if at.FinishedAt != nil {
			at.State = "finished"
		}
		at.DeliveryIDs = []string{at.DeliveryID}
		for _, d := range digest {
			if !containsStr(at.DeliveryIDs, d) {
				at.DeliveryIDs = append(at.DeliveryIDs, d)
			}
		}
		out.Attempts = append(out.Attempts, at)
	}
	if err := nrows.Err(); err != nil {
		return err
	}
	nrows.Close()
	sort.Slice(out.Attempts, func(i, j int) bool {
		if out.Attempts[i].CreatedAt.Equal(out.Attempts[j].CreatedAt) {
			return out.Attempts[i].Namespace+out.Attempts[i].AttemptID < out.Attempts[j].Namespace+out.Attempts[j].AttemptID
		}
		return out.Attempts[i].CreatedAt.Before(out.Attempts[j].CreatedAt)
	})
	return nil
}

func loadResourceRuns(ctx context.Context, tx pgx.Tx, repo string, receiptIDs []string, until *time.Time, out *ResourceEvidence, gap func(string), budget *resourceRowBudget) error {
	if len(receiptIDs) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT r.receipt_id::text,r.scope->>'task_id',r.scope->>'run_id',r.created_at,COALESCE(o.process_state,'unknown'),COALESCE(b.attempt_id::text,'') FROM cairn.retrieval_receipt r LEFT JOIN cairn.run_outcome o USING(receipt_id) LEFT JOIN cairn.run_binding b USING(receipt_id) WHERE r.scope->>'repo'=$1 AND r.receipt_id::text=ANY($2::text[]) ORDER BY r.created_at,r.receipt_id LIMIT $3`, repo, receiptIDs, budget.limit())
	if err != nil {
		return err
	}
	got := map[string]bool{}
	for rows.Next() {
		if err := budget.take(1); err != nil {
			rows.Close()
			return err
		}
		var r ResourceRun
		if err := rows.Scan(&r.ReceiptID, &r.TaskID, &r.RunID, &r.CompiledAt, &r.ProcessState, &r.DelegationAttemptID); err != nil {
			rows.Close()
			return err
		}
		out.Runs = append(out.Runs, r)
		got[r.ReceiptID] = true
		if r.DelegationAttemptID != "" {
			// The delegation attempt is an exported row of its own.
			if err := budget.take(1); err != nil {
				rows.Close()
				return err
			}
			out.Attempts = append(out.Attempts, ResourceAttempt{Namespace: "delegation", AttemptID: r.DelegationAttemptID, ReceiptID: r.ReceiptID, State: "bound", CreatedAt: r.CompiledAt})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, id := range receiptIDs {
		if !got[id] {
			gap("linked_receipt_not_in_repository")
		}
	}
	arows, err := tx.Query(ctx, `SELECT receipt_id::text,version,task_outcome,failure_domain,failure_kind,witness,COALESCE(detail->>'method',''),COALESCE(detail->>'error_signature_sha256',''),observed_at FROM cairn.run_assessment WHERE receipt_id::text=ANY($1::text[]) AND ($2::timestamptz IS NULL OR observed_at<$2) ORDER BY receipt_id,version LIMIT $3`, receiptIDs, until, budget.limit())
	if err != nil {
		return err
	}
	for arows.Next() {
		if err := budget.take(1); err != nil {
			arows.Close()
			return err
		}
		var a ResourceAssessment
		if err := arows.Scan(&a.ReceiptID, &a.Version, &a.TaskOutcome, &a.FailureDomain, &a.FailureKind, &a.Witness, &a.Method, &a.ErrorSignature, &a.ObservedAt); err != nil {
			arows.Close()
			return err
		}
		out.Assessments = append(out.Assessments, a)
	}
	if err := arows.Err(); err != nil {
		return err
	}
	arows.Close()
	trows, err := tx.Query(ctx, `SELECT run_receipt_id::text,retrieval_receipt_id::text,method,observer FROM cairn.run_retrieval WHERE run_receipt_id::text=ANY($1::text[]) ORDER BY run_receipt_id,retrieval_receipt_id LIMIT $2`, receiptIDs, budget.limit())
	if err != nil {
		return err
	}
	for trows.Next() {
		if err := budget.take(1); err != nil {
			trows.Close()
			return err
		}
		var rr ResourceRunRetrieval
		if err := trows.Scan(&rr.RunReceiptID, &rr.RetrievalReceiptID, &rr.Method, &rr.Observer); err != nil {
			trows.Close()
			return err
		}
		out.RunRetrievals = append(out.RunRetrievals, rr)
	}
	if err := trows.Err(); err != nil {
		return err
	}
	trows.Close()
	return nil
}

func loadResourceRecall(ctx context.Context, tx pgx.Tx, repo string, receiptIDs, deliveryIDs []string, since, until *time.Time, out *ResourceEvidence, budget *resourceRowBudget) error {
	rows, err := tx.Query(ctx, `SELECT o.observation_id::text,o.harness,o.status,o.method,o.caller,o.observed_at,COALESCE(o.attempt_id::text,''),COALESCE(o.delivery_id::text,''),COALESCE((SELECT array_agg(r.receipt_id::text ORDER BY r.receipt_id) FROM cairn.recall_observation_receipt r WHERE r.observation_id=o.observation_id),ARRAY[]::text[]) FROM cairn.recall_observation o WHERE o.repo=$1 AND ($2::timestamptz IS NULL OR o.observed_at>=$2) AND ($3::timestamptz IS NULL OR o.observed_at<$3) AND (EXISTS(SELECT 1 FROM cairn.recall_observation_receipt r WHERE r.observation_id=o.observation_id AND r.receipt_id::text=ANY($4::text[])) OR o.delivery_id::text=ANY($5::text[])) ORDER BY o.observed_at,o.observation_id LIMIT $6`, repo, since, until, receiptIDs, deliveryIDs, budget.limit())
	if err != nil {
		return err
	}
	idx := map[string]int{}
	for rows.Next() {
		if err := budget.take(1); err != nil {
			rows.Close()
			return err
		}
		var o ResourceRecallObservation
		o.SelectorCalls = []ResourceSelectorCall{}
		o.ReceiptIDs = []string{}
		if err := rows.Scan(&o.ObservationID, &o.Harness, &o.Status, &o.Method, &o.Caller, &o.ObservedAt, &o.AttemptID, &o.DeliveryID, &o.ReceiptIDs); err != nil {
			rows.Close()
			return err
		}
		if o.ReceiptIDs == nil {
			o.ReceiptIDs = []string{}
		}
		idx[o.ObservationID] = len(out.RecallObservations)
		out.RecallObservations = append(out.RecallObservations, o)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if len(out.RecallObservations) == 0 {
		return nil
	}
	ids := make([]string, 0, len(idx))
	for id := range idx {
		ids = append(ids, id)
	}
	// Selector calls are exported rows too and count against max_rows.
	crows, err := tx.Query(ctx, `SELECT observation_id::text,ordinal,stage,outcome,model,model_source,input_tokens,output_tokens,cache_creation_input_tokens,cache_read_input_tokens,reasoning_tokens,partial_usage,cost_usd::text FROM cairn.recall_selector_call WHERE observation_id::text=ANY($1::text[]) ORDER BY observation_id,ordinal LIMIT $2`, ids, budget.limit())
	if err != nil {
		return err
	}
	for crows.Next() {
		if err := budget.take(1); err != nil {
			crows.Close()
			return err
		}
		var oid string
		var c ResourceSelectorCall
		if err := crows.Scan(&oid, &c.Ordinal, &c.Stage, &c.Outcome, &c.Model, &c.ModelSource, &c.InputTokens, &c.OutputTokens, &c.CacheCreationInputTokens, &c.CacheReadInputTokens, &c.ReasoningTokens, &c.PartialUsage, &c.CostUSD); err != nil {
			crows.Close()
			return err
		}
		i := idx[oid]
		out.RecallObservations[i].SelectorCalls = append(out.RecallObservations[i].SelectorCalls, c)
	}
	if err := crows.Err(); err != nil {
		return err
	}
	crows.Close()
	return nil
}

func loadResourceCapture(ctx context.Context, tx pgx.Tx, repo string, deliveryIDs []string, since, until *time.Time, out *ResourceEvidence, budget *resourceRowBudget) error {
	// Capture observations have no campaign column; export only those explicitly
	// correlated to a selected delivery. Uncorrelated rows in the window are
	// left to manifest-declared session associations, never guessed here.
	rows, err := tx.Query(ctx, `SELECT observation_id::text,harness,method,caller,session_sha256,outcome,selector_outcome,requested_model,reported_model,input_tokens,output_tokens,cache_creation_input_tokens,cache_read_input_tokens,reasoning_tokens,partial_usage,cost_usd::text,COALESCE(attempt_id::text,''),COALESCE(delivery_id::text,''),observed_at FROM cairn.capture_observation WHERE repo=$1 AND delivery_id::text=ANY($2::text[]) AND ($3::timestamptz IS NULL OR observed_at>=$3) AND ($4::timestamptz IS NULL OR observed_at<$4) ORDER BY observed_at,observation_id LIMIT $5`, repo, deliveryIDs, since, until, budget.limit())
	if err != nil {
		return err
	}
	for rows.Next() {
		if err := budget.take(1); err != nil {
			rows.Close()
			return err
		}
		var o ResourceCaptureObservation
		if err := rows.Scan(&o.ObservationID, &o.Harness, &o.Method, &o.Caller, &o.SessionSHA256, &o.Outcome, &o.SelectorOutcome, &o.RequestedModel, &o.ReportedModel, &o.InputTokens, &o.OutputTokens, &o.CacheCreationInputTokens, &o.CacheReadInputTokens, &o.ReasoningTokens, &o.PartialUsage, &o.CostUSD, &o.AttemptID, &o.DeliveryID, &o.ObservedAt); err != nil {
			rows.Close()
			return err
		}
		out.CaptureObservations = append(out.CaptureObservations, o)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	return nil
}
