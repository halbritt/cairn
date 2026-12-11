// Package core owns Cairn's transactional memory. It is an experimental trusted
// host library, not an authentication endpoint or a consequential decision API.
package core

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

type Error struct {
	Admission *EventAdmissionRefusal
	// Conflict carries the bounded current payload of a VERSION_CONFLICT so
	// an authorized writer can rebase in one step. It is populated only
	// after write authorization and destination visibility checks.
	Conflict  *VersionConflictDetail
	RefusalID string
	Code      string
	Message   string
	Cause     error
}

// VersionConflictDetail is the inline current payload of a version conflict.
// Exactly one payload is set: a campaign ledger item (constraint writes) or a
// documentarian topic's current record reference and body (campaign brief).
type VersionConflictDetail struct {
	LedgerItem *CampaignLedgerItem `json:"ledger_item,omitempty"`
	TopicKey   string              `json:"topic_key,omitempty"`
	Record     *RecordVersionRef   `json:"record,omitempty"`
	Body       string              `json:"body,omitempty"`
}

func (e *Error) Error() string           { return e.Code + ": " + e.Message }
func (e *Error) Unwrap() error           { return e.Cause }
func failure(code, message string) error { return &Error{Code: code, Message: message} }
func Code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	if ContextEnded(err) {
		return "TIMEOUT"
	}
	return "STORE_ERROR"
}

// ContextEnded reports an untyped failure caused by the caller's context ending,
// either at its deadline or by cancellation (for an API request, the caller
// disconnecting). The work was abandoned and its transaction rolled back, so
// Code reports the retryable TIMEOUT instead of a store fault.
func ContextEnded(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// Channel is supplied by the trusted embedding host after authentication. Never
// construct it from request JSON. Instrumented permits service-owned events.
// SourceOpeningBinding makes new context-index receipts bind the source-opening
// policy; it is off unless the host sets it, and it follows the authenticated
// profile into agent-session views rather than the session's own principal.
const RoleInstaller = "installer"

type Channel struct {
	Principal            string
	Instrumented         bool
	Operator             bool
	CampaignLauncher     bool
	Repo                 string
	SourceOpeningBinding bool
	// CampaignConstraintsOff is the trusted host's emergency switch for
	// constraint attachment (CAIRN_CAMPAIGN_CONSTRAINTS=off). Storage and
	// history stay available; deliveries carry an explicit disabled marker.
	CampaignConstraintsOff bool
	Role                   string
}

type CompatibilityPolicy struct {
	MaxMigrationVersion   int
	SupportedWorkFeatures map[string]bool
}

type Scope struct {
	Repo   string `json:"repo"`
	TaskID string `json:"task_id"`
	RunID  string `json:"run_id"`
}

func (s Scope) validate() error {
	for _, v := range []string{s.Repo, s.TaskID, s.RunID} {
		if strings.TrimSpace(v) == "" || len(v) > 256 {
			return failure("INVALID_REQUEST", "scope requires explicit repo, task_id and run_id (1-256 bytes)")
		}
	}
	if s.Repo == "*" {
		return failure("INVALID_REQUEST", "repository cannot be global")
	}
	return nil
}

func (s *Store) checkRepo(repo string) error {
	if s.channel.Repo != "" && s.channel.Repo != repo {
		return failure("AUTHORITY_DENIED", "repository outside authenticated channel scope")
	}
	return nil
}

type Draft struct {
	Entities           []EntityRef      `json:"entities,omitempty" cbor:"entities,omitempty"`
	Relations          []RecordRelation `json:"relations,omitempty"`
	Pins               *Applicability   `json:"pins,omitempty"`
	Sensitivity        string           `json:"sensitivity,omitempty"`
	Kind               string           `json:"kind"`
	Body               string           `json:"body"`
	Scope              Scope            `json:"scope"`
	AttributedProducer string           `json:"attributed_producer,omitempty"`
	AttemptID          string           `json:"attempt_id,omitempty"`
	ResultRef          string           `json:"result_ref,omitempty"`
	ClaimType          string           `json:"claim_type"`
}

func (d *Draft) validate() error {
	var err error
	d.Entities, err = NormalizeEntities(d.Entities)
	if err != nil {
		return err
	}
	if err := validateRelations(d.Relations); err != nil {
		return err
	}
	if err := d.Pins.validate(); err != nil {
		return err
	}
	if err := d.Scope.validate(); err != nil {
		return err
	}
	switch d.Kind {
	case "note", "observation", "claim", "lesson", "procedure", "decision", "preference":
	default:
		return failure("INVALID_REQUEST", "unsupported ordinary record kind")
	}
	if strings.TrimSpace(d.Body) == "" || len(d.Body) > 65536 {
		return failure("INVALID_REQUEST", "body must contain 1-65536 bytes")
	}
	if len(d.AttributedProducer) > 256 || len(d.ResultRef) > 512 {
		return failure("INVALID_REQUEST", "attribution metadata too large")
	}
	switch d.ClaimType {
	case "self", "completion", "partial":
	default:
		return failure("INVALID_REQUEST", "claim_type must be self, completion or partial")
	}
	if d.ClaimType == "self" && (d.AttributedProducer != "" || d.AttemptID != "" || d.ResultRef != "") {
		return failure("INVALID_REQUEST", "self claim must not contain delegation attribution")
	}
	if d.ClaimType != "self" && strings.TrimSpace(d.AttributedProducer) == "" {
		return failure("INVALID_REQUEST", "delegated claim requires attributed_producer")
	}
	if d.AttemptID != "" {
		return validID(d.AttemptID)
	}
	return nil
}
func validID(id string) error {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed == uuid.Nil || parsed.String() != id {
		return failure("INVALID_REQUEST", "expected a nonzero canonical UUID")
	}
	return nil
}

type CreateRequest struct {
	RequestID string `json:"request_id"`
	Draft     Draft  `json:"draft"`
}
type EditRequest struct {
	RequestID       string `json:"request_id"`
	RecordID        string `json:"record_id"`
	ExpectedVersion int    `json:"expected_version"`
	Draft           Draft  `json:"draft"`
}
type Record struct {
	RecordID    string `json:"record_id"`
	Version     int    `json:"version"`
	Class       string `json:"class"`
	Lifecycle   string `json:"lifecycle"`
	Sensitivity string `json:"sensitivity"`
	Draft
	ObservedWriter   string    `json:"observed_writer"`
	Witness          string    `json:"witness"`
	WrittenAt        time.Time `json:"written_at"`
	AttributionState string    `json:"attribution_state"`
	// Documentarian is set when the write was saved as a proposal for a
	// campaign documentarian. The record is then the proposal itself (create)
	// or the unchanged target (edit).
	Documentarian *DocumentarianRouting `json:"documentarian,omitempty"`
}
type SpawnRequest struct {
	RequestID  string `json:"request_id"`
	AttemptID  string `json:"attempt_id"`
	Dispatcher string `json:"dispatcher"`
	Delegate   string `json:"delegate"`
	Scope      Scope  `json:"scope"`
}
type TerminalRequest struct {
	RequestID string `json:"request_id"`
	AttemptID string `json:"attempt_id"`
	State     string `json:"state"`
	ResultRef string `json:"result_ref,omitempty"`
}
type Attempt struct {
	AttemptID string `json:"attempt_id"`
	State     string `json:"state"`
}
