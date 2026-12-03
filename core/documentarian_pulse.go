package core

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type DocumentarianPulseRequest struct {
	RequestID string `json:"request_id"`
	Repo      string `json:"repo,omitempty"`
	Campaign  string `json:"campaign"`
}

type DocumentarianPulseResult struct {
	State       string     `json:"state"`
	EventID     string     `json:"event_id,omitempty"`
	Pending     int64      `json:"pending"`
	NextCheckAt *time.Time `json:"next_check_at,omitempty"`
}

type documentarianPulseDecision struct {
	DocumentarianPulseResult
	generation     int64
	oldest         int64
	previousSource *RecordVersionRef
}

const documentarianPulseOperation = "documentarian-pulse"

// PulseDocumentarian is called on a watcher tick. Idle and waiting ticks
// leave no records. Publication, fanout, and the campaign's outstanding
// event reference commit together.
func (s *Store) PulseDocumentarian(ctx context.Context, req DocumentarianPulseRequest, dest Destination) (DocumentarianPulseResult, error) {
	var empty DocumentarianPulseResult
	if validID(req.RequestID) != nil || req.Campaign == "" {
		return empty, failure("INVALID_REQUEST", "documentarian pulse requires a request UUID and campaign")
	}
	repo, err := s.editorialScope(req.Repo, req.Campaign, dest)
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	var access editorialAccess
	guard := func(tx pgx.Tx) error {
		var err error
		access, err = s.editorialAccessTx(ctx, tx, repo, req.Campaign, dest)
		if err != nil {
			return err
		}
		if err := s.requireEditor(access); err != nil {
			return err
		}
		if !access.online {
			return failure("STALE_SESSION", "documentarian execution is offline")
		}
		return nil
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(ctx)
	if err = guard(tx); err != nil {
		return empty, err
	}
	// An uncertain publication can be retried even after its delivery has
	// settled or the backlog was cleared. Let mutate validate the digest.
	var replay bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.mutation_request WHERE caller=$1 AND operation=$2 AND request_id=$3)`, s.channel.Principal, documentarianPulseOperation, req.RequestID).Scan(&replay)
	if err != nil {
		return empty, err
	}
	if !replay {
		decision, err := documentarianWakeDue(ctx, tx, access)
		if err != nil || decision.State != "due" {
			return decision.DocumentarianPulseResult, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return empty, err
	}

	return mutate(ctx, s.eventTransaction(repo), documentarianPulseOperation, req.RequestID, req, func(tx pgx.Tx) (DocumentarianPulseResult, error) {
		// Share the campaign claim lock so the check cannot race a new
		// editor batch. Distinct watchdogs serialize only this campaign.
		if err := lock(ctx, tx, "editorial-claim:"+repo+":"+req.Campaign); err != nil {
			return empty, err
		}
		d, err := documentarianWakeDue(ctx, tx, access)
		if err != nil || d.State != "due" {
			return d.DocumentarianPulseResult, err
		}
		source := d.previousSource
		if source == nil {
			body := "Review pending documentarian changes for campaign " + req.Campaign + ". Claim the next batch, apply sourced edits or an explicit no-op, then settle this notice."
			draft := Draft{Body: body, Kind: "note", ClaimType: "self", Sensitivity: access.sensitivity, Scope: Scope{Repo: repo, TaskID: "coordination/documentarian/" + req.Campaign, RunID: "*"}}
			if err := draft.validate(); err != nil {
				return empty, err
			}
			r, err := createRecordTx(ctx, tx, draft)
			if err != nil {
				return empty, err
			}
			source = &RecordVersionRef{r.RecordID, r.Version}
		}
		notice := PublishEventRequest{
			Repo: repo, Kind: "notice", Action: "review", Summary: "Review pending campaign changes", Supersedes: "documentarian/sync/" + req.Campaign,
			// The editorial window has already coalesced these changes. Deliver
			// this due review ahead of a second, generic FYI digest window.
			NoticePolicy: &NoticeWakePolicyRequest{Version: 1, Urgency: "urgent"},
			Destination:  EventDestination{Type: "agent", Name: "role/" + req.Campaign + "/documentarian"}, Ref: *source,
		}
		// Daemon routing is limited to this fixed, role-addressed notice.
		// Normal editorial publication keeps its causal-reply authorization.
		event, err := s.publishDaemonEventTx(ctx, tx, notice, dest, "")
		if err != nil {
			return empty, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO cairn.documentarian_pulse(repo,campaign,event_id,generation,binding_revision,published_at,oldest_change_id,observed_pending)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(repo,campaign) DO UPDATE SET
			event_id=excluded.event_id,generation=excluded.generation,binding_revision=excluded.binding_revision,published_at=excluded.published_at,
			oldest_change_id=excluded.oldest_change_id,observed_pending=excluded.observed_pending`, repo, req.Campaign, event.EventID, d.generation, access.revision, event.CreatedAt, d.oldest, d.Pending)
		if err != nil {
			return empty, err
		}
		d.State, d.EventID = "published", event.EventID
		return d.DocumentarianPulseResult, nil
	}, guard)
}

// Inspect pending entries, rather than filtering on a high-water ID: ID order
// does not prove two concurrent producers committed in that order.
func documentarianWakeDue(ctx context.Context, tx pgx.Tx, a editorialAccess) (documentarianPulseDecision, error) {
	var d documentarianPulseDecision
	var now time.Time
	var first, last, previous, claimExpiry *time.Time
	var oldID string
	var outstanding bool
	var srcID *string
	var srcVersion *int
	err := tx.QueryRow(ctx, `SELECT clock_timestamp(),g.generation,work.n,coalesce(work.id,0),work.first,work.last,claim.expires_at,
		p.published_at,coalesce(p.event_id::text,''),coalesce(del.state IN ('pending','leased'),false),src.record_id::text,src.version
		FROM cairn.retrieval_generation g
		CROSS JOIN LATERAL (SELECT count(*) n,min(id) id,min(created_at) first,max(created_at) last FROM cairn.documentarian_change
			WHERE repo=$1 AND campaign=$2 AND reviewed_at IS NULL) work
		LEFT JOIN LATERAL (SELECT expires_at FROM cairn.documentarian_batch WHERE repo=$1 AND campaign=$2 AND execution_id=$3
			AND binding_revision=$4 AND generation=g.generation AND applied_at IS NULL AND expires_at>clock_timestamp()
			ORDER BY expires_at DESC LIMIT 1) claim ON true
		LEFT JOIN cairn.documentarian_pulse p ON p.repo=$1 AND p.campaign=$2 AND p.generation=g.generation
		LEFT JOIN cairn.agent_delivery del ON del.event_id=p.event_id AND del.consumer=$5
		LEFT JOIN cairn.agent_event e ON e.event_id=p.event_id AND e.sensitivity=$6
		LEFT JOIN LATERAL (SELECT v.record_id,v.version FROM cairn.record_version v JOIN cairn.memory_record m USING(record_id)
			WHERE v.record_id=e.record_id AND v.version=e.version AND v.repo=$1 AND m.sensitivity=$6 AND m.lifecycle='active' AND v.payload_deleted_by IS NULL) src ON true
		WHERE g.singleton`, a.repo, a.campaign, a.execution, a.revision, a.holder, a.sensitivity).Scan(
		&now, &d.generation, &d.Pending, &d.oldest, &first, &last, &claimExpiry, &previous, &oldID, &outstanding, &srcID, &srcVersion)
	if err != nil {
		return d, err
	}
	if srcID != nil {
		d.previousSource = &RecordVersionRef{*srcID, *srcVersion}
	}
	switch {
	case d.Pending == 0:
		d.State = "idle"
	case claimExpiry != nil:
		d.State = "claimed"
		d.NextCheckAt = claimExpiry
	case outstanding && srcID != nil:
		d.State = "outstanding"
		d.EventID = oldID
	default:
		due := last.Add(90 * time.Second)
		if cap := first.Add(5 * time.Minute); cap.Before(due) {
			due = cap
		}
		// A handled/failed notice without a completed batch is recoverable.
		// Allow a fresh attempt after a quiet interval, including after a
		// watcher restart. Pending deliveries use ordinary native retries.
		if previous != nil && previous.Add(90*time.Second).After(due) {
			due = previous.Add(90 * time.Second)
		}
		if now.Before(due) {
			d.State = "waiting"
			d.NextCheckAt = &due
		} else {
			d.State = "due"
		}
	}
	return d, nil
}
