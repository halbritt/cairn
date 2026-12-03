package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

const CampaignTicketSchema = "cairn.campaign-ticket/1"

type CampaignTicketDetail struct {
	Schema      string `json:"schema,omitempty"`
	Acceptance  string `json:"acceptance,omitempty"`
	Disposition string `json:"disposition,omitempty"`
	Resolution  string `json:"resolution,omitempty"`
}

func campaignTicketKey(kind, key string) bool {
	id, ok := strings.CutPrefix(key, "ticket/")
	return ok && kind == "assignment" && workstreamNamePattern.MatchString(id)
}

// TicketDetail distinguishes typed tickets from assignments created before the
// ticket interface, including assignments that happen to use the same prefix.
func (it CampaignLedgerItem) TicketDetail() (CampaignTicketDetail, bool) {
	var d CampaignTicketDetail
	if !campaignTicketKey(it.Kind, it.ItemKey) || json.Unmarshal([]byte(it.Detail), &d) != nil {
		return d, false
	}
	return d, d.Schema == CampaignTicketSchema
}

func applyCampaignTicket(req SetCampaignLedgerItemRequest, existing CampaignLedgerItem, existed, journal bool, status, detail string) (string, string, error) {
	d, typed := existing.TicketDetail()
	if !req.Ticket {
		if typed && journal {
			// A delivery completion supplies evidence for review. The holder
			// records the ticket's disposition explicitly after acceptance.
			if !isActiveLedgerItem(existing) {
				status = existing.Status
			} else if status == "completed" || status == "cancelled" {
				status = "review"
			}
			return status, existing.Detail, nil
		}
		if typed {
			return "", "", failure("INVALID_REQUEST", "use a ticket operation to change a campaign ticket")
		}
		proposed := CampaignLedgerItem{Kind: req.Kind, ItemKey: req.ItemKey, Detail: detail}
		if _, tagged := proposed.TicketDetail(); tagged {
			return "", "", failure("INVALID_REQUEST", "use ticket open to create a campaign ticket")
		}
		return status, detail, nil
	}
	if !campaignTicketKey(req.Kind, req.ItemKey) {
		return "", "", failure("INVALID_REQUEST", "ticket needs an assignment key ticket/ID with a 1..64 character campaign-style ID")
	}
	if existed && !typed {
		return "", "", failure("VERSION_CONFLICT", "item key belongs to an ordinary assignment")
	}
	if existed && !isActiveLedgerItem(existing) {
		return "", "", failure("VERSION_CONFLICT", "ticket already has a final disposition")
	}
	if !existed && (!req.CreateOnly || status != "planned") {
		return "", "", failure("INVALID_REQUEST", "open a new ticket with create_only and planned status")
	}
	if existed && (req.ExpectedRevision < 1 || req.Summary != "") {
		return "", "", failure("INVALID_REQUEST", "ticket updates require an expected revision and retain the original outcome")
	}
	var change CampaignTicketDetail
	if req.Detail != nil {
		if err := json.Unmarshal([]byte(*req.Detail), &change); err != nil || (change.Schema != "" && change.Schema != CampaignTicketSchema) {
			return "", "", failure("INVALID_REQUEST", "invalid campaign ticket detail")
		}
	}
	if !existed {
		d.Schema = CampaignTicketSchema
		d.Acceptance = strings.TrimSpace(change.Acceptance)
		if d.Acceptance == "" {
			return "", "", failure("INVALID_REQUEST", "a new ticket requires acceptance criteria")
		}
	} else if change.Acceptance != "" {
		return "", "", failure("INVALID_REQUEST", "ticket updates retain the original acceptance criteria")
	}
	d.Disposition = change.Disposition
	d.Resolution = strings.TrimSpace(change.Resolution)
	switch status {
	case "completed":
		if d.Disposition != "done" || d.Resolution == "" {
			return "", "", failure("INVALID_REQUEST", "a completed ticket requires done and the acceptance result")
		}
	case "cancelled":
		if (d.Disposition != "dropped" && d.Disposition != "transferred" && d.Disposition != "promoted") || d.Resolution == "" {
			return "", "", failure("INVALID_REQUEST", "record dropped and a reason, or promoted/transferred and its destination")
		}
	default:
		if d.Disposition != "" || d.Resolution != "" {
			return "", "", failure("INVALID_REQUEST", "only a closed ticket carries a disposition or resolution")
		}
	}
	encoded, err := json.Marshal(d)
	if err != nil {
		return "", "", err
	}
	// Reserve space at creation so every ticket can later record a disposition.
	if !existed && len(encoded) > MaxCampaignLedgerDetailLen-512 {
		return "", "", failure("BUDGET_REFUSED", "ticket acceptance leaves insufficient space for the resolution")
	}
	if len(encoded) > MaxCampaignLedgerDetailLen {
		return "", "", failure("BUDGET_REFUSED", "combined ticket criteria and resolution exceed the ledger detail limit")
	}
	return status, string(encoded), nil
}

// The caller holds the repository event lock used for ledger changes.
func checkCampaignTicketClosure(ctx context.Context, tx pgx.Tx, repo, campaign string) error {
	rows, err := tx.Query(ctx, `SELECT item_key, detail FROM cairn.campaign_ledger_item
		WHERE repo=$1 AND campaign=$2 AND kind='assignment' AND item_key LIKE 'ticket/%'
		AND status NOT IN ('completed','cancelled') ORDER BY item_key`, repo, campaign)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		it := CampaignLedgerItem{Kind: "assignment"}
		if err := rows.Scan(&it.ItemKey, &it.Detail); err != nil {
			return err
		}
		if _, typed := it.TicketDetail(); typed {
			return failure("VERSION_CONFLICT", fmt.Sprintf("record a final disposition for %s before closing campaign %s", it.ItemKey, campaign))
		}
	}
	return rows.Err()
}
