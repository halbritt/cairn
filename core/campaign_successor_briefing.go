package core

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	CampaignSuccessorBriefingMinBudget = 512
	CampaignSuccessorBriefingMaxBudget = 32768
	briefingDefaultBudget              = 8192
	briefingEnvelopeReserve            = 128
	briefingRequestWindow              = 256
	briefingDeliveryWindow             = 16
	briefingReplyWindow                = 16
)

type CampaignSuccessorBriefingRequest struct {
	Repo     string `json:"repo,omitempty"`
	Campaign string `json:"campaign"`
	Budget   int    `json:"budget,omitempty"`
	Cursor   string `json:"cursor,omitempty"`
}

type CampaignSuccessorBriefing struct {
	Schema          string                   `json:"schema"`
	Campaign        string                   `json:"campaign"`
	AsOf            time.Time                `json:"as_of"`
	Coverage        CampaignBriefingCoverage `json:"coverage"`
	Items           []CampaignBriefingItem   `json:"items"`
	Complete        bool                     `json:"complete"`
	NextCursor      string                   `json:"next_cursor,omitempty"`
	MinimumNextPage int                      `json:"minimum_next_page_bytes,omitempty"`
}

type CampaignBriefingCoverage struct {
	Ledger         string `json:"ledger"`
	RequestWindow  int    `json:"recent_requests"`
	LedgerLinks    bool   `json:"ledger_links"`
	DeliveryWindow int    `json:"deliveries_per_request"`
	ReplyWindow    int    `json:"replies_per_delivery"`
}

type CampaignBriefingItem struct {
	ID                 string                   `json:"id"`
	Kind               string                   `json:"kind"`
	Summary            string                   `json:"summary,omitempty"`
	Owner              string                   `json:"owner,omitempty"`
	OwnerHasCustody    *bool                    `json:"owner_has_custody,omitempty"`
	Status             string                   `json:"status,omitempty"`
	Revision           int64                    `json:"revision,omitempty"`
	Source             *RecordVersionRef        `json:"source,omitempty"`
	Result             *RecordVersionRef        `json:"result,omitempty"`
	ResultRole         string                   `json:"result_role,omitempty"`
	EventID            string                   `json:"event_id,omitempty"`
	DeliveryID         string                   `json:"delivery_id,omitempty"`
	DueAt              *time.Time               `json:"due_at,omitempty"`
	ExpiresAt          *time.Time               `json:"expires_at,omitempty"`
	UpdatedAt          time.Time                `json:"updated_at"`
	AgeSeconds         int64                    `json:"age_seconds"`
	ChangedSinceReview *bool                    `json:"changed_since_review,omitempty"`
	Request            *CampaignBriefingRequest `json:"request,omitempty"`
}

type CampaignBriefingRequest struct {
	TaskOutcome         string                     `json:"task_outcome"`
	MissingVisibleReply bool                       `json:"missing_visible_reply"`
	PublishedAt         time.Time                  `json:"published_at"`
	ExpectBy            *time.Time                 `json:"expect_by,omitempty"`
	Deliveries          []CampaignBriefingDelivery `json:"deliveries"`
	DeliveriesMore      bool                       `json:"deliveries_more"`
}

type CampaignBriefingDelivery struct {
	DeliveryID       string            `json:"delivery_id"`
	State            string            `json:"state"`
	CompletedAt      *time.Time        `json:"completed_at,omitempty"`
	CompletionResult *RecordVersionRef `json:"completion_result,omitempty"`
	ReplyID          string            `json:"reply_event_id,omitempty"`
	ReplyAt          *time.Time        `json:"reply_at,omitempty"`
	ReplySource      *RecordVersionRef `json:"reply_source,omitempty"`
}

type briefingRow struct {
	tier int
	item CampaignBriefingItem
}

func (s *Store) CampaignSuccessorBriefing(ctx context.Context, req CampaignSuccessorBriefingRequest, dest Destination) (CampaignSuccessorBriefing, error) {
	var out CampaignSuccessorBriefing
	repo, err := s.editorialScope(req.Repo, req.Campaign, dest)
	if err != nil {
		return out, err
	}
	if req.Campaign == "" {
		return out, failure("INVALID_REQUEST", "campaign required")
	}
	if s.session == nil {
		return out, failure("AUTHORITY_DENIED", "campaign coordinator session required")
	}
	budget := req.Budget
	if budget == 0 {
		budget = briefingDefaultBudget
	}
	if budget < CampaignSuccessorBriefingMinBudget || budget > CampaignSuccessorBriefingMaxBudget {
		return out, failure("INVALID_REQUEST", "briefing budget must be 512..32768 bytes")
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	camp, err := readTeamCampaignTx(ctx, tx, repo, req.Campaign, dest.AllowLocal, false)
	if err != nil {
		return out, err
	}
	if !camp.Active || camp.RootAgent != s.channel.Principal {
		return out, failure("AUTHORITY_DENIED", "current campaign coordinator required")
	}
	if camp.Sensitivity == "local" {
		var visibility string
		if err := tx.QueryRow(ctx, "SELECT visibility FROM cairn.agent_session WHERE agent_id=$1", s.session.Ref.AgentID).Scan(&visibility); err != nil {
			return out, err
		}
		if visibility != "local" {
			return out, failure("DESTINATION_PROHIBITED", "local campaign cannot render to a hosted session")
		}
	}
	out = CampaignSuccessorBriefing{
		Schema: "cairn.campaign-successor-briefing/1", Campaign: camp.Campaign,
		Coverage: CampaignBriefingCoverage{
			Ledger: "active_and_review_delta", RequestWindow: briefingRequestWindow,
			LedgerLinks: true, DeliveryWindow: briefingDeliveryWindow, ReplyWindow: briefingReplyWindow,
		},
	}
	if err := tx.QueryRow(ctx, "SELECT transaction_timestamp()").Scan(&out.AsOf); err != nil {
		return out, err
	}
	out.AsOf = out.AsOf.UTC()
	rows, err := s.successorBriefingRows(ctx, tx, camp, dest, out.AsOf)
	if err != nil {
		return out, err
	}
	return pageCampaignBriefing(out, rows, repo, s.session.Ref, dest, req.Cursor, budget)
}

func (s *Store) successorBriefingRows(ctx context.Context, tx pgx.Tx, camp TeamCampaign, dest Destination, now time.Time) ([]briefingRow, error) {
	items, err := loadCampaignLedgerItemsTx(ctx, tx, camp.Repo, camp.Campaign, dest.AllowLocal)
	if err != nil {
		return nil, err
	}
	var rows []briefingRow
	var reviewTime *time.Time
	var brief RecordVersionRef
	var briefAsOf time.Time
	err = tx.QueryRow(ctx, `SELECT record_id::text,version,as_of FROM cairn.documentarian_current_brief
		WHERE repo=$1 AND campaign=$2 AND (sensitivity='shareable' OR $3)`, camp.Repo, camp.Campaign, dest.AllowLocal).
		Scan(&brief.RecordID, &brief.Version, &briefAsOf)
	if err == nil {
		reviewTime = &briefAsOf
		rows = append(rows, briefingRow{6, CampaignBriefingItem{ID: "brief", Kind: "reviewed_brief", Source: &brief, UpdatedAt: briefAsOf}})
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	events, deliveryEvents, err := s.successorBriefingEvents(ctx, tx, camp, dest, items)
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		status, updated := it.Status, it.UpdatedAt
		active := isActiveLedgerItem(it)
		if it.Kind == "constraint" {
			status = constraintEffectiveStatus(it, now)
			active = status == "active"
			if it.Status == "active" && status == "expired" && it.ExpiresAt.After(updated) {
				updated = *it.ExpiresAt
			}
		}
		changed := briefingChangedSince(reviewTime, updated)
		if !active && (changed == nil || !*changed) {
			continue
		}
		item := CampaignBriefingItem{
			ID: "ledger/" + it.Kind + "/" + it.ItemKey, Kind: it.Kind, Owner: it.Owner, Status: status,
			Summary: it.Summary, Revision: it.Revision, Source: it.Source, Result: it.Result,
			DueAt: it.DueAt, ExpiresAt: it.ExpiresAt, UpdatedAt: updated, ChangedSinceReview: changed,
		}
		// Owner and revision survive expiry. Carry the ledger observation
		// for active assignments without exposing execution or lease details.
		if it.Kind == "assignment" && it.Custody != nil {
			held := !it.Custody.Available
			item.OwnerHasCustody = &held
		}
		if item.Result != nil {
			item.ResultRole = it.ResultRole
		}
		if _, ok := events[it.EventID]; ok {
			item.EventID = it.EventID
		}
		if event, ok := events[deliveryEvents[it.DeliveryID]]; ok {
			visible, err := s.briefingDeliveryVisible(ctx, tx, event, it.DeliveryID)
			if err != nil {
				return nil, err
			}
			if visible {
				item.DeliveryID = it.DeliveryID
			}
		}
		tier := 7
		if active {
			tier = map[string]int{"hold": 0, "decision": 1, "constraint": 2, "blocker": 3, "assignment": 4}[it.Kind]
		}
		rows = append(rows, briefingRow{tier, item})
	}

	handoffs, err := s.briefingHandoffsTx(ctx, tx, camp)
	if err != nil {
		return nil, err
	}

	for _, event := range events {
		if event.Kind != "request" {
			continue
		}
		item, err := s.briefingRequestItem(ctx, tx, event, camp, dest, handoffs)
		if err != nil {
			return nil, err
		}
		item.ChangedSinceReview = briefingChangedSince(reviewTime, item.UpdatedAt)
		if item.Request.MissingVisibleReply {
			rows = append(rows, briefingRow{5, item})
		} else if item.ChangedSinceReview != nil && *item.ChangedSinceReview {
			rows = append(rows, briefingRow{7, item})
		}
	}

	slices.SortFunc(rows, func(a, b briefingRow) int {
		if a.tier != b.tier {
			return a.tier - b.tier
		}
		if order := b.item.UpdatedAt.Compare(a.item.UpdatedAt); order != 0 {
			return order
		}
		return strings.Compare(a.item.ID, b.item.ID)
	})
	return rows, nil
}

func briefingChangedSince(review *time.Time, updated time.Time) *bool {
	if review == nil {
		return nil
	}
	changed := updated.After(*review)
	return &changed
}

func pageCampaignBriefing(out CampaignSuccessorBriefing, rows []briefingRow, repo string, session AgentSessionRef, dest Destination, cursor string, budget int) (CampaignSuccessorBriefing, error) {
	items := make([]CampaignBriefingItem, len(rows))
	for i := range rows {
		items[i] = rows[i].item
	}
	snapshot, err := json.Marshal(struct {
		Repo, Campaign string
		Session        AgentSessionRef
		Destination    Destination
		Items          []CampaignBriefingItem
	}{repo, out.Campaign, session, dest, items})
	if err != nil {
		return out, err
	}
	digest := sha256.Sum256(snapshot)
	prefix := base64.RawURLEncoding.EncodeToString(digest[:16]) + ":"
	offset := 0
	if cursor != "" {
		seal, position, ok := strings.Cut(cursor, ":")
		offset, err = strconv.Atoi(position)
		if !ok || err != nil || offset < 0 || strconv.Itoa(offset) != position {
			return out, failure("INVALID_REQUEST", "invalid briefing cursor")
		}
		if seal+":" != prefix || offset > len(items) {
			return out, failure("STALE_CURSOR", "briefing or its accessible evidence changed; restart without a cursor")
		}
	}
	out.Items = []CampaignBriefingItem{}
	out.Complete = offset == len(items)
	if !out.Complete {
		out.NextCursor = prefix + strconv.Itoa(offset)
	}
	for i := offset; i < len(items); i++ {
		item := items[i]
		item.AgeSeconds = max(0, int64(out.AsOf.Sub(item.UpdatedAt)/time.Second))
		candidate := out
		candidate.Items = append(candidate.Items, item)
		candidate.Complete = i+1 == len(items)
		candidate.NextCursor = ""
		if !candidate.Complete {
			candidate.NextCursor = prefix + strconv.Itoa(i+1)
		}
		encoded, err := json.Marshal(candidate)
		if err != nil {
			return out, err
		}
		if len(encoded)+briefingEnvelopeReserve > budget {
			if len(out.Items) == 0 {
				// An unchanged snapshot can still grow on retry. Size this
				// one-row page with all nine UTC fractional digits and the
				// widest age that time.Time.Sub can produce.
				candidate.AsOf = time.Unix(0, 1).UTC()
				candidate.Items[0].AgeSeconds = math.MaxInt64 / int64(time.Second)
				retry, err := json.Marshal(candidate)
				if err != nil {
					return out, err
				}
				out.MinimumNextPage = len(retry) + briefingEnvelopeReserve
			}
			break
		}
		out = candidate
	}
	return out, nil
}
