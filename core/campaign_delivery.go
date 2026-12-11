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

// CAIRN-1058: per-session campaign delta baselines. The server keeps the last
// delivered ledger revision per item for each session; wakes render only the
// delta against that baseline, own writes are absorbed at write time, and a
// cursor mismatch (execution, database generation or banner epoch) renders
// exactly one full snapshot. Items that do not fit the budget stay owed.

const (
	CampaignDeltaWakeBytes    = 2000
	campaignDeltaClosedWindow = 7 * 24 * time.Hour
	maxCampaignDeltaAckItems  = 1024
	maxCampaignDeltaBudget    = 20000
)

type CampaignLedgerDeltaRequest struct {
	Repo     string           `json:"repo,omitempty"`
	Campaign string           `json:"campaign,omitempty"`
	Session  *AgentSessionRef `json:"session,omitempty"`
	Epoch    int64            `json:"epoch"`
	Budget   int              `json:"budget,omitempty"`
}

type CampaignDeltaAckItem struct {
	Kind     string `json:"kind"`
	ItemKey  string `json:"item_key"`
	Revision int64  `json:"revision"`
	MovedOut bool   `json:"moved_out,omitempty"`
}

type CampaignLedgerDelta struct {
	Repo     string                 `json:"repo"`
	Campaign string                 `json:"campaign"`
	Text     string                 `json:"text"`
	Mode     string                 `json:"mode"`
	Epoch    int64                  `json:"epoch"`
	Ack      []CampaignDeltaAckItem `json:"ack"`
	Owed     int                    `json:"owed"`
}

type AckCampaignLedgerDeltaRequest struct {
	RequestID string                 `json:"request_id"`
	Repo      string                 `json:"repo,omitempty"`
	Campaign  string                 `json:"campaign"`
	Session   *AgentSessionRef       `json:"session,omitempty"`
	Epoch     int64                  `json:"epoch"`
	Items     []CampaignDeltaAckItem `json:"items"`
}

type AckCampaignLedgerDeltaResult struct {
	Repo     string `json:"repo"`
	Campaign string `json:"campaign"`
	Epoch    int64  `json:"epoch"`
	Acked    int    `json:"acked"`
}

// campaignRoleRelevance is the role filter shared by DeriveCampaignAgentSummary
// and the delta renderer: root and observer see everything, a lead sees its
// subtree, a worker sees its own items.
func campaignRoleRelevance(camp TeamCampaign, principal string) (role, lead string, relevant func(CampaignLedgerItem) bool) {
	role = "observer"
	if principal == camp.RootAgent {
		role = "root"
	} else {
		for _, m := range camp.Members {
			if m.Member == principal && m.Active {
				role = m.Role
				lead = m.Lead
				break
			}
		}
	}
	nodes := make(map[string]teamNode, len(camp.Members))
	for _, m := range camp.Members {
		if m.Active {
			nodes[m.Member] = teamNode{lead: m.Lead, role: m.Role}
		}
	}
	relevant = func(it CampaignLedgerItem) bool {
		// Constraints are campaign-wide corrections: every member sees
		// them regardless of the item owner (the campaign root).
		if it.Kind == "constraint" {
			return true
		}
		if role == "root" || role == "observer" {
			return true
		}
		if role == "lead" || role == "dispatch" {
			return isAncestorOrSelf(principal, it.Owner, nodes)
		}
		return it.Owner == principal
	}
	return role, lead, relevant
}

func (s *Store) campaignDeltaSession(reqSession *AgentSessionRef) (AgentSessionRef, error) {
	var empty AgentSessionRef
	if s.session == nil {
		return empty, failure("INVALID_REQUEST", "campaign delta requires a bound session")
	}
	if reqSession != nil && *reqSession != s.session.Ref {
		return empty, failure("INVALID_REQUEST", "conflicting session identity")
	}
	return s.session.Ref, nil
}

// resolveCampaignDeltaScopeTx validates membership and sensitivity for a delta
// or ack against one campaign, resolving an empty campaign from the caller's
// single active membership.
func (s *Store) resolveCampaignDeltaScopeTx(ctx context.Context, tx pgx.Tx, repo, campaign string, ref AgentSessionRef, dest Destination) (TeamCampaign, error) {
	principal := s.channel.Principal
	if campaign == "" {
		err := tx.QueryRow(ctx, `SELECT c.campaign FROM cairn.agent_team_campaign c
			WHERE c.repo=$1 AND c.active AND (c.sensitivity='shareable' OR $3)
			AND (c.root_agent=$2 OR EXISTS(SELECT 1 FROM cairn.agent_team_member m WHERE m.repo=c.repo AND m.campaign=c.campaign AND m.member=$2 AND m.active))
			ORDER BY c.campaign LIMIT 1`, repo, principal, dest.AllowLocal).Scan(&campaign)
		if errors.Is(err, pgx.ErrNoRows) {
			return TeamCampaign{}, failure("NOT_FOUND", "no active campaign for this session")
		}
		if err != nil {
			return TeamCampaign{}, err
		}
	}
	camp, err := readTeamCampaignTx(ctx, tx, repo, campaign, dest.AllowLocal, true)
	if err != nil {
		return camp, err
	}
	if !camp.Active {
		return camp, failure("INVALID_REQUEST", "campaign is not active")
	}
	enrolled := principal == camp.RootAgent
	for _, m := range camp.Members {
		if m.Active && m.Member == principal {
			enrolled = true
			break
		}
	}
	if !enrolled {
		return camp, failure("AUTHORITY_DENIED", "session is not an active member of this campaign")
	}
	if camp.Sensitivity == "local" {
		var visibility string
		if err := tx.QueryRow(ctx, `SELECT visibility FROM cairn.agent_session WHERE agent_id=$1`, ref.AgentID).Scan(&visibility); err != nil {
			return camp, err
		}
		if visibility != "local" {
			return camp, failure("DESTINATION_PROHIBITED", "local campaign items cannot render to a shareable session")
		}
	}
	return camp, nil
}

func campaignDeltaTier(it CampaignLedgerItem) int {
	if !isActiveLedgerItem(it) {
		return 4
	}
	switch it.Kind {
	case "constraint":
		// Real constraints take the tier holds placeholdered before
		// CAIRN-1056, ahead of assignments and behind blockers/decisions.
		return 2
	case "blocker":
		return 0
	case "decision":
		return 1
	case "hold":
		return 2
	default:
		return 3
	}
}

// CampaignLedgerDelta is a pure read: it renders what this session is owed and
// returns the ack set for exactly the lines included. The baseline advances
// only through AckCampaignLedgerDelta, which callers invoke after the text is
// confirmed present in the recipient's history.
func (s *Store) CampaignLedgerDelta(ctx context.Context, req CampaignLedgerDeltaRequest, dest Destination) (CampaignLedgerDelta, error) {
	out := CampaignLedgerDelta{Mode: "delta", Epoch: req.Epoch, Ack: []CampaignDeltaAckItem{}}
	if err := validEventDestination(dest); err != nil {
		return out, err
	}
	if s.session != nil && s.session.Destination != dest {
		return out, failure("DESTINATION_PROHIBITED", "session destination differs")
	}
	if req.Epoch < 0 {
		return out, failure("INVALID_REQUEST", "epoch must be nonnegative")
	}
	budget := req.Budget
	if budget == 0 {
		budget = CampaignDeltaWakeBytes
	}
	if budget < 1 || budget > maxCampaignDeltaBudget {
		return out, failure("INVALID_REQUEST", "budget out of range")
	}
	ref, err := s.campaignDeltaSession(req.Session)
	if err != nil {
		return out, err
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return out, err
	}
	if req.Campaign != "" && !workstreamNamePattern.MatchString(req.Campaign) {
		return out, failure("INVALID_REQUEST", "invalid campaign")
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	camp, err := s.resolveCampaignDeltaScopeTx(ctx, tx, repo, req.Campaign, ref, dest)
	if err != nil {
		return out, err
	}
	out.Repo, out.Campaign = repo, camp.Campaign
	generation, err := retrievalGeneration(ctx, tx)
	if err != nil {
		return out, err
	}
	var curExec string
	var curGen, curEpoch int64
	full := false
	err = tx.QueryRow(ctx, `SELECT execution_id::text, database_generation, epoch FROM cairn.campaign_delivery_cursor WHERE agent_id=$1 AND repo=$2 AND campaign=$3`,
		ref.AgentID, repo, camp.Campaign).Scan(&curExec, &curGen, &curEpoch)
	if errors.Is(err, pgx.ErrNoRows) {
		full = true
	} else if err != nil {
		return out, err
	} else if curExec != ref.ExecutionID || curGen != generation || curEpoch != req.Epoch {
		full = true
	}
	delivered := map[string]int64{}
	if !full {
		rows, err := tx.Query(ctx, `SELECT kind, item_key, delivered_revision FROM cairn.campaign_delivery_baseline WHERE agent_id=$1 AND repo=$2 AND campaign=$3`,
			ref.AgentID, repo, camp.Campaign)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var kind, key string
			var rev int64
			if err := rows.Scan(&kind, &key, &rev); err != nil {
				rows.Close()
				return out, err
			}
			delivered[kind+"\x00"+key] = rev
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return out, err
		}
	}
	items, err := loadCampaignLedgerItemsTx(ctx, tx, repo, camp.Campaign, dest.AllowLocal)
	if err != nil {
		return out, err
	}
	_, _, relevant := campaignRoleRelevance(camp, s.channel.Principal)
	now := time.Now()
	var candidates, omittedClosed []CampaignLedgerItem
	outOfView := map[string]bool{}
	for _, it := range items {
		if !relevant(it) {
			// An item this session already holds that has since moved out of
			// its view (reassigned, re-parented) is owed exactly once, so the
			// previous owner learns it no longer has it. The ack then drops
			// the item from the baseline instead of advancing it.
			if _, held := delivered[it.Kind+"\x00"+it.ItemKey]; !full && held {
				candidates = append(candidates, it)
				outOfView[it.Kind+"\x00"+it.ItemKey] = true
			}
			continue
		}
		if full {
			if isActiveLedgerItem(it) || now.Sub(it.UpdatedAt) <= campaignDeltaClosedWindow {
				candidates = append(candidates, it)
			} else {
				omittedClosed = append(omittedClosed, it)
			}
			continue
		}
		if it.Revision > delivered[it.Kind+"\x00"+it.ItemKey] {
			candidates = append(candidates, it)
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		ti, tj := campaignDeltaTier(candidates[i]), campaignDeltaTier(candidates[j])
		if ti != tj {
			return ti < tj
		}
		if candidates[i].Kind != candidates[j].Kind {
			return candidates[i].Kind < candidates[j].Kind
		}
		return candidates[i].ItemKey < candidates[j].ItemKey
	})
	if full {
		out.Mode = "full"
	}
	header := "\nCairn campaign " + camp.Campaign + " ledger (updates)\n"
	if full {
		header = "\nCairn campaign " + camp.Campaign + " ledger (full snapshot)\n"
	}
	// Reserve room for the explicit owed line whenever the whole candidate
	// set cannot fit, so over-budget items are reported, never silent.
	lines := make([]string, len(candidates))
	total := len(header)
	for i, it := range candidates {
		lines[i] = fmt.Sprintf("%s:%s (%s->%s) %s\n", it.Kind, it.ItemKey, it.Owner, it.Status, it.Summary)
		if outOfView[it.Kind+"\x00"+it.ItemKey] {
			lines[i] = fmt.Sprintf("%s:%s (%s->%s) %s [moved out of your view]\n", it.Kind, it.ItemKey, it.Owner, it.Status, it.Summary)
		}
		total += len(lines[i])
	}
	limit := budget
	if total > budget {
		reserve := len(fmt.Sprintf("%d more owed — cairn ledger get --campaign %s\n", len(candidates)+len(omittedClosed), camp.Campaign))
		if limit = budget - reserve; limit < len(header) {
			limit = len(header)
		}
	}
	var buf strings.Builder
	owed := 0
	for i, it := range candidates {
		line := lines[i]
		need := len(line)
		if buf.Len() == 0 {
			need += len(header)
		}
		if buf.Len()+need > limit {
			owed++
			continue
		}
		if buf.Len() == 0 {
			buf.WriteString(header)
		}
		buf.WriteString(line)
		out.Ack = append(out.Ack, CampaignDeltaAckItem{
			Kind: it.Kind, ItemKey: it.ItemKey, Revision: it.Revision,
			MovedOut: outOfView[it.Kind+"\x00"+it.ItemKey],
		})
	}
	if len(omittedClosed) > 0 {
		line := fmt.Sprintf("%d closed items omitted — cairn ledger get --campaign %s\n", len(omittedClosed), camp.Campaign)
		need := len(line)
		if buf.Len() == 0 {
			need += len(header)
		}
		if buf.Len()+need <= limit {
			if buf.Len() == 0 {
				buf.WriteString(header)
			}
			buf.WriteString(line)
			for _, it := range omittedClosed {
				out.Ack = append(out.Ack, CampaignDeltaAckItem{Kind: it.Kind, ItemKey: it.ItemKey, Revision: it.Revision})
			}
		} else {
			owed += len(omittedClosed)
		}
	}
	if owed > 0 {
		line := fmt.Sprintf("%d more owed — cairn ledger get --campaign %s\n", owed, camp.Campaign)
		if buf.Len() == 0 && len(header)+len(line) <= budget {
			buf.WriteString(header)
		}
		if buf.Len()+len(line) <= budget {
			buf.WriteString(line)
		}
	}
	out.Owed = owed
	out.Text = buf.String()
	return out, tx.Commit(ctx)
}

func (s *Store) AckCampaignLedgerDelta(ctx context.Context, req AckCampaignLedgerDeltaRequest, dest Destination) (AckCampaignLedgerDeltaResult, error) {
	var empty AckCampaignLedgerDeltaResult
	if err := validEventDestination(dest); err != nil {
		return empty, err
	}
	if s.session != nil && s.session.Destination != dest {
		return empty, failure("DESTINATION_PROHIBITED", "session destination differs")
	}
	if validID(req.RequestID) != nil {
		return empty, failure("INVALID_REQUEST", "stable request UUID required")
	}
	if req.Epoch < 0 {
		return empty, failure("INVALID_REQUEST", "epoch must be nonnegative")
	}
	if len(req.Items) > maxCampaignDeltaAckItems {
		return empty, failure("BUDGET_REFUSED", "too many ack items")
	}
	for _, it := range req.Items {
		if !validLedgerKind(it.Kind) {
			return empty, failure("INVALID_REQUEST", "invalid ack item kind")
		}
		if !noticeSupersedesKey.MatchString(it.ItemKey) || it.Revision < 1 {
			return empty, failure("INVALID_REQUEST", "invalid ack item")
		}
	}
	ref, err := s.campaignDeltaSession(req.Session)
	if err != nil {
		return empty, err
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	if !workstreamNamePattern.MatchString(req.Campaign) {
		return empty, failure("INVALID_REQUEST", "invalid campaign")
	}
	input := struct {
		AckCampaignLedgerDeltaRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	return mutate(ctx, s.eventTransaction(repo), "ledger-delta-ack", req.RequestID, input, func(tx pgx.Tx) (AckCampaignLedgerDeltaResult, error) {
		camp, err := s.resolveCampaignDeltaScopeTx(ctx, tx, repo, req.Campaign, ref, dest)
		if err != nil {
			return empty, err
		}
		generation, err := retrievalGeneration(ctx, tx)
		if err != nil {
			return empty, err
		}
		var curExec string
		var curGen, curEpoch int64
		err = tx.QueryRow(ctx, `SELECT execution_id::text, database_generation, epoch FROM cairn.campaign_delivery_cursor WHERE agent_id=$1 AND repo=$2 AND campaign=$3 FOR UPDATE`,
			ref.AgentID, repo, camp.Campaign).Scan(&curExec, &curGen, &curEpoch)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if _, err := tx.Exec(ctx, `INSERT INTO cairn.campaign_delivery_cursor(agent_id, repo, campaign, execution_id, database_generation, epoch) VALUES($1,$2,$3,$4,$5,$6)`,
				ref.AgentID, repo, camp.Campaign, ref.ExecutionID, generation, req.Epoch); err != nil {
				return empty, err
			}
		case err != nil:
			return empty, err
		case curExec == ref.ExecutionID && curGen == generation && req.Epoch < curEpoch:
			// A delayed ack from before compaction cannot reset a newer cursor.
			return AckCampaignLedgerDeltaResult{Repo: repo, Campaign: camp.Campaign, Epoch: req.Epoch}, nil
		case curExec != ref.ExecutionID || curGen != generation || curEpoch != req.Epoch:
			if _, err := tx.Exec(ctx, `DELETE FROM cairn.campaign_delivery_baseline WHERE agent_id=$1 AND repo=$2 AND campaign=$3`,
				ref.AgentID, repo, camp.Campaign); err != nil {
				return empty, err
			}
			if _, err := tx.Exec(ctx, `UPDATE cairn.campaign_delivery_cursor SET execution_id=$4, database_generation=$5, epoch=$6, updated_at=clock_timestamp() WHERE agent_id=$1 AND repo=$2 AND campaign=$3`,
				ref.AgentID, repo, camp.Campaign, ref.ExecutionID, generation, req.Epoch); err != nil {
				return empty, err
			}
		default:
			if _, err := tx.Exec(ctx, `UPDATE cairn.campaign_delivery_cursor SET updated_at=clock_timestamp() WHERE agent_id=$1 AND repo=$2 AND campaign=$3`,
				ref.AgentID, repo, camp.Campaign); err != nil {
				return empty, err
			}
		}
		_, _, relevant := campaignRoleRelevance(camp, s.channel.Principal)
		for _, it := range req.Items {
			var owner string
			var current int64
			err := tx.QueryRow(ctx, `SELECT owner, revision FROM cairn.campaign_ledger_item WHERE repo=$1 AND campaign=$2 AND kind=$3 AND item_key=$4`,
				repo, camp.Campaign, it.Kind, it.ItemKey).Scan(&owner, &current)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return empty, err
			}
			revision := min(it.Revision, current)
			if it.MovedOut {
				// Only an ack of a rendered move clears the baseline. A
				// regular ack can arrive after the item leaves this view.
				if _, err := tx.Exec(ctx, `DELETE FROM cairn.campaign_delivery_baseline
					WHERE agent_id=$1 AND repo=$2 AND campaign=$3 AND kind=$4 AND item_key=$5
					AND delivered_revision<=$6`, ref.AgentID, repo, camp.Campaign, it.Kind, it.ItemKey, revision); err != nil {
					return empty, err
				}
				continue
			}
			// A late or caller-supplied ack cannot establish prior visibility
			// for an item outside this session's current view.
			if !relevant(CampaignLedgerItem{Kind: it.Kind, ItemKey: it.ItemKey, Owner: owner}) {
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO cairn.campaign_delivery_baseline(agent_id, repo, campaign, kind, item_key, delivered_revision, absorbed)
				VALUES($1,$2,$3,$4,$5,$6,false)
				ON CONFLICT(agent_id, repo, campaign, kind, item_key)
				DO UPDATE SET delivered_revision=GREATEST(cairn.campaign_delivery_baseline.delivered_revision, EXCLUDED.delivered_revision)`,
				ref.AgentID, repo, camp.Campaign, it.Kind, it.ItemKey, revision); err != nil {
				return empty, err
			}
		}
		return AckCampaignLedgerDeltaResult{Repo: repo, Campaign: camp.Campaign, Epoch: req.Epoch, Acked: len(req.Items)}, nil
	})
}

// absorbOwnCampaignLedgerWriteTx records the writer's own new revision in its
// delivery baseline so it never returns as news. An update is absorbed only
// when the writer already held the previous revision: an unseen external edit
// followed by an own partial write stays owed.
func (s *Store) absorbOwnCampaignLedgerWriteTx(ctx context.Context, tx pgx.Tx, item CampaignLedgerItem, existed bool) error {
	if s.session == nil {
		return nil
	}
	agentID := s.session.Ref.AgentID
	if !existed {
		_, err := tx.Exec(ctx, `INSERT INTO cairn.campaign_delivery_baseline(agent_id, repo, campaign, kind, item_key, delivered_revision, absorbed)
			SELECT $1,$2,$3,$4,$5,$6,true FROM cairn.campaign_delivery_cursor
			WHERE agent_id=$1 AND repo=$2 AND campaign=$3
			ON CONFLICT(agent_id, repo, campaign, kind, item_key)
			DO UPDATE SET delivered_revision=GREATEST(cairn.campaign_delivery_baseline.delivered_revision, EXCLUDED.delivered_revision), absorbed=true`,
			agentID, item.Repo, item.Campaign, item.Kind, item.ItemKey, item.Revision)
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE cairn.campaign_delivery_baseline SET delivered_revision=$6, absorbed=true
		WHERE agent_id=$1 AND repo=$2 AND campaign=$3 AND kind=$4 AND item_key=$5 AND delivered_revision=$6-1`,
		agentID, item.Repo, item.Campaign, item.Kind, item.ItemKey, item.Revision)
	return err
}

func deleteCampaignDeliveryCursorTx(ctx context.Context, tx pgx.Tx, agentID, repo, campaign string) error {
	if validID(agentID) != nil {
		return nil
	}
	_, err := tx.Exec(ctx, `DELETE FROM cairn.campaign_delivery_cursor WHERE agent_id=$1 AND repo=$2 AND campaign=$3`, agentID, repo, campaign)
	return err
}
