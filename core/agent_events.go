package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Agent events are operational observations, not qualified memory or authority.
type AgentEvent struct {
	Summary            string             `json:"summary,omitempty"`
	Action             string             `json:"action,omitempty"`
	Supersedes         string             `json:"supersedes,omitempty"`
	Blocker            bool               `json:"blocker,omitempty"`
	Routing            *EventRouting      `json:"routing,omitempty"`
	ExpectNextBy       *time.Time         `json:"expect_next_by,omitempty"`
	ExpectBy           *time.Time         `json:"expect_by,omitempty"`
	NoticePolicy       *NoticeWakePolicy  `json:"notice_policy,omitempty"`
	NoticeFlush        *NoticeFlushResult `json:"notice_flush,omitempty"`
	NoticeDelivery     string             `json:"notice_delivery,omitempty"`
	NoticeExpiresAt    *time.Time         `json:"notice_expires_at,omitempty"`
	ResponseGroup      *ResponseGroupSpec `json:"response_group,omitempty"`
	AdmissionExpiresAt *time.Time         `json:"admission_expires_at,omitempty"`
	TaskDeadline       *time.Time         `json:"task_deadline,omitempty"`
	EventID            string             `json:"event_id"`
	Position           int64              `json:"position"`
	Repo               string             `json:"repo"`
	// Campaign is the campaign identity bound at publish (CAIRN-1056);
	// empty for non-campaign events and unbound legacy events.
	Campaign      string            `json:"campaign,omitempty"`
	From          string            `json:"from"`
	CreatedAt     time.Time         `json:"created_at"`
	Kind          string            `json:"kind"`
	Ref           RecordVersionRef  `json:"ref"`
	Destination   EventDestination  `json:"destination"`
	CausationID   string            `json:"causation_id,omitempty"`
	CorrelationID string            `json:"correlation_id,omitempty"`
	Resolution    *AgentResolution  `json:"resolution,omitempty"`
	Pool          *PoolRequirements `json:"pool,omitempty"`
}
type EventDestination struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

// NoticeWakePolicy records the authenticated publisher's opt-in wake policy.
// It does not change claim, lease, or settlement authorization.
type NoticeWakePolicy struct {
	Version      int    `json:"version"`
	Urgency      string `json:"urgency"`
	DeferSeconds int    `json:"defer_seconds"`
	Owner        string `json:"owner"`
}
type NoticeWakePolicyRequest struct {
	Version      int    `json:"version"`
	Urgency      string `json:"urgency"`
	DeferSeconds int    `json:"defer_seconds"`
}
type PublishEventRequest struct {
	Summary            string                   `json:"summary,omitempty"`
	Action             string                   `json:"action,omitempty"`
	Supersedes         string                   `json:"supersedes,omitempty"`
	Blocker            bool                     `json:"blocker,omitempty"`
	ExpectNextBy       *time.Time               `json:"expect_next_by,omitempty"`
	ExpectBy           *time.Time               `json:"expect_by,omitempty"`
	NoticePolicy       *NoticeWakePolicyRequest `json:"notice_policy,omitempty"`
	NoticeDelivery     string                   `json:"notice_delivery,omitempty"`
	NoticeExpiresAt    *time.Time               `json:"notice_expires_at,omitempty"`
	ResponseGroup      *ResponseGroupSpec       `json:"response_group,omitempty"`
	AdmissionExpiresAt *time.Time               `json:"admission_expires_at,omitempty"`
	TaskDeadline       *time.Time               `json:"task_deadline,omitempty"`
	RequestID          string                   `json:"request_id"`
	Repo               string                   `json:"repo,omitempty"`
	// Campaign optionally binds the event to a campaign the authenticated
	// publisher belongs to; validated against store membership at publish.
	Campaign      string            `json:"campaign,omitempty"`
	Kind          string            `json:"kind"`
	Ref           RecordVersionRef  `json:"ref"`
	Destination   EventDestination  `json:"destination"`
	CausationID   string            `json:"causation_id,omitempty"`
	CorrelationID string            `json:"correlation_id,omitempty"`
	Resolution    *AgentResolution  `json:"resolution,omitempty"`
	Pool          *PoolRequirements `json:"pool,omitempty"`
}
type EventQuery struct {
	Repo  string `json:"repo,omitempty"`
	Agent string `json:"agent,omitempty"`
	Topic string `json:"topic,omitempty"`
	After int64  `json:"after,omitempty"`
	Limit int    `json:"limit,omitempty"`
}
type EventPage struct {
	Events    []AgentEvent `json:"events"`
	NextAfter int64        `json:"next_after"`
	More      bool         `json:"more"`
}
type SubscriptionRequest struct {
	RequestID string              `json:"request_id"`
	Repo      string              `json:"repo,omitempty"`
	Agent     string              `json:"agent,omitempty"`
	Topic     string              `json:"topic"`
	Active    bool                `json:"active"`
	Filter    *SubscriptionFilter `json:"filter,omitempty"`
}
type AgentSubscription struct {
	Consumer  string              `json:"consumer"`
	Topic     string              `json:"topic"`
	Active    bool                `json:"active"`
	Filter    *SubscriptionFilter `json:"filter,omitempty"`
	ChangedAt time.Time           `json:"changed_at"`
}
type NextEventRequest struct {
	Repo         string `json:"repo,omitempty"`
	Agent        string `json:"agent,omitempty"`
	LeaseSeconds int    `json:"lease_seconds,omitempty"`
}
type AgentDelivery struct {
	Control      *WorkControl      `json:"control,omitempty"`
	DeliveryID   string            `json:"delivery_id"`
	Consumer     string            `json:"consumer"`
	State        string            `json:"state"`
	AvailableAt  *time.Time        `json:"available_at,omitempty"`
	LeaseID      string            `json:"lease_id,omitempty"`
	LeaseUntil   *time.Time        `json:"lease_until,omitempty"`
	Attempts     int               `json:"attempts"`
	CompletedAt  *time.Time        `json:"completed_at,omitempty"`
	Code         string            `json:"code,omitempty"`
	SupersededBy string            `json:"superseded_by,omitempty"`
	Result       *RecordVersionRef `json:"result,omitempty"`
	// Late marks a native completion accepted after its lease lapsed, under
	// the same unreleased hold, execution and database generation.
	Late  bool       `json:"late,omitempty"`
	Event AgentEvent `json:"event"`
	// CampaignContext is the active constraint set of the event's bound
	// campaign, hydrated at delivery-output boundaries (CAIRN-1056).
	CampaignContext *CampaignConstraintContext `json:"campaign_context,omitempty"`
	// Diagnosis is added only by event-status for request events and by
	// operator review. Other delivery responses omit it.
	Diagnosis *DeliveryDiagnosis `json:"diagnosis,omitempty"`
}
type NextEventResult struct {
	Delivery *AgentDelivery `json:"delivery"`
}
type EventLeaseRequest struct {
	DeliveryID   string `json:"delivery_id"`
	LeaseID      string `json:"lease_id"`
	LeaseSeconds int    `json:"lease_seconds,omitempty"`
}
type CompleteEventRequest struct {
	RequestID          string `json:"request_id"`
	DeliveryID         string `json:"delivery_id"`
	LeaseID            string `json:"lease_id"`
	Disposition        string `json:"disposition"`
	Code               string `json:"code,omitempty"`
	Draft              *Draft `json:"draft,omitempty"`
	DefaultResultScope bool   `json:"default_result_scope,omitempty"`
}
type EventStatusRequest struct {
	EventID string `json:"event_id"`
	After   string `json:"after,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}
type EventStatus struct {
	Pool       *PoolRequestStatus `json:"pool,omitempty"`
	Event      AgentEvent         `json:"event"`
	Deliveries []AgentDelivery    `json:"deliveries"`
	NextAfter  string             `json:"next_after,omitempty"`
	More       bool               `json:"more"`
}
type EventStats struct {
	Published     int64   `json:"published"`
	Deliveries    int64   `json:"deliveries"`
	Pending       int64   `json:"pending"`
	Leased        int64   `json:"leased"`
	Expired       int64   `json:"expired_leases"`
	Handled       int64   `json:"handled"`
	Ignored       int64   `json:"ignored"`
	Superseded    int64   `json:"superseded"`
	Failed        int64   `json:"failed"`
	Redeliveries  int64   `json:"redeliveries"`
	OldestSeconds float64 `json:"oldest_outstanding_seconds"`
}

var (
	eventName           = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	noticeSupersedesKey = regexp.MustCompile(`^[A-Za-z0-9_.:/-]{1,128}$`)
)

func (s *Store) eventScope(repo, agent string) (string, error) {
	if repo == "" {
		repo = s.channel.Repo
	}
	if strings.TrimSpace(repo) == "" || repo == "*" || len(repo) > 256 {
		return "", failure("INVALID_REQUEST", "event collection repository required")
	}
	if err := s.checkRepo(repo); err != nil {
		return "", err
	}
	if agent != "" && agent != s.channel.Principal {
		return "", failure("AUTHORITY_DENIED", "agent must match the authenticated inbox owner")
	}
	return repo, nil
}
func validEventDestination(dest Destination) error {
	if (dest.Name != "local" && dest.Name != "hosted") || (dest.Name == "hosted" && dest.AllowLocal) {
		return failure("INVALID_REQUEST", "invalid event read destination")
	}
	return nil
}
func eventLimit(limit int) (int, error) {
	if limit < 0 || limit > 100 {
		return 0, failure("INVALID_REQUEST", "limit must be 1-100")
	}
	if limit == 0 {
		limit = 50
	}
	return limit, nil
}
func leaseSeconds(seconds int) (int, error) {
	if seconds == 0 {
		seconds = 300
	}
	if seconds < 1 || seconds > 3600 {
		return 0, failure("INVALID_REQUEST", "lease_seconds must be 1-3600")
	}
	return seconds, nil
}

const eventColumns = `e.event_id::text,e.position,e.repo,e.publisher,e.created_at,e.kind,e.record_id::text,e.version,e.destination_type,e.destination_name,COALESCE(e.causation_id::text,''),COALESCE(e.correlation_id::text,''),e.resolved_session,e.pool_requirements,e.admission_expires_at,e.task_deadline,(SELECT jsonb_build_object('deadline',g.deadline,'partial_policy',g.partial_policy) FROM cairn.agent_response_group g WHERE g.event_id=e.event_id),e.notice_policy,(SELECT jsonb_build_object('event_id',f.event_id,'request_id',f.request_id,'flushed_at',f.flushed_at,'flushed_by',f.flushed_by,'released',f.released,'already_ready',f.already_ready,'leased',f.leased,'terminal',f.terminal) FROM cairn.agent_notice_flush f WHERE f.event_id=e.event_id),COALESCE(e.notice_delivery,''),e.notice_expires_at,COALESCE(e.notice_action,''),COALESCE(e.notice_supersedes,''),e.notice_expect_next_by,e.request_expect_by,COALESCE(e.summary,''),e.blocker,e.routing_info,COALESCE(e.campaign,'')`
const eventVisible = `(e.sensitivity='shareable' OR $3) AND (e.publisher=$2 OR EXISTS(SELECT 1 FROM cairn.agent_delivery v WHERE v.event_id=e.event_id AND v.consumer=$2) OR EXISTS(SELECT 1 FROM cairn.agent_organic_notice q WHERE q.event_id=e.event_id AND q.recipient_inbox=$2))`

func redactEventRouting(e *AgentEvent, allowLocal bool) {
	if e.Routing == nil {
		return
	}
	if e.Routing.LocalOnly && !allowLocal {
		e.Routing = nil
		return
	}
	e.Routing.LocalOnly = false
}

func scanEvent(row pgx.Row) (AgentEvent, error) {
	var e AgentEvent
	err := row.Scan(eventScanFields(&e)...)
	return e, err
}
func eventScanFields(e *AgentEvent) []any {
	return []any{&e.EventID, &e.Position, &e.Repo, &e.From, &e.CreatedAt, &e.Kind, &e.Ref.RecordID, &e.Ref.Version, &e.Destination.Type, &e.Destination.Name, &e.CausationID, &e.CorrelationID, &e.Resolution, &e.Pool, &e.AdmissionExpiresAt, &e.TaskDeadline, &e.ResponseGroup, &e.NoticePolicy, &e.NoticeFlush, &e.NoticeDelivery, &e.NoticeExpiresAt, &e.Action, &e.Supersedes, &e.ExpectNextBy, &e.ExpectBy, &e.Summary, &e.Blocker, &e.Routing, &e.Campaign}
}
func (s *Store) readEventRaw(ctx context.Context, tx pgx.Tx, id string, dest Destination) (AgentEvent, error) {
	e, err := scanEvent(tx.QueryRow(ctx, `SELECT `+eventColumns+` FROM cairn.agent_event e WHERE e.event_id=$1 AND `+eventVisible, id, s.channel.Principal, dest.AllowLocal))
	if errors.Is(err, pgx.ErrNoRows) && s.session != nil {
		preds, grantErr := s.successorAuthorizedPredecessorsTx(ctx, tx, id, dest.AllowLocal)
		if grantErr != nil {
			return e, grantErr
		}
		if len(preds) > 0 {
			e, err = scanEvent(tx.QueryRow(ctx, `SELECT `+eventColumns+` FROM cairn.agent_event e WHERE e.event_id=$1 AND (e.sensitivity='shareable' OR $3) AND (e.publisher=ANY($2) OR EXISTS(SELECT 1 FROM cairn.agent_delivery v WHERE v.event_id=e.event_id AND v.consumer=ANY($2)))`, id, preds, dest.AllowLocal))
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return e, failure("NOT_FOUND", "event not found")
	}
	if err == nil {
		err = s.checkRepo(e.Repo)
	}
	return e, err
}

func (s *Store) readEvent(ctx context.Context, tx pgx.Tx, id string, dest Destination) (AgentEvent, error) {
	e, err := s.readEventRaw(ctx, tx, id, dest)
	if err == nil {
		redactEventRouting(&e, dest.AllowLocal)
		err = s.redactEventCampaignTx(ctx, tx, &e, dest)
	}
	return e, err
}

// redactEventCampaignTx hides a local campaign's identity from destinations
// that cannot see local data. Hydration keys off the same field, and for
// such destinations the constraint context is withheld anyway.
func (s *Store) redactEventCampaignTx(ctx context.Context, tx pgx.Tx, e *AgentEvent, dest Destination) error {
	if e.Campaign == "" || dest.AllowLocal {
		return nil
	}
	var sens string
	err := tx.QueryRow(ctx, `SELECT sensitivity FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2`, e.Repo, e.Campaign).Scan(&sens)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && sens == "local") {
		e.Campaign = ""
		return nil
	}
	return err
}

func allowOptionalNoticeAction() bool {
	return os.Getenv("CAIRN_ALLOW_OPTIONAL_NOTICE_ACTION") == "1"
}

func (s *Store) normalizePublication(req PublishEventRequest, dest Destination) (PublishEventRequest, error) {
	if err := ValidateEventSummary(req.Summary); err != nil {
		return req, err
	}
	if req.Blocker && req.Action == "none" {
		return req, failure("INVALID_REQUEST", "blocker events cannot combine with notice action none")
	}
	if req.Kind == "notice" && req.Action == "" && !allowOptionalNoticeAction() {
		return req, failure("INVALID_REQUEST", "notice events require explicit action: none, review, or decide")
	}
	if req.Action != "" || req.Supersedes != "" || req.ExpectNextBy != nil {
		if req.Kind != "notice" {
			return req, failure("INVALID_REQUEST", "notice intent fields require notice kind")
		}
		if req.Action != "" && req.Action != "none" && req.Action != "review" && req.Action != "decide" {
			return req, failure("INVALID_REQUEST", "notice action must be none, review or decide")
		}
		if req.Action == "none" && req.NoticePolicy != nil && req.NoticePolicy.Urgency == "urgent" {
			return req, failure("INVALID_REQUEST", "notice action none cannot combine with urgent notice policy")
		}
		if req.Supersedes != "" && !noticeSupersedesKey.MatchString(req.Supersedes) {
			return req, failure("INVALID_REQUEST", "notice supersedes must be a 1-128 byte topic key")
		}
		if req.ExpectNextBy != nil && (req.ExpectNextBy.IsZero() || req.ExpectNextBy.Year() < 1 || req.ExpectNextBy.Year() > 9999) {
			return req, failure("INVALID_REQUEST", "notice expect_next_by requires a valid absolute timestamp")
		}
	}
	if policy := req.NoticePolicy; policy != nil {
		if req.Kind != "notice" || policy.Version != 1 ||
			(policy.Urgency != "routine" && policy.Urgency != "urgent") ||
			policy.DeferSeconds < 0 || policy.DeferSeconds > 60 ||
			(policy.Urgency == "urgent" && policy.DeferSeconds != 0) {
			return req, failure("INVALID_REQUEST", "notice policy requires notice kind, version 1, routine or urgent urgency, and at most 60 seconds routine deferral")
		}
	}
	if req.NoticeDelivery != "" {
		if req.NoticeDelivery != "next_organic_turn" {
			return req, failure("INVALID_REQUEST", "unsupported notice delivery policy; supported: next_organic_turn")
		}
		if req.Kind != "notice" {
			return req, failure("INVALID_REQUEST", "next-organic-turn notice delivery is only valid for notice events")
		}
		if req.Destination.Type != "agent" {
			return req, failure("INVALID_REQUEST", "next-organic-turn notice delivery requires direct agent destination")
		}
		if req.NoticePolicy != nil {
			return req, failure("INVALID_REQUEST", "cannot combine notice_policy and notice_delivery next_organic_turn")
		}
		if req.NoticeExpiresAt == nil || req.NoticeExpiresAt.IsZero() {
			return req, failure("INVALID_REQUEST", "next-organic-turn notice delivery requires notice_expires_at")
		}
	} else if req.NoticeExpiresAt != nil {
		return req, failure("INVALID_REQUEST", "notice_expires_at requires notice_delivery next_organic_turn")
	}
	if req.ResponseGroup != nil {
		if err := req.ResponseGroup.validate(req); err != nil {
			return req, err
		}
	}
	var err error
	for _, stamp := range []*time.Time{req.AdmissionExpiresAt, req.TaskDeadline, req.ExpectBy} {
		if stamp != nil && (req.Kind != "request" || stamp.IsZero() || stamp.Year() < 1 || stamp.Year() > 9999) {
			return req, failure("INVALID_REQUEST", "request timing requires request kind and valid absolute timestamps")
		}
	}
	if err = validEventDestination(dest); err != nil {
		return req, err
	}
	if req.Repo, err = s.eventScope(req.Repo, ""); err != nil {
		return req, err
	}
	if !eventName.MatchString(req.Kind) || validID(req.Ref.RecordID) != nil || req.Ref.Version < 1 || req.Ref.Version > 2147483647 {
		return req, failure("INVALID_REQUEST", "valid kind and exact record version required")
	}
	if req.Destination.Type != "agent" && req.Destination.Type != "topic" && req.Destination.Type != "pool" {
		return req, failure("INVALID_REQUEST", "destination must be agent, topic or pool")
	}
	if strings.TrimSpace(req.Destination.Name) == "" || len(req.Destination.Name) > 256 || (req.Destination.Type == "topic" && !eventName.MatchString(req.Destination.Name)) {
		return req, failure("INVALID_REQUEST", "invalid destination name")
	}
	if req.Destination.Type == "pool" {
		if req.Kind != "request" || req.Pool == nil || !eventName.MatchString(req.Destination.Name) {
			return req, failure("INVALID_REQUEST", "pool destinations require request kind and selectors")
		}
		if err := req.Pool.validate(); err != nil {
			return req, err
		}
	} else if req.Pool != nil {
		return req, failure("INVALID_REQUEST", "pool selectors require a pool destination")
	}
	for _, id := range []string{req.CausationID, req.CorrelationID} {
		if id != "" && validID(id) != nil {
			return req, failure("INVALID_REQUEST", "causation and correlation must be UUIDs")
		}
	}
	if req.Resolution != nil {
		if err := req.Resolution.validate(); err != nil {
			return req, err
		}
		if req.Resolution.Repo != req.Repo || req.Destination.Type != "agent" || req.Destination.Name != "agent/"+req.Resolution.AgentID {
			return req, failure("INVALID_REQUEST", "resolution must match the publication collection and recipient")
		}
	}
	if req.Campaign != "" && !workstreamNamePattern.MatchString(req.Campaign) {
		return req, failure("INVALID_REQUEST", "campaign must be 1..64 ASCII letters, digits or _.-")
	}
	return req, nil
}

func (s *Store) eventSource(ctx context.Context, tx pgx.Tx, req PublishEventRequest, dest Destination) (string, error) {
	if req.TaskDeadline != nil && req.Destination.Type != "pool" {
		var managed bool
		if err := tx.QueryRow(ctx, `SELECT $3='agent' AND EXISTS(SELECT 1 FROM cairn.agent_worker_slot WHERE repo=$1 AND consumer=$2)`, req.Repo, req.Destination.Name, req.Destination.Type).Scan(&managed); err != nil {
			return "", err
		}
		if !managed {
			return "", failure("UNSUPPORTED_CONTROL", "task deadlines require a configured fresh-worker slot or pool")
		}
	}
	var sensitivity string
	var body string
	err := tx.QueryRow(ctx, `SELECT m.sensitivity, v.body FROM cairn.memory_record m JOIN cairn.record_version v ON v.record_id=m.record_id WHERE m.record_id=$1 AND v.version=$2 AND v.repo=$3 AND m.lifecycle='active' AND v.payload_deleted_by IS NULL AND (m.sensitivity='shareable' OR $4) FOR SHARE OF m`, req.Ref.RecordID, req.Ref.Version, req.Repo, dest.AllowLocal).Scan(&sensitivity, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", failure("NOT_FOUND", "source version unavailable")
	}
	if err != nil {
		return "", err
	}
	if len(body) > MaxEventSummaryBytes && req.Summary == "" {
		return "", failure("INVALID_REQUEST", fmt.Sprintf("summary (1-%d single-line UTF-8 bytes) is required when referenced record body exceeds %d bytes; state what changed in summary and keep uncompressed details in body", MaxEventSummaryBytes, MaxEventSummaryBytes))
	}
	if _, isCompact := DetectCompactProtocol(body); isCompact && os.Getenv("CAIRN_ALLOW_UNVALIDATED_CD1") != "1" {
		opts := CD1ValidateOptions{
			EnvelopeKind:   req.Kind,
			EnvelopeAction: req.Action,
		}
		if req.CausationID != "" || req.CorrelationID != "" {
			parentCtx, pErr := s.loadCD1ParentContextTx(ctx, tx, req, dest)
			if pErr != nil {
				return "", pErr
			}
			opts.ParentContext = parentCtx
			if parentCtx != nil {
				opts.ThreadID = parentCtx.ThreadID
			}
		}
		if res := ValidateCD1Message(body, opts); !res.Valid {
			return "", failure("INVALID_REQUEST", "invalid cd1 body: "+strings.Join(res.Errors, "; "))
		}
	}
	if req.Resolution != nil {
		metadataDest := dest
		// A shareable event must not retain a local-only presence reference.
		if sensitivity == "shareable" {
			metadataDest = Destination{Name: "hosted"}
		}
		if err := revalidateAgentResolution(ctx, tx, *req.Resolution, metadataDest); err != nil {
			return "", err
		}
	}
	if req.CausationID != "" {
		parent, err := s.readEvent(ctx, tx, req.CausationID, dest)
		if err != nil {
			return "", err
		}
		if parent.Repo != req.Repo {
			return "", failure("INVALID_REQUEST", "causal parent must be in the same collection")
		}
		var parentSensitivity string
		if err = tx.QueryRow(ctx, `SELECT sensitivity FROM cairn.agent_event WHERE event_id=$1`, parent.EventID).Scan(&parentSensitivity); err != nil {
			return "", err
		}
		if sensitivity == "shareable" && parentSensitivity == "local" {
			return "", failure("DESTINATION_PROHIBITED", "a shareable event cannot disclose a local causal parent")
		}
	}
	return sensitivity, nil
}

func (s *Store) loadCD1ParentContextTx(ctx context.Context, tx pgx.Tx, req PublishEventRequest, dest Destination) (*CD1ParentContext, error) {
	threadID := req.CorrelationID
	if threadID == "" {
		threadID = req.CausationID
	}
	if threadID == "" {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `WITH RECURSIVE causal(event_id, causation_id, depth) AS (
			SELECT e.event_id, e.causation_id, 0
			FROM cairn.agent_event e
			WHERE e.repo = $1 AND NULLIF($3, '') IS NOT NULL AND e.event_id = NULLIF($3, '')::uuid
			UNION ALL
			SELECT p.event_id, p.causation_id, c.depth + 1
			FROM causal c
			JOIN cairn.agent_event p ON p.event_id = c.causation_id
			WHERE p.repo = $1 AND c.depth < 31
		)
		SELECT DISTINCT ON (e.position) e.kind, COALESCE(e.notice_action, ''), v.body
		FROM cairn.agent_event e
		JOIN cairn.memory_record m ON m.record_id = e.record_id
		JOIN cairn.record_version v ON v.record_id = e.record_id AND v.version = e.version
		WHERE e.repo = $1
		  AND m.lifecycle = 'active' AND v.payload_deleted_by IS NULL
		  AND (e.sensitivity = 'shareable' OR $4) AND (m.sensitivity = 'shareable' OR $4)
		  AND ((NULLIF($2, '') IS NOT NULL AND (e.correlation_id = NULLIF($2, '')::uuid OR e.event_id = NULLIF($2, '')::uuid))
		       OR e.event_id IN (SELECT event_id FROM causal))
		ORDER BY e.position ASC LIMIT 32`, req.Repo, req.CorrelationID, req.CausationID, dest.AllowLocal)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type parentMessage struct {
		kind   string
		action string
		body   string
	}
	var messages []parentMessage
	for rows.Next() {
		var pm parentMessage
		if scanErr := rows.Scan(&pm.kind, &pm.action, &pm.body); scanErr != nil {
			return nil, scanErr
		}
		if proto, ok := DetectCompactProtocol(pm.body); ok && (proto == CD1Proto || proto == CairnC1Proto) {
			messages = append(messages, pm)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	parentCtx := &CD1ParentContext{
		ThreadID:      threadID,
		Refs:          map[string]string{},
		SourceVersion: max(1, len(messages)),
	}
	for _, pm := range messages {
		res := ValidateCD1Message(pm.body, CD1ValidateOptions{
			ParentContext:  parentCtx,
			ThreadID:       threadID,
			EnvelopeKind:   pm.kind,
			EnvelopeAction: pm.action,
		})
		if !res.Valid || res.Parsed == nil {
			continue
		}
		for h, target := range res.Parsed.Refs {
			if prev, exists := parentCtx.Refs[h]; exists && prev != target {
				return nil, failure("INVALID_REQUEST", fmt.Sprintf("CONFLICTING_PARENT_CONTEXT: handle %q conflicts across thread %s", h, threadID))
			}
			parentCtx.Refs[h] = target
		}
	}
	return parentCtx, nil
}

func (s *Store) recipientSupportsNextOrganicTurnTx(ctx context.Context, tx pgx.Tx, repo, inbox string) (bool, error) {
	if err := s.checkFeatureEnabledTx(ctx, tx, "next-turn-notices/1"); err != nil {
		return false, nil
	}
	agentID := strings.TrimPrefix(inbox, "agent/")
	if validID(agentID) != nil {
		return false, nil
	}
	var metaRaw []byte
	var stopped bool
	var executionID string
	var dbGen int64
	err := tx.QueryRow(ctx, `SELECT execution_id::text, database_generation, metadata, stopped FROM cairn.agent_session WHERE repo=$1 AND agent_id=$2`, repo, agentID).Scan(&executionID, &dbGen, &metaRaw, &stopped)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var meta AgentMetadata
	if err = json.Unmarshal(metaRaw, &meta); err != nil {
		return false, err
	}
	if stopped || meta.DeliveryMode != "existing-session" || meta.Harness != "codex" {
		return false, nil
	}
	var activeBindingExists bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM cairn.agent_native_owner_session_binding b
		JOIN cairn.agent_native_owner_launch l ON l.launch_id = b.launch_id
		WHERE b.repo = $1 AND b.agent_id = $2 AND b.execution_id = $3 AND b.restore_generation = $4
		  AND b.state = 'active' AND l.status = 'active'
	)`, repo, agentID, executionID, dbGen).Scan(&activeBindingExists)
	return activeBindingExists, err
}

type eventPublicationChecks struct {
	target     func(EventDestination, *EventRouting) error
	superseded func([]string) error
	localOnly  bool
}

// publishEventTx keeps source checks, pool admission, publication and fanout in the caller transaction.
func (s *Store) publishEventTx(ctx context.Context, tx pgx.Tx, req PublishEventRequest, dest Destination, id string) (AgentEvent, error) {
	return s.publishEventInternalTx(ctx, tx, req, dest, id, false, eventPublicationChecks{})
}

func (s *Store) publishDaemonEventTx(ctx context.Context, tx pgx.Tx, req PublishEventRequest, dest Destination, id string) (AgentEvent, error) {
	return s.publishEventInternalTx(ctx, tx, req, dest, id, true, eventPublicationChecks{})
}

func (s *Store) publishEventInternalTx(ctx context.Context, tx pgx.Tx, req PublishEventRequest, dest Destination, id string, bypassHierarchy bool, checks eventPublicationChecks) (AgentEvent, error) {
	if _, err := retrievalGeneration(ctx, tx); err != nil {
		return AgentEvent{}, err
	}
	if err := lock(ctx, tx, "agent-events:"+req.Repo); err != nil {
		return AgentEvent{}, err
	}
	sensitivity, err := s.eventSource(ctx, tx, req, dest)
	if err != nil {
		return AgentEvent{}, err
	}
	// Fixed internal publications can include local operational facts even
	// when their source record is shareable. Never widen source visibility.
	if checks.localOnly {
		if !dest.AllowLocal {
			return AgentEvent{}, failure("DESTINATION_PROHIBITED", "local event publication requires local access")
		}
		sensitivity = "local"
	}
	if req.Campaign != "" {
		// The binding comes from authenticated store membership, never
		// from message prose or recipient identity. A shareable event
		// cannot bind a local campaign.
		var campActive, member bool
		err := tx.QueryRow(ctx, `SELECT c.active, ($3 OR c.root_agent=$4 OR EXISTS(SELECT 1 FROM cairn.agent_team_member m WHERE m.repo=c.repo AND m.campaign=c.campaign AND m.member=$4 AND m.active)) FROM cairn.agent_team_campaign c WHERE c.repo=$1 AND c.campaign=$2 AND (c.sensitivity='shareable' OR $5)`,
			req.Repo, req.Campaign, s.channel.Operator, s.channel.Principal, dest.AllowLocal).Scan(&campActive, &member)
		if errors.Is(err, pgx.ErrNoRows) {
			return AgentEvent{}, failure("NOT_FOUND", "team campaign not found")
		}
		if err != nil {
			return AgentEvent{}, err
		}
		if !member {
			return AgentEvent{}, failure("AUTHORITY_DENIED", "publisher is not an active member of the named campaign")
		}
		if !campActive {
			return AgentEvent{}, failure("INVALID_REQUEST", "cannot bind an event to an inactive campaign")
		}
		// A shareable event may bind a local campaign (existing campaign
		// sends do), but the binding is redacted on reads whose
		// destination cannot see local data, and local constraints are
		// never attached to it (see campaignConstraintContextTx).
	}
	if req.Destination.Type == "pool" {
		if err := s.admitPool(ctx, tx, req, sensitivity); err != nil {
			return AgentEvent{}, err
		}
	}
	var routing *EventRouting
	if req.Destination.Type == "agent" {
		resolvedDest, roleRouting, rErr := resolveCampaignRoleDestinationTx(ctx, tx, req.Repo, sensitivity, dest.AllowLocal, req.Destination)
		if rErr != nil {
			return AgentEvent{}, rErr
		}
		if roleRouting != nil {
			req.Destination = resolvedDest
			req.Resolution = nil
			routing = roleRouting
		}
	}
	if routing != nil && routing.RoleAddress != "" {
		if req.Campaign != "" && req.Campaign != routing.Campaign {
			return AgentEvent{}, failure("INVALID_REQUEST", "event campaign disagrees with its role destination")
		}
		req.Campaign = routing.Campaign
	}
	if req.Campaign == "" && req.Kind == "request" && req.Destination.Type == "agent" && !bypassHierarchy {
		// A direct request between active members has a unique campaign.
		// Leave personal requests and raw topic/pool requests unbound.
		err = tx.QueryRow(ctx, `SELECT c.campaign FROM cairn.agent_team_campaign c
		    JOIN cairn.agent_team_member a USING(repo,campaign)
		    JOIN cairn.agent_team_member b USING(repo,campaign)
		    WHERE c.repo=$1 AND c.active AND (c.sensitivity='shareable' OR $4)
		      AND a.member=$2 AND a.active AND b.member=$3 AND b.active`,
			req.Repo, s.channel.Principal, req.Destination.Name, dest.AllowLocal).Scan(&req.Campaign)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return AgentEvent{}, err
		}
	}
	// Resolve the exact reply closure after role/handoff destination resolution so
	// admission exempts that reply and consumeReplyClosureTx matches the bound recipient.
	closure, err := matchReplyClosureTx(ctx, tx, req, s.channel.Principal, dest.AllowLocal)
	if err != nil {
		return AgentEvent{}, err
	}
	if closure != nil && closure.Campaign != "" {
		if req.Campaign != "" && req.Campaign != closure.Campaign {
			return AgentEvent{}, failure("INVALID_REQUEST", "event campaign disagrees with its causal request")
		}
		req.Campaign = closure.Campaign
	}
	if closure != nil && closure.Recipient != req.Destination.Name {
		req.Destination.Name = closure.Recipient
		req.Resolution = nil
		if routing != nil {
			routing.EffectiveDestination = req.Destination
		}
	}
	if !bypassHierarchy && s.session != nil {
		if err := authorizeDocumentarianPublicationTx(ctx, tx, req.Repo, s.channel.Principal, s.session.Ref.ExecutionID, closure); err != nil {
			return AgentEvent{}, err
		}
	}
	if !bypassHierarchy {
		if err := s.authorizeDispatchExecutionTx(ctx, tx, req.Repo); err != nil {
			return AgentEvent{}, err
		}
	}
	if !bypassHierarchy && !s.channel.Operator && closure == nil && req.Destination.Type == "agent" {
		hierRouting, hErr := evaluateHierarchyRoutingTx(ctx, tx, req.Repo, s.channel.Principal, req.Kind, sensitivity, req.Destination)
		if hErr != nil {
			return AgentEvent{}, hErr
		}
		if hierRouting != nil {
			if routing != nil {
				hierRouting.OriginalDestination = routing.OriginalDestination
				hierRouting.RoleAddress = routing.RoleAddress
				hierRouting.LocalOnly = hierRouting.LocalOnly || routing.LocalOnly
			}
			routing = hierRouting
			if routing.Rerouted {
				req.Destination = routing.EffectiveDestination
				req.Resolution = nil
			}
		}
	}
	if checks.target != nil {
		if err := checks.target(req.Destination, routing); err != nil {
			return AgentEvent{}, err
		}
	}
	// Refuse a retired delivery request before hierarchy routing can
	// convert an unsupported recipient into a wakeable routine notice.
	if req.NoticeDelivery == "next_organic_turn" {
		if err := s.checkWorkWriterSupport("next-turn-notices/1"); err != nil {
			return AgentEvent{}, err
		}
	}
	if routing != nil && req.NoticeDelivery == "next_organic_turn" {
		supported, supErr := s.recipientSupportsNextOrganicTurnTx(ctx, tx, req.Repo, req.Destination.Name)
		if supErr != nil {
			return AgentEvent{}, supErr
		}
		if !supported {
			req.NoticeDelivery = ""
			req.NoticeExpiresAt = nil
			if req.NoticePolicy == nil {
				req.NoticePolicy = &NoticeWakePolicyRequest{Version: 1, Urgency: "routine", DeferSeconds: 60}
			}
		}
	}
	admission, err := s.prepareEventAdmissionTx(ctx, tx, req, closure)
	if err != nil {
		return AgentEvent{}, err
	}
	if id == "" {
		id = uuid.NewString()
	}
	if req.ResponseGroup != nil && req.CorrelationID == "" {
		req.CorrelationID = id
	}
	var policy *NoticeWakePolicy
	urgencyStr := ""
	delay := 0
	if req.NoticePolicy != nil {
		policy = &NoticeWakePolicy{Version: req.NoticePolicy.Version, Urgency: req.NoticePolicy.Urgency,
			DeferSeconds: req.NoticePolicy.DeferSeconds, Owner: s.channel.Principal}
		urgencyStr = policy.Urgency
		if policy.Urgency == "routine" {
			delay = policy.DeferSeconds
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO cairn.agent_event(event_id,repo,kind,record_id,version,sensitivity,destination_type,destination_name,causation_id,correlation_id,resolved_session,pool_requirements,admission_expires_at,task_deadline,notice_policy,notice_delivery,notice_expires_at,notice_action,notice_supersedes,notice_expect_next_by,request_expect_by,summary,blocker,routing_info,campaign,created_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9,'')::uuid,NULLIF($10,'')::uuid,$11,$12,$13,$14,$15,NULLIF($16,''),$17,NULLIF($18,''),NULLIF($19,''),$20,$21,NULLIF($22,''),$23,$24,NULLIF($25,''),clock_timestamp())`, id, req.Repo, req.Kind, req.Ref.RecordID, req.Ref.Version, sensitivity, req.Destination.Type, req.Destination.Name, req.CausationID, req.CorrelationID, req.Resolution, req.Pool, req.AdmissionExpiresAt, req.TaskDeadline, policy, req.NoticeDelivery, req.NoticeExpiresAt, req.Action, req.Supersedes, req.ExpectNextBy, req.ExpectBy, req.Summary, req.Blocker, routing, req.Campaign)
	if err != nil {
		return AgentEvent{}, err
	}
	if req.NoticeDelivery == "next_organic_turn" {
		if err = s.checkFeatureEnabledTx(ctx, tx, "next-turn-notices/1"); err != nil {
			return AgentEvent{}, err
		}
		agentID := strings.TrimPrefix(req.Destination.Name, "agent/")
		if validID(agentID) != nil {
			return AgentEvent{}, failure("INVALID_REQUEST", "recipient must be a valid agent session UUID")
		}
		var metaRaw []byte
		var stopped bool
		var executionID string
		var dbGen int64
		err = tx.QueryRow(ctx, `SELECT execution_id::text, database_generation, metadata, stopped FROM cairn.agent_session WHERE repo=$1 AND agent_id=$2`, req.Repo, agentID).Scan(&executionID, &dbGen, &metaRaw, &stopped)
		if errors.Is(err, pgx.ErrNoRows) {
			return AgentEvent{}, failure("NOT_FOUND", "recipient agent session not found")
		}
		if err != nil {
			return AgentEvent{}, err
		}
		var meta AgentMetadata
		if err = json.Unmarshal(metaRaw, &meta); err != nil {
			return AgentEvent{}, err
		}
		if stopped || meta.DeliveryMode != "existing-session" || meta.Harness != "codex" {
			return AgentEvent{}, failure("UNSUPPORTED_DELIVERY", "recipient does not support next-organic-turn notice delivery")
		}
		var activeBindingExists bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(
			SELECT 1 FROM cairn.agent_native_owner_session_binding b
			JOIN cairn.agent_native_owner_launch l ON l.launch_id = b.launch_id
			WHERE b.repo = $1 AND b.agent_id = $2 AND b.execution_id = $3 AND b.restore_generation = $4
			  AND b.state = 'active' AND l.status = 'active'
		)`, req.Repo, agentID, executionID, dbGen).Scan(&activeBindingExists)
		if err != nil {
			return AgentEvent{}, err
		}
		if !activeBindingExists {
			return AgentEvent{}, failure("UNSUPPORTED_DELIVERY", "recipient does not support next-organic-turn notice delivery")
		}
		var now time.Time
		if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return AgentEvent{}, err
		}
		if req.NoticeExpiresAt.Before(now.Add(1*time.Minute)) || req.NoticeExpiresAt.After(now.Add(7*24*time.Hour)) {
			return AgentEvent{}, failure("INVALID_REQUEST", "notice expiry must be between 1 minute and 7 days from now")
		}
		if req.Kind == "notice" && req.Supersedes != "" {
			err = applyNoticeSupersession(ctx, tx, checks.superseded, `UPDATE cairn.agent_organic_notice q SET state='unavailable',unavailable_reason='superseded' FROM cairn.agent_event e WHERE q.event_id=e.event_id AND q.repo=$2 AND q.publisher_principal=$3 AND q.recipient_inbox=$5 AND e.kind='notice' AND e.notice_supersedes=$4 AND ($6='shareable' OR e.sensitivity='local') AND q.event_id<>$1 AND q.state='queued'`, id, req.Repo, s.channel.Principal, req.Supersedes, req.Destination.Name, sensitivity)
			if err == nil {
				err = applyNoticeSupersession(ctx, tx, checks.superseded, `UPDATE cairn.agent_delivery d SET state='ignored',completed_at=clock_timestamp(),code='superseded',superseded_by=$1 FROM cairn.agent_event e WHERE d.event_id=e.event_id AND e.repo=$2 AND e.publisher=$3 AND e.kind='notice' AND e.notice_supersedes=$4 AND ($6='shareable' OR e.sensitivity='local') AND e.event_id<>$1 AND d.state='pending' AND d.consumer=$5 AND `+wakeHold+` AND `+sessionInboxHold, id, req.Repo, s.channel.Principal, req.Supersedes, req.Destination.Name, sensitivity)
			}
			if err != nil {
				return AgentEvent{}, err
			}
		}
		var recipientCount, repoCount int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM cairn.agent_organic_notice WHERE repo=$1 AND recipient_agent_id=$2 AND state='queued'`, req.Repo, agentID).Scan(&recipientCount); err != nil {
			return AgentEvent{}, err
		}
		if recipientCount >= 100 {
			return AgentEvent{}, failure("QUEUE_OVERFLOW", "recipient organic notice queue limit (100) exceeded")
		}
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM cairn.agent_organic_notice WHERE repo=$1 AND state='queued'`, req.Repo).Scan(&repoCount); err != nil {
			return AgentEvent{}, err
		}
		if repoCount >= 1000 {
			return AgentEvent{}, failure("QUEUE_OVERFLOW", "collection organic notice queue limit (1000) exceeded")
		}
		gen, err := retrievalGeneration(ctx, tx)
		if err != nil {
			return AgentEvent{}, err
		}
		reservedDeliveryID := uuid.NewString()
		_, err = tx.Exec(ctx, `INSERT INTO cairn.agent_organic_notice(repo, event_id, recipient_agent_id, recipient_inbox, publisher_principal, reserved_delivery_id, state, restore_generation, created_at, expires_at) VALUES($1,$2,$3,$4,$5,$6,'queued',$7,clock_timestamp(),$8)`, req.Repo, id, agentID, req.Destination.Name, s.channel.Principal, reservedDeliveryID, gen, *req.NoticeExpiresAt)
		if err != nil {
			return AgentEvent{}, err
		}
	} else if req.Destination.Type == "agent" {
		if delay > 0 {
			_, err = tx.Exec(ctx, `INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer,available_at) SELECT $1,$2,$3,created_at+make_interval(secs=>$4) FROM cairn.agent_event WHERE event_id=$2`, uuid.NewString(), id, req.Destination.Name, delay)
		} else {
			_, err = tx.Exec(ctx, `INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer) VALUES($1,$2,$3)`, uuid.NewString(), id, req.Destination.Name)
		}
	} else if req.Destination.Type == "pool" {
		_, err = tx.Exec(ctx, `INSERT INTO cairn.agent_pool_request(event_id) VALUES($1)`, id)
	} else if admission != nil || singleWakePost(req) {
		consumers := []string{}
		if admission != nil {
			consumers = admission.Consumers
		}
		if singleWakePost(req) {
			// Under enforcement, record exactly the set admission evaluated
			// and charged; its first entry is the one delivery.
			var eligible []string
			var cErr error
			if admission != nil {
				eligible = admission.SingleWake
			} else {
				eligible, cErr = singleWakeEligibleTx(ctx, tx, singleWakeEvent{repo: req.Repo, topic: req.Destination.Name, campaign: req.Campaign, publisher: s.channel.Principal, kind: req.Kind, action: req.Action, urgency: urgencyStr, blocker: req.Blocker, sensitivity: sensitivity})
			}
			if cErr == nil {
				cErr = recordSingleWakeTx(ctx, tx, id, eligible)
			}
			if cErr != nil {
				return AgentEvent{}, cErr
			}
			if admission == nil {
				consumers = eligible[:min(1, len(eligible))]
			}
		}
		if delay > 0 {
			_, err = tx.Exec(ctx, `INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer,available_at) SELECT gen_random_uuid(),$1,target.consumer,e.created_at+make_interval(secs=>$3) FROM unnest($2::text[]) target(consumer) JOIN cairn.agent_event e ON e.event_id=$1`, id, consumers, delay)
		} else {
			_, err = tx.Exec(ctx, `INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer) SELECT gen_random_uuid(),$1,consumer FROM unnest($2::text[]) target(consumer)`, id, consumers)
		}
	} else {
		if delay > 0 {
			_, err = tx.Exec(ctx, `INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer,available_at) SELECT gen_random_uuid(),$1,s.consumer,e.created_at+make_interval(secs=>$4) FROM cairn.agent_subscription s JOIN cairn.agent_event e ON e.event_id=$1 WHERE s.repo=$2 AND s.topic=$3 AND s.active AND cairn.subscription_matches_event(s.filter,$2,s.consumer,$5,$6,$7,$8,$9,$10)`, id, req.Repo, req.Destination.Name, delay, s.channel.Principal, req.Kind, req.Action, urgencyStr, req.Blocker, sensitivity)
		} else {
			_, err = tx.Exec(ctx, `INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer) SELECT gen_random_uuid(),$1,s.consumer FROM cairn.agent_subscription s WHERE s.repo=$2 AND s.topic=$3 AND s.active AND cairn.subscription_matches_event(s.filter,$2,s.consumer,$4,$5,$6,$7,$8,$9)`, id, req.Repo, req.Destination.Name, s.channel.Principal, req.Kind, req.Action, urgencyStr, req.Blocker, sensitivity)
		}
	}
	if err != nil {
		return AgentEvent{}, err
	}
	if req.Kind == "notice" && req.Supersedes != "" && req.NoticeDelivery != "next_organic_turn" {
		err = applyNoticeSupersession(ctx, tx, checks.superseded, `UPDATE cairn.agent_delivery d SET state='ignored',completed_at=clock_timestamp(),code='superseded',superseded_by=$1 FROM cairn.agent_event e WHERE d.event_id=e.event_id AND e.repo=$2 AND e.publisher=$3 AND e.kind='notice' AND e.notice_supersedes=$4 AND ($5='shareable' OR e.sensitivity='local') AND e.event_id<>$1 AND d.state='pending' AND EXISTS(SELECT 1 FROM cairn.agent_delivery dn WHERE dn.event_id=$1 AND dn.consumer=d.consumer) AND `+wakeHold+` AND `+sessionInboxHold, id, req.Repo, s.channel.Principal, req.Supersedes, sensitivity)
		if err == nil {
			err = applyNoticeSupersession(ctx, tx, checks.superseded, `UPDATE cairn.agent_organic_notice q SET state='unavailable',unavailable_reason='superseded' FROM cairn.agent_event e WHERE q.event_id=e.event_id AND q.repo=$2 AND q.publisher_principal=$3 AND EXISTS(SELECT 1 FROM cairn.agent_delivery dn WHERE dn.event_id=$1 AND dn.consumer=q.recipient_inbox) AND e.kind='notice' AND e.notice_supersedes=$4 AND ($5='shareable' OR e.sensitivity='local') AND q.event_id<>$1 AND q.state='queued'`, id, req.Repo, s.channel.Principal, req.Supersedes, sensitivity)
		}
		if err != nil {
			return AgentEvent{}, err
		}
	}
	if req.ResponseGroup != nil {
		if err = createResponseGroup(ctx, tx, id, *req.ResponseGroup); err != nil {
			return AgentEvent{}, err
		}
	}
	if req.Kind == "request" {
		if req.Destination.Type == "pool" {
			err = reservePoolClosureTx(ctx, tx, id)
		} else {
			err = reserveRequestClosuresTx(ctx, tx, id)
		}
		if err != nil {
			return AgentEvent{}, err
		}
	}
	event, err := s.readEventRaw(ctx, tx, id, dest)
	if err != nil {
		return event, err
	}
	// Consume before group observation: closing the group releases its
	// unused reservations, and the matched one must already be delivered.
	if err = consumeReplyClosureTx(ctx, tx, closure, id); err != nil {
		return event, err
	}
	if err = observeGroupResponse(ctx, tx, event); err != nil {
		return event, err
	}
	return event, resolveWaitsOnEvent(ctx, tx, event)
}

// Read the actual rows an UPDATE won under its row locks. The caller can
// refuse the scope of those effects before the transaction commits.
func applyNoticeSupersession(ctx context.Context, tx pgx.Tx, check func([]string) error, update string, args ...any) error {
	if check == nil {
		_, err := tx.Exec(ctx, update, args...)
		return err
	}
	rows, err := tx.Query(ctx, update+" RETURNING e.event_id::text", args...)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	return check(ids)
}

func (s *Store) PublishEvent(ctx context.Context, req PublishEventRequest, dest Destination) (AgentEvent, error) {
	return s.publishEvent(ctx, req, dest, false)
}

// Campaign journals allocated these inner request UUIDs before the publication
// began. The old receipt digest omitted Campaign. Accept that exact legacy
// receipt, while rejecting changed input and keeping the public API strict.
func (s *Store) publishJournalEvent(ctx context.Context, req PublishEventRequest, campaign string, dest Destination) (AgentEvent, error) {
	req.Campaign = campaign
	out, err := s.publishEvent(ctx, req, dest, false)
	if Code(err) != "IDEMPOTENCY_CONFLICT" {
		return out, err
	}
	req.Campaign = ""
	return s.publishEvent(ctx, req, dest, true)
}

func (s *Store) publishEvent(ctx context.Context, req PublishEventRequest, dest Destination, replayOnly bool) (AgentEvent, error) {
	var err error
	if req, err = s.normalizePublication(req, dest); err != nil {
		return AgentEvent{}, err
	}
	out, err := mutate(ctx, s.eventTransaction(req.Repo), "event-publish", req.RequestID, req, func(tx pgx.Tx) (AgentEvent, error) {
		if replayOnly {
			return AgentEvent{}, failure("IDEMPOTENCY_CONFLICT", "legacy publication receipt is unavailable")
		}
		return s.publishEventTx(ctx, tx, req, dest, "")
	}, func(tx pgx.Tx) error {
		// Cached publication responses must not bypass a profile's current destination.
		var visible bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cairn.memory_record m JOIN cairn.record_version v USING(record_id) WHERE m.record_id=$1 AND v.version=$2 AND v.repo=$3 AND (m.sensitivity='shareable' OR $4))`, req.Ref.RecordID, req.Ref.Version, req.Repo, dest.AllowLocal).Scan(&visible)
		if err != nil {
			return err
		}
		if !visible {
			return failure("NOT_FOUND", "source version unavailable")
		}
		if req.CausationID != "" {
			if _, err = s.readEvent(ctx, tx, req.CausationID, dest); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return out, s.retainEventAdmissionRefusal(ctx, req.Repo, err)
	}
	redactEventRouting(&out, dest.AllowLocal)
	// A cached publication response must not bypass campaign redaction for
	// the current destination either.
	if out.Campaign != "" && !dest.AllowLocal {
		var sens string
		qErr := s.pool.QueryRow(ctx, `SELECT sensitivity FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2`, out.Repo, out.Campaign).Scan(&sens)
		if qErr != nil || sens == "local" {
			out.Campaign = ""
		}
	}
	return out, nil
}

func (s *Store) SetSubscription(ctx context.Context, req SubscriptionRequest) (AgentSubscription, error) {
	var err error
	if req.Repo, err = s.eventScope(req.Repo, req.Agent); err != nil {
		return AgentSubscription{}, err
	}
	if !eventName.MatchString(req.Topic) {
		return AgentSubscription{}, failure("INVALID_REQUEST", "invalid topic")
	}
	normFilter, err := NormalizeSubscriptionFilter(req.Filter)
	if err != nil {
		return AgentSubscription{}, err
	}
	if !req.Active && normFilter != nil {
		return AgentSubscription{}, failure("INVALID_REQUEST", "subscription filter requires active=true")
	}
	req.Filter = normFilter
	return mutate(ctx, s.eventTransaction(req.Repo), "event-subscribe", req.RequestID, req, func(tx pgx.Tx) (AgentSubscription, error) {
		var old bool
		var oldFilter *SubscriptionFilter
		err := tx.QueryRow(ctx, `SELECT active, filter FROM cairn.agent_subscription WHERE repo=$1 AND consumer=$2 AND topic=$3`, req.Repo, s.channel.Principal, req.Topic).Scan(&old, &oldFilter)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return AgentSubscription{}, err
		}
		changed := errors.Is(err, pgx.ErrNoRows) || old != req.Active || !subscriptionFilterEqual(oldFilter, req.Filter)
		filterBytes, err := encodeSubscriptionFilter(req.Filter)
		if err != nil {
			return AgentSubscription{}, err
		}
		if changed {
			if _, err = tx.Exec(ctx, `INSERT INTO cairn.agent_subscription_change(repo,topic,active,filter) VALUES($1,$2,$3,$4::jsonb)`, req.Repo, req.Topic, req.Active, filterBytes); err != nil {
				return AgentSubscription{}, err
			}
		}
		var result AgentSubscription
		err = tx.QueryRow(ctx, `INSERT INTO cairn.agent_subscription(repo,topic,active,filter) VALUES($1,$2,$3,$4::jsonb) ON CONFLICT(repo,consumer,topic) DO UPDATE SET active=excluded.active,filter=excluded.filter,changed_at=CASE WHEN $5 THEN clock_timestamp() ELSE agent_subscription.changed_at END RETURNING consumer,topic,active,filter,changed_at`, req.Repo, req.Topic, req.Active, filterBytes, changed).Scan(&result.Consumer, &result.Topic, &result.Active, &result.Filter, &result.ChangedAt)
		return result, err
	})
}

type EventSubscriptionPage struct {
	Subscriptions []AgentSubscription `json:"subscriptions"`
	NextTopic     string              `json:"next_topic"`
	More          bool                `json:"more"`
}

func (s *Store) EventSubscriptions(ctx context.Context, req EventQuery) (EventSubscriptionPage, error) {
	out := EventSubscriptionPage{Subscriptions: []AgentSubscription{}, NextTopic: req.Topic}
	repo, err := s.eventScope(req.Repo, req.Agent)
	if err != nil {
		return out, err
	}
	limit, err := eventLimit(req.Limit)
	if err != nil {
		return out, err
	}
	if req.After != 0 || (req.Topic != "" && !eventName.MatchString(req.Topic)) {
		return out, failure("INVALID_REQUEST", "subscriptions use topic as an exclusive alphabetical cursor")
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT consumer,topic,active,filter,changed_at FROM cairn.agent_subscription WHERE repo=$1 AND consumer=$2 AND topic>$3 ORDER BY topic LIMIT $4`, repo, s.channel.Principal, req.Topic, limit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var sub AgentSubscription
		if err = rows.Scan(&sub.Consumer, &sub.Topic, &sub.Active, &sub.Filter, &sub.ChangedAt); err != nil {
			return out, err
		}
		if len(out.Subscriptions) == limit {
			out.More = true
			break
		}
		out.Subscriptions = append(out.Subscriptions, sub)
		out.NextTopic = sub.Topic
	}
	return out, rows.Err()
}

func (s *Store) Events(ctx context.Context, req EventQuery, dest Destination) (EventPage, error) {
	var out EventPage
	out.Events = []AgentEvent{}
	out.NextAfter = req.After
	if err := validEventDestination(dest); err != nil {
		return out, err
	}
	repo, err := s.eventScope(req.Repo, req.Agent)
	if err != nil {
		return out, err
	}
	limit, err := eventLimit(req.Limit)
	if err != nil {
		return out, err
	}
	if req.After < 0 || (req.Topic != "" && !eventName.MatchString(req.Topic)) {
		return out, failure("INVALID_REQUEST", "invalid event query")
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT `+eventColumns+` FROM cairn.agent_event e WHERE e.repo=$1 AND `+eventVisible+` AND e.position>$4 AND ($5='' OR (e.destination_type='topic' AND e.destination_name=$5)) ORDER BY e.position LIMIT $6`, repo, s.channel.Principal, dest.AllowLocal, req.After, req.Topic, limit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return out, err
		}
		redactEventRouting(&e, dest.AllowLocal)
		if len(out.Events) == limit {
			out.More = true
			break
		}
		out.Events = append(out.Events, e)
		out.NextAfter = e.Position
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	for i := range out.Events {
		if err := s.redactEventCampaignTx(ctx, tx, &out.Events[i], dest); err != nil {
			return out, err
		}
	}
	return out, nil
}

const deliveryControl = `CASE WHEN d.control_at IS NULL THEN NULL ELSE jsonb_build_object('at',d.control_at,'by',d.control_by,'code',d.code) END`
const deliveryColumns = `d.delivery_id::text,d.consumer,d.state,d.available_at,COALESCE(d.lease_id::text,''),d.lease_until,d.attempts,d.completed_at,d.code,COALESCE(d.superseded_by::text,''),d.result_id::text,d.result_version,` + deliveryControl + `,d.completed_after_lease`

func scanDelivery(row pgx.Row) (AgentDelivery, error) {
	var d AgentDelivery
	var id *string
	var version *int
	err := row.Scan(&d.DeliveryID, &d.Consumer, &d.State, &d.AvailableAt, &d.LeaseID, &d.LeaseUntil, &d.Attempts, &d.CompletedAt, &d.Code, &d.SupersededBy, &id, &version, &d.Control, &d.Late)
	if id != nil && version != nil {
		d.Result = &RecordVersionRef{RecordID: *id, Version: *version}
	}
	return d, err
}
func (s *Store) ownedDelivery(ctx context.Context, tx pgx.Tx, id string, dest Destination) (AgentDelivery, error) {
	cols := strings.Replace(deliveryColumns, "COALESCE(d.superseded_by::text,'')", "COALESCE((SELECT CASE WHEN se.sensitivity='shareable' OR $3 THEN d.superseded_by::text ELSE '' END FROM cairn.agent_event se WHERE se.event_id=d.superseded_by),'')", 1)
	d, err := scanDelivery(tx.QueryRow(ctx, `SELECT `+cols+` FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) WHERE d.delivery_id=$1 AND d.consumer=$2 AND (e.sensitivity='shareable' OR $3) FOR UPDATE OF d`, id, s.channel.Principal, dest.AllowLocal))
	if errors.Is(err, pgx.ErrNoRows) {
		return d, failure("NOT_FOUND", "delivery not found")
	}
	if err != nil {
		return d, err
	}
	var eventID string
	if err = tx.QueryRow(ctx, `SELECT event_id::text FROM cairn.agent_delivery WHERE delivery_id=$1`, id).Scan(&eventID); err != nil {
		return d, err
	}
	d.Event, err = s.readEvent(ctx, tx, eventID, dest)
	if d.Event.NoticePolicy == nil {
		d.AvailableAt = nil // Do not expand the default delivery envelope.
	}
	return d, err
}

func (s *Store) NextEvent(ctx context.Context, req NextEventRequest, dest Destination) (NextEventResult, error) {
	var out NextEventResult
	if err := validEventDestination(dest); err != nil {
		return out, err
	}
	repo, err := s.eventScope(req.Repo, req.Agent)
	if err != nil {
		return out, err
	}
	seconds, err := leaseSeconds(req.LeaseSeconds)
	if err != nil {
		return out, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	out, err = s.nextEventTx(ctx, tx, repo, dest, seconds, nil)
	if err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// nextEventCandidate is shared by the claim and the swarm's read-only inbox
// head preview. The claim alone adds its row lock.
const nextEventCandidate = `SELECT d.delivery_id::text FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
	WHERE e.repo=$1 AND d.consumer=$2 AND (e.sensitivity='shareable' OR $3)
	AND d.available_at<=clock_timestamp() AND e.task_deadline IS NULL
	AND ` + requestAdmissionOpen + ` AND ` + wakeHold + ` AND ` + waitNotificationAdmissionOpen + `
	AND (d.state='pending' OR (d.state='leased' AND d.lease_until<=clock_timestamp()))
	ORDER BY e.position`

// nextEventTx lets a scoped caller check the inbox head before leasing it.
// That caller skips the general expiry sweep and changes only the selected
// delivery. The claim query still excludes work past its admission limit.
func (s *Store) nextEventTx(ctx context.Context, tx pgx.Tx, repo string, dest Destination, seconds int, beforeClaim func(string) error) (NextEventResult, error) {
	var out NextEventResult
	var err error
	if _, err = retrievalGeneration(ctx, tx); err != nil {
		return out, err
	}
	if s.session != nil {
		agent, err := currentAgentSession(ctx, tx, s.session.Ref, s.session.Profile, repo, true, dest)
		if err != nil {
			return out, err
		}
		if err = activeAgent(agent); err != nil {
			return out, err
		}
	}
	if beforeClaim == nil {
		if _, err = expireRequestDeliveries(ctx, tx, s, repo, s.channel.Principal, dest.AllowLocal); err != nil {
			return out, err
		}
	}
	nativeBusy, err := principalWorkOpen(ctx, tx, s.channel.Principal)
	if err != nil {
		return out, err
	}
	if nativeBusy {
		return out, nil
	}
	rowLock := " FOR UPDATE OF d"
	if beforeClaim == nil {
		rowLock += " SKIP LOCKED"
	}
	var id string
	err = tx.QueryRow(ctx, nextEventCandidate+rowLock+` LIMIT 1`, repo, s.channel.Principal, dest.AllowLocal).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if beforeClaim != nil {
		if err := beforeClaim(id); err != nil {
			return out, err
		}
	}
	if err = leaseDelivery(ctx, tx, id, uuid.NewString(), time.Duration(seconds)*time.Second); err != nil {
		return out, err
	}
	d, err := s.ownedDelivery(ctx, tx, id, dest)
	if err != nil {
		return out, err
	}
	if err := s.hydrateCampaignContextTx(ctx, tx, &d, dest); err != nil {
		return out, err
	}
	out.Delivery = &d
	return out, nil
}

func checkEventLease(ctx context.Context, tx pgx.Tx, d AgentDelivery, lease string) error {
	_, err := eventLease(ctx, tx, d, lease, nil)
	return err
}

// The native attempt row names the exact claim: its lease, agent, execution
// and base profile. Only that session's own attempt can carry a lapsed lease.
const nativeLeaseHold = `SELECT EXISTS(SELECT 1 FROM cairn.agent_session_attempt n WHERE ((n.delivery_id=$1 AND n.lease_id=$2) OR EXISTS(SELECT 1 FROM cairn.agent_session_digest_item di WHERE di.attempt_id=n.attempt_id AND di.delivery_id=$1 AND di.lease_id=$2)) AND n.agent_id=$3 AND n.execution_id=$4 AND n.owner=$5 AND `

// eventLease checks completion ownership. With a native session, an expired
// lease is still accepted (late=true) while that session's unfinished attempt
// holds the delivery under the same lease: the hold, not the lease, excludes
// every other consumer. The caller's delivery row lock serializes this with
// host reconciliation and operator release, which also lock that row.
func eventLease(ctx context.Context, tx pgx.Tx, d AgentDelivery, lease string, hold *agentSessionChannel) (bool, error) {
	var live, withinDeadline bool
	if d.State != "leased" || d.LeaseID != lease {
		if hold != nil && d.State == "failed" {
			var released bool
			// Cancellation cleanup keeps its own STALE_LEASE contract; this names
			// a hold closed without completion by its host or an operator.
			if err := tx.QueryRow(ctx, nativeLeaseHold+`finished_at IS NOT NULL AND reason IN ('turn_ended','process_exited','operator_released'))`, d.DeliveryID, lease, hold.Ref.AgentID, hold.Ref.ExecutionID, hold.Profile).Scan(&released); err != nil {
				return false, err
			}
			if released {
				return false, failure("HOLD_RELEASED", "this native hold was reconciled or released before completion; the result was not accepted")
			}
		}
		return false, failure("STALE_LEASE", "delivery is not owned by this lease")
	}
	if err := tx.QueryRow(ctx, `SELECT d.lease_until>clock_timestamp(),e.task_deadline IS NULL OR e.task_deadline>clock_timestamp() FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) WHERE d.delivery_id=$1`, d.DeliveryID).Scan(&live, &withinDeadline); err != nil {
		return false, err
	}
	late := false
	if !live {
		if hold != nil {
			if err := tx.QueryRow(ctx, nativeLeaseHold+`finished_at IS NULL)`, d.DeliveryID, lease, hold.Ref.AgentID, hold.Ref.ExecutionID, hold.Profile).Scan(&late); err != nil {
				return false, err
			}
		}
		if !late {
			return false, failure("STALE_LEASE", "delivery lease expired")
		}
	}
	if !withinDeadline {
		return false, failure("DEADLINE_EXCEEDED", "request task deadline reached; its host must stop and reconcile the hold")
	}
	var cancelled bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cairn.agent_session_attempt n WHERE (n.delivery_id=$1 OR EXISTS(SELECT 1 FROM cairn.agent_session_digest_item di WHERE di.attempt_id=n.attempt_id AND di.delivery_id=$1)) AND n.finished_at IS NULL AND n.cancel_requested_at IS NOT NULL)`, d.DeliveryID).Scan(&cancelled); err != nil {
		return false, err
	}
	if cancelled {
		return false, failure("REQUEST_CANCELLED", "operator cancellation is pending; stop the native turn and confirm owned tool cleanup")
	}
	return late, nil
}

func (s *Store) ChangeEventLease(ctx context.Context, req EventLeaseRequest, renew bool, dest Destination) (AgentDelivery, error) {
	if err := validEventDestination(dest); err != nil {
		return AgentDelivery{}, err
	}
	if validID(req.DeliveryID) != nil || validID(req.LeaseID) != nil {
		return AgentDelivery{}, failure("INVALID_REQUEST", "delivery and lease UUIDs required")
	}
	seconds, err := leaseSeconds(req.LeaseSeconds)
	if err != nil {
		return AgentDelivery{}, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return AgentDelivery{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = retrievalGeneration(ctx, tx); err != nil {
		return AgentDelivery{}, err
	}
	d, err := s.ownedDelivery(ctx, tx, req.DeliveryID, dest)
	if err != nil {
		return d, err
	}
	if err = checkEventLease(ctx, tx, d, req.LeaseID); err != nil {
		return d, err
	}
	if renew {
		err = renewDelivery(ctx, tx, d.DeliveryID, time.Duration(seconds)*time.Second)
	} else {
		err = releaseDelivery(ctx, tx, d.DeliveryID, 0)
	}
	if err != nil {
		return d, err
	}
	d, err = s.ownedDelivery(ctx, tx, d.DeliveryID, dest)
	if err != nil {
		return d, err
	}
	if renew {
		// Renewal is the refresh point immediately before prompt
		// construction: a correction committed since claim rides here.
		if err := s.hydrateCampaignContextTx(ctx, tx, &d, dest); err != nil {
			return d, err
		}
	}
	return d, tx.Commit(ctx)
}

func (s *Store) CompleteEvent(ctx context.Context, req CompleteEventRequest, dest Destination) (AgentDelivery, error) {
	if err := validEventDestination(dest); err != nil {
		return AgentDelivery{}, err
	}
	if validID(req.DeliveryID) != nil || validID(req.LeaseID) != nil {
		return AgentDelivery{}, failure("INVALID_REQUEST", "delivery and lease UUIDs required")
	}
	if req.Disposition != "handled" && req.Disposition != "ignored" && req.Disposition != "failed" {
		return AgentDelivery{}, failure("INVALID_REQUEST", "disposition must be handled, ignored or failed")
	}
	if (req.Disposition == "handled" && req.Code != "") || (req.Disposition != "handled" && req.Code != "unsupported_kind" && req.Code != "source_unavailable" && req.Code != "processing_failed") {
		return AgentDelivery{}, failure("INVALID_REQUEST", "invalid disposition code")
	}
	if req.Draft != nil {
		draft := *req.Draft
		req.Draft = &draft
		if req.Disposition != "handled" {
			return AgentDelivery{}, failure("INVALID_REQUEST", "only handled events can create results")
		}
		if req.Draft.Sensitivity == "" {
			req.Draft.Sensitivity = "local"
		}
		if req.Draft.Sensitivity != "local" && req.Draft.Sensitivity != "shareable" {
			return AgentDelivery{}, failure("INVALID_REQUEST", "invalid result sensitivity")
		}
	}
	usedDefault := req.DefaultResultScope
	if usedDefault && (req.Draft == nil || req.Draft.Scope.TaskID != CoordinationResultTask(req.DeliveryID) || req.Draft.Scope.RunID != "*") {
		return AgentDelivery{}, failure("INVALID_REQUEST", "default result scope must name this delivery and wildcard run")
	}
	req.DefaultResultScope = false
	authorize := func(tx pgx.Tx) error {
		_, err := s.ownedDelivery(ctx, tx, req.DeliveryID, dest)
		return err
	}
	done, err := mutate(ctx, s, "event-complete", req.RequestID, req, func(tx pgx.Tx) (AgentDelivery, error) {
		return s.completeEventTx(ctx, tx, req, dest)
	}, authorize)
	if !usedDefault || Code(err) != "IDEMPOTENCY_CONFLICT" {
		return done, err
	}
	// Before delivery-scoped defaults, clients sent "*" for both scope labels.
	// Replay only an existing receipt whose full legacy request still matches.
	legacy := *req.Draft
	legacy.Scope.TaskID = "*"
	req.Draft = &legacy
	return mutate(ctx, s, "event-complete", req.RequestID, req, func(pgx.Tx) (AgentDelivery, error) {
		return AgentDelivery{}, err
	}, authorize)
}

func (s *Store) completeEventTx(ctx context.Context, tx pgx.Tx, req CompleteEventRequest, dest Destination) (AgentDelivery, error) {
	d, err := s.ownedDelivery(ctx, tx, req.DeliveryID, dest)
	if err != nil {
		return d, err
	}
	late, err := eventLease(ctx, tx, d, req.LeaseID, s.session)
	if err != nil {
		return d, err
	}
	var resultID *string
	var resultVersion *int
	if req.Draft != nil {
		if req.Draft.Scope.Repo == "" {
			req.Draft.Scope.Repo = d.Event.Repo
		}
		if err = req.Draft.validate(); err != nil {
			return d, err
		}
		if req.Draft.Scope.Repo != d.Event.Repo {
			return d, failure("AUTHORITY_DENIED", "result must use the event collection")
		}
		if req.Draft.AttemptID != "" {
			if err = lock(ctx, tx, "attempt:"+req.Draft.AttemptID); err != nil {
				return d, err
			}
		}
		id := uuid.NewString()
		if _, err = tx.Exec(ctx, `INSERT INTO cairn.memory_record(record_id,current_version,sensitivity) VALUES($1,1,'shareable')`, id); err != nil {
			return d, err
		}
		r, err := insertVersion(ctx, tx, id, 1, *req.Draft)
		if err != nil {
			return d, err
		}
		if req.Draft.Scope.repositoryRecall() {
			// An explicit scope is part of the historical result. In an enrolled
			// campaign, broad worker results enter the editor's evidence queue.
			route, err := s.documentarianRouteTx(ctx, tx, d.Event.Repo, dest)
			if err != nil {
				return d, err
			}
			if route != nil {
				if _, err := tx.Exec(ctx, `INSERT INTO cairn.documentarian_change
					(repo,campaign,kind,source_key,summary,result_id,result_version)
					VALUES ($1,$2,'completion',$3,'Worker completed a delivery',$4,$5)`,
					d.Event.Repo, route.access.campaign, d.DeliveryID, r.RecordID, r.Version); err != nil {
					return d, err
				}
			}
		}
		resultID = &r.RecordID
		resultVersion = &r.Version
	}
	if err = settleDelivery(ctx, tx, d.DeliveryID, req.Disposition, req.Code, resultID, resultVersion, late); err != nil {
		return d, err
	}
	return s.ownedDelivery(ctx, tx, d.DeliveryID, dest)
}

func (s *Store) AgentEventStatus(ctx context.Context, req EventStatusRequest, dest Destination) (EventStatus, error) {
	var out EventStatus
	out.Deliveries = []AgentDelivery{}
	if err := validEventDestination(dest); err != nil {
		return out, err
	}
	if validID(req.EventID) != nil || (req.After != "" && validID(req.After) != nil) {
		return out, failure("INVALID_REQUEST", "event and after must be UUIDs")
	}
	limit, err := eventLimit(req.Limit)
	if err != nil {
		return out, err
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	out.Event, err = s.readEvent(ctx, tx, req.EventID, dest)
	if err != nil {
		return out, err
	}
	if out.Event.Destination.Type == "pool" {
		out.Pool, err = readPoolStatus(ctx, tx, req.EventID)
		if err != nil {
			return out, err
		}
	}
	consumers := []string{s.channel.Principal}
	publisherVisible := out.Event.From == s.channel.Principal
	if s.session != nil {
		preds, err := s.successorAuthorizedPredecessorsTx(ctx, tx, req.EventID, dest.AllowLocal)
		if err != nil {
			return out, err
		}
		for _, p := range preds {
			consumers = append(consumers, p)
			if out.Event.From == p {
				publisherVisible = true
			}
		}
	}
	statusCols := strings.Replace(deliveryColumns, "COALESCE(d.superseded_by::text,'')", "COALESCE((SELECT CASE WHEN se.sensitivity='shareable' OR $6 THEN d.superseded_by::text ELSE '' END FROM cairn.agent_event se WHERE se.event_id=d.superseded_by),'')", 1)
	statusCols = strings.Replace(statusCols, "d.result_id::text,d.result_version", "CASE WHEN rm.sensitivity='shareable' OR $6 THEN d.result_id::text END,CASE WHEN rm.sensitivity='shareable' OR $6 THEN d.result_version END", 1)
	rows, err := tx.Query(ctx, `SELECT `+statusCols+` FROM cairn.agent_delivery d LEFT JOIN cairn.memory_record rm ON rm.record_id=d.result_id WHERE event_id=$1 AND ($2 OR consumer=ANY($3)) AND ($4='' OR delivery_id>NULLIF($4,'')::uuid) ORDER BY delivery_id LIMIT $5`, req.EventID, publisherVisible, consumers, req.After, limit+1, dest.AllowLocal)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return out, err
		}
		if len(out.Deliveries) == limit {
			out.More = true
			break
		}
		d.Event = out.Event
		if out.Event.NoticePolicy == nil {
			d.AvailableAt = nil
		}
		d.LeaseID = ""
		d.LeaseUntil = nil
		out.Deliveries = append(out.Deliveries, d)
		out.NextAfter = d.DeliveryID
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	ids := make([]string, len(out.Deliveries))
	for i, d := range out.Deliveries {
		ids[i] = d.DeliveryID
	}
	diagnoses, err := deliveryDiagnoses(ctx, tx, ids, dest.AllowLocal)
	if err != nil {
		return out, err
	}
	for i := range out.Deliveries {
		diag := diagnoses[out.Deliveries[i].DeliveryID]
		if out.Event.Kind != "request" && (diag == nil || diag.Recipient.Presence != "stopped") {
			continue
		}
		out.Deliveries[i].Diagnosis = diag
		if host := out.Deliveries[i].Diagnosis.Host; host != nil && host.DeliveryID != out.Deliveries[i].DeliveryID {
			// A session-level explanation may help this event, but another
			// publisher's delivery identifier is not part of its read scope.
			host.DeliveryID = ""
		}
	}
	return out, nil
}

func (s *Store) AgentEventStats(ctx context.Context, req EventQuery, dest Destination) (EventStats, error) {
	var out EventStats
	if req.Topic != "" || req.After != 0 || req.Limit != 0 {
		return out, failure("INVALID_REQUEST", "event metrics accept only repo and agent")
	}
	if err := validEventDestination(dest); err != nil {
		return out, err
	}
	repo, err := s.eventScope(req.Repo, req.Agent)
	if err != nil {
		return out, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `SELECT count(*) FROM cairn.agent_event e WHERE repo=$1 AND publisher=$2 AND (sensitivity='shareable' OR $3)`, repo, s.channel.Principal, dest.AllowLocal).Scan(&out.Published)
	if err != nil {
		return out, err
	}
	err = tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE d.state='pending'),count(*) FILTER(WHERE d.state='leased'),count(*) FILTER(WHERE d.state='leased' AND lease_until<=clock_timestamp()),count(*) FILTER(WHERE d.state='handled'),count(*) FILTER(WHERE d.state='ignored'),count(*) FILTER(WHERE d.state='ignored' AND d.code='superseded'),count(*) FILTER(WHERE d.state='failed'),COALESCE(sum(greatest(d.attempts-1,0)),0),COALESCE(extract(epoch FROM clock_timestamp()-min(e.created_at) FILTER(WHERE d.state IN ('pending','leased'))),0) FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) WHERE e.repo=$1 AND d.consumer=$2 AND (e.sensitivity='shareable' OR $3)`, repo, s.channel.Principal, dest.AllowLocal).Scan(&out.Deliveries, &out.Pending, &out.Leased, &out.Expired, &out.Handled, &out.Ignored, &out.Superseded, &out.Failed, &out.Redeliveries, &out.OldestSeconds)
	return out, err
}
