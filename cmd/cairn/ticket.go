package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

const ticketHelp = `Cairn campaign tickets

  cairn ticket open --campaign NAME --id ID --summary OUTCOME --acceptance CRITERIA --owner PRINCIPAL
  cairn ticket list --campaign NAME [--all]
  cairn ticket handoff --campaign NAME --id ID --owner PRINCIPAL --expected-revision N
  cairn ticket close --campaign NAME --id ID --expected-revision N --disposition done|dropped|promoted|transferred --resolution TEXT [--result-role deliverable|evidence]

IDs are unique within a campaign. List defaults to open tickets in an active campaign.
` + custodyHelp + `Use --all to include closed tickets and tickets in an inactive campaign.
For done or dropped, provide the result or reason in --resolution. For promoted or transferred, provide the target.
Mutation commands accept --request-id UUID for safe retries.

Connection flags: --profile NAME | --token-file FILE | --operator, --socket PATH, --repo COLLECTION | --collection COLLECTION, --session AGENT_UUID:EXECUTION_UUID | (--agent-id UUID --execution-id UUID)
`

var ticketIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

type campaignTicket struct {
	Custody    *core.CampaignLedgerCustody `json:"custody,omitempty"`
	ID         string                      `json:"id"`
	Owner      string                      `json:"owner"`
	Status     string                      `json:"status"`
	Summary    string                      `json:"summary"`
	Revision   int64                       `json:"revision"`
	Detail     core.CampaignTicketDetail   `json:"detail"`
	Result     *core.RecordVersionRef      `json:"result,omitempty"`
	ResultRole string                      `json:"result_role"`
}

type campaignTicketList struct {
	Schema   string           `json:"schema"`
	Campaign string           `json:"campaign"`
	Tickets  []campaignTicket `json:"tickets"`
}

func ticketCommand(ctx context.Context, args []string, client *localapi.Client, callerSession *core.AgentSessionRef) (any, error) {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return commandHelp(ticketHelp), nil
	}
	subcommand := args[0]
	f := flags("ticket " + subcommand)
	connection := registerLedgerConnectionFlags(f)
	campaign := f.String("campaign", "", "campaign name")
	var id, summary, acceptance, owner, disposition, resolution, requestID, resultRole string
	var expectedRevision int64
	var all bool
	if subcommand != "list" {
		f.StringVar(&id, "id", "", "ticket ID")
		f.StringVar(&requestID, "request-id", "", "stable mutation request UUID")
	}
	switch subcommand {
	case "list":
		f.BoolVar(&all, "all", false, "include closed tickets and tickets in an inactive campaign")
	case "open":
		f.StringVar(&summary, "summary", "", "intended outcome")
		f.StringVar(&acceptance, "acceptance", "", "acceptance criteria")
		f.StringVar(&owner, "owner", "", "owner principal")
	case "handoff":
		f.StringVar(&owner, "owner", "", "next owner principal")
		f.Int64Var(&expectedRevision, "expected-revision", 0, "expected ticket revision")
	case "close":
		f.Int64Var(&expectedRevision, "expected-revision", 0, "expected ticket revision")
		f.StringVar(&disposition, "disposition", "", "done, dropped, promoted, or transferred")
		f.StringVar(&resolution, "resolution", "", "closure evidence, reason, or target")
		f.StringVar(&resultRole, "result-role", "", "result role (deliverable|evidence)")
	default:
		return nil, invalid("unknown ticket subcommand; expected open, list, handoff, or close")
	}
	if err := f.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return commandHelp(ticketHelp), nil
		}
		return nil, invalid(err.Error())
	}
	if f.NArg() != 0 {
		return nil, invalid("ticket " + subcommand + " takes no positional arguments")
	}
	if strings.TrimSpace(*campaign) == "" {
		return nil, invalid("--campaign is required")
	}
	provided := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { provided[fl.Name] = true })
	if subcommand == "list" {
		repo, callOp, err := connection.operation(ctx, "ticket", provided, client, callerSession)
		if err != nil {
			return nil, err
		}
		return listCampaignTickets(repo, *campaign, all, callOp)
	}

	if !ticketIDPattern.MatchString(id) {
		return nil, invalid("--id must be 1..64 ASCII letters, digits or _.-")
	}
	if !provided["request-id"] {
		requestID = uuid.NewString()
	} else if uuid.Validate(requestID) != nil {
		return nil, invalid("--request-id must be a UUID")
	}
	if resultRole != "" && resultRole != "deliverable" && resultRole != "evidence" {
		return nil, invalid("--result-role must be deliverable or evidence")
	}
	req := core.SetCampaignLedgerItemRequest{
		RequestID: requestID, Campaign: *campaign, Kind: "assignment", ItemKey: "ticket/" + id,
		Owner: owner, Summary: summary, ExpectedRevision: expectedRevision, Ticket: true, ResultRole: resultRole,
	}
	if subcommand != "open" && expectedRevision <= 0 {
		return nil, invalid("positive --expected-revision is required")
	}
	if subcommand != "close" && strings.TrimSpace(owner) == "" {
		return nil, invalid("--owner is required")
	}

	var detail core.CampaignTicketDetail
	switch subcommand {
	case "open":
		if strings.TrimSpace(summary) == "" || strings.TrimSpace(acceptance) == "" {
			return nil, invalid("--summary and --acceptance are required")
		}
		req.CreateOnly, req.Status = true, "planned"
		detail.Acceptance = acceptance
	case "close":
		switch disposition {
		case "done":
			req.Status = "completed"
		case "dropped", "promoted", "transferred":
			req.Status = "cancelled"
		default:
			return nil, invalid("--disposition must be done, dropped, promoted, or transferred")
		}
		if strings.TrimSpace(resolution) == "" {
			return nil, invalid("--resolution is required")
		}
		detail.Disposition, detail.Resolution = disposition, resolution
	}
	if subcommand != "handoff" {
		if !utf8.ValidString(acceptance) || !utf8.ValidString(resolution) {
			return nil, invalid("ticket detail must be valid UTF-8")
		}
		encoded, err := json.Marshal(detail)
		if err != nil {
			return nil, err
		}
		value := string(encoded)
		req.Detail = &value
	}
	repo, callOp, err := connection.operation(ctx, "ticket", provided, client, callerSession)
	if err != nil {
		return nil, err
	}
	req.Repo = repo
	return callOp("ledger-item-set", req)
}

func listCampaignTickets(repo, campaign string, all bool, callOp func(string, any) (any, error)) (campaignTicketList, error) {
	out := campaignTicketList{Schema: "cairn.campaign-ticket-list/1", Campaign: campaign, Tickets: []campaignTicket{}}
	response, err := callOp("ledger-get", core.GetCampaignLedgerRequest{Repo: repo, Campaign: campaign, Kind: "assignment", OpLimit: 1})
	if err != nil {
		return out, err
	}
	var snapshot core.CampaignLedgerSnapshot
	switch response := response.(type) {
	case core.CampaignLedgerSnapshot:
		snapshot = response
	case json.RawMessage:
		if err := json.Unmarshal(response, &snapshot); err != nil {
			return out, err
		}
	default:
		return out, fmt.Errorf("unexpected campaign ledger response %T", response)
	}
	if !all && !snapshot.Campaign.Active {
		return out, nil
	}
	for _, item := range snapshot.Assignments {
		if !all && (item.Status == "completed" || item.Status == "cancelled") {
			continue
		}
		detail, ok := item.TicketDetail()
		if !ok {
			continue
		}
		out.Tickets = append(out.Tickets, campaignTicket{
			ID: strings.TrimPrefix(item.ItemKey, "ticket/"), Owner: item.Owner, Custody: item.Custody,
			Status: item.Status, Summary: item.Summary, Revision: item.Revision, Detail: detail, Result: item.Result, ResultRole: item.ResultRole,
		})
	}
	return out, nil
}
