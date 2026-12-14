package core

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SwarmReplyRequest answers one request that was delivered to the operator
// (CAIRN-867, docs/decisions/0025-swarm-view-factory-and-host-reads.md). The reply is
// one response that names the request as its cause and shares its
// correlation, so a waiting sender resumes and a response group counts it.
// It does not settle the operator's delivery: that stays in the inbox until it
// is acknowledged in the order of the inbox (AC-94).
type SwarmReplyRequest struct {
	SwarmActionRequest
	DeliveryID string `json:"delivery_id"`
	Summary    string `json:"summary"`
	Body       string `json:"body"`
	// Sender, when set, must be the publisher of the request: a Station
	// replies only to requests of its own agent.
	Sender string `json:"sender,omitempty"`
	// Generation, when set, is the store generation the page observed.
	Generation int64           `json:"-"`
	Issue      *IssueSelection `json:"issue,omitempty"`
	// Decision, when set, replaces Summary and Body with a validated choice
	// (swarm_view_decision.go). Summary and Body must then be empty.
	Decision *SwarmDecision `json:"decision,omitempty"`
}

// SwarmReplyResult names the published response and the request it answers.
type SwarmReplyResult struct {
	ResponseEventID string `json:"response_event_id"`
	RequestEventID  string `json:"request_event_id"`
}

// The fixed refusals of a reply. The page names the first two in words.
const (
	SwarmReplyClosed  = "the request has closed"
	SwarmReplyRepeat  = "the request already has your reply"
	swarmReplyRequest = "only a request can be answered"
)

// swarmRequestClosedSQL is the closed test of a request pair (swarmPairsCTE)
// for one delivery d of request e: the page and the reply use one rule.
// %[1]s is the time of the read.
const swarmRequestClosedSQL = `(d.state NOT IN ('pending','leased')
 OR EXISTS(SELECT 1 FROM cairn.agent_closure_reservation cl WHERE cl.request_delivery_id=d.delivery_id AND cl.state IN ('released','delivered'))
 OR coalesce(e.task_deadline<=%[1]s,false)
 OR coalesce(e.admission_expires_at<=%[1]s AND d.state='pending',false)
 OR EXISTS(SELECT 1 FROM cairn.agent_response_group g WHERE g.event_id=e.event_id AND (g.state<>'open' OR g.deadline<=%[1]s)))`

// ReplySwarmRequest publishes the operator's one reply to an open request.
func (s *Store) ReplySwarmRequest(ctx context.Context, req SwarmReplyRequest) (SwarmReplyResult, error) {
	var out SwarmReplyResult
	if err := s.normalizeSwarmAction(&req.SwarmActionRequest); err != nil {
		return out, err
	}
	if err := validID(req.DeliveryID); err != nil {
		return out, err
	}
	if req.Decision != nil {
		if req.Summary != "" || req.Body != "" || req.Issue != nil {
			return out, failure("INVALID_REQUEST", "a decision carries no free-text summary, message or issue evidence")
		}
		if err := validateSwarmDecision(req.Decision); err != nil {
			return out, err
		}
		req.Summary, req.Body = swarmDecisionReply(*req.Decision)
	}
	if strings.TrimSpace(req.Summary) == "" || strings.TrimSpace(req.Body) == "" {
		return out, failure("INVALID_REQUEST", "a reply needs a summary and a message")
	}
	guard := func(tx pgx.Tx) error {
		if req.Generation == 0 {
			return nil
		}
		actual, err := retrievalGeneration(ctx, tx)
		if err != nil {
			return err
		}
		if actual != req.Generation {
			return failure("VERSION_CONFLICT", "read the new store window before replying")
		}
		return nil
	}
	// The intent leaves the campaign out: a reply does not use it, and a
	// retry after a change of membership must read back the first result.
	intent := struct {
		Collection string          `json:"collection"`
		DeliveryID string          `json:"delivery_id"`
		Summary    string          `json:"summary"`
		Body       string          `json:"body"`
		Sender     string          `json:"sender,omitempty"`
		Issue      *IssueSelection `json:"issue,omitempty"`
		// Omitted for a plain reply, so its intent is unchanged.
		Decision *SwarmDecision `json:"decision,omitempty"`
	}{req.Repo, req.DeliveryID, req.Summary, req.Body, req.Sender, req.Issue, req.Decision}
	event, err := mutate(ctx, s.eventTransaction(req.Repo), "event-publish", req.RequestID, intent, func(tx pgx.Tx) (AgentEvent, error) {
		var eventID, publisher, correlation, sensitivity, kind string
		var revision int
		var closed, replied bool
		err := tx.QueryRow(ctx, `SELECT e.event_id::text,e.publisher,coalesce(e.correlation_id::text,''),e.sensitivity,e.kind,e.version,
			`+fmt.Sprintf(swarmRequestClosedSQL, "clock_timestamp()")+`,
			EXISTS(SELECT 1 FROM cairn.agent_event r WHERE r.repo=e.repo AND r.causation_id=e.event_id AND r.publisher=d.consumer AND r.kind IN ('response','failure'))
			FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
			WHERE e.repo=$1 AND d.delivery_id=$2 AND d.consumer=$3
			AND NOT (e.destination_type='topic' AND e.destination_name='agent-board')
			FOR SHARE OF d`,
			req.Repo, req.DeliveryID, s.channel.Principal).Scan(&eventID, &publisher, &correlation, &sensitivity, &kind, &revision, &closed, &replied)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && req.Sender != "" && publisher != req.Sender) {
			return AgentEvent{}, swarmDeliveryNotFound()
		}
		if err != nil {
			return AgentEvent{}, err
		}
		switch {
		case kind != "request":
			return AgentEvent{}, failure("INVALID_REQUEST", swarmReplyRequest)
		case req.Decision != nil && (req.Decision.RequestEventID != eventID || req.Decision.Revision != revision):
			return AgentEvent{}, failure("VERSION_CONFLICT", SwarmDecisionMismatch)
		case replied:
			return AgentEvent{}, failure("VERSION_CONFLICT", SwarmReplyRepeat)
		case closed:
			return AgentEvent{}, failure("VERSION_CONFLICT", SwarmReplyClosed)
		}
		// The note keeps the sensitivity of the request: a local request
		// cannot be the cause of a shareable reply.
		noteRequest := uuid.NewSHA1(uuid.MustParse(req.RequestID), []byte("cairn.swarm.reply")).String()
		note, err := s.normalizeCreateRequest(CreateRequest{RequestID: noteRequest, Draft: Draft{
			Kind: "note", ClaimType: "self", Sensitivity: sensitivity, Body: req.Body,
			Scope: Scope{Repo: req.Repo, TaskID: "coordination/swarm/reply/" + req.RequestID, RunID: "*"},
		}})
		if err != nil {
			return AgentEvent{}, err
		}
		noteDigest, err := mutationDigest(noteRequest, note)
		if err != nil {
			return AgentEvent{}, err
		}
		record, err := applyMutationTx(ctx, s, tx, "create", noteRequest, noteDigest, nil, func(tx pgx.Tx) (Record, error) {
			return createRecordTx(ctx, tx, note.Draft)
		})
		if err != nil {
			return AgentEvent{}, err
		}
		eventReq, err := s.normalizePublication(PublishEventRequest{
			RequestID: req.RequestID, Repo: req.Repo, Destination: EventDestination{Type: "agent", Name: publisher},
			Kind: "response", Summary: req.Summary, CausationID: eventID, CorrelationID: correlation,
			Ref: RecordVersionRef{RecordID: record.RecordID, Version: record.Version},
		}, swarmOperatorDestination)
		if err != nil {
			return AgentEvent{}, err
		}
		event, err := s.publishEventInternalTx(ctx, tx, eventReq, swarmOperatorDestination, "", false, eventPublicationChecks{})
		if err != nil {
			return AgentEvent{}, err
		}
		return event, s.bindIssueInstruction(ctx, tx, req, event.EventID)
	}, guard)
	if err != nil {
		return out, s.retainEventAdmissionRefusal(ctx, req.Repo, err)
	}
	return SwarmReplyResult{ResponseEventID: event.EventID, RequestEventID: event.CausationID}, nil
}
