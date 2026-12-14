package main

import (
	"context"
	"errors"
	"flag"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

func ledgerSuccessorBriefingCommand(ctx context.Context, args []string, client *localapi.Client, callerSession *core.AgentSessionRef) (any, error) {
	const command = "ledger successor-briefing"
	f := flags(command)
	connection := registerLedgerConnectionFlags(f)
	campaign := f.String("campaign", "", "campaign name")
	budget := f.Int("budget", 0, "maximum response bytes (512..32768, default 8192)")
	cursor := f.String("cursor", "", "next_cursor from a previous page")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return commandHelp("cairn ledger successor-briefing --campaign NAME --session AGENT_UUID:EXECUTION_UUID [--budget BYTES] [--cursor CURSOR]"), nil
		}
		return nil, invalid(err.Error())
	}
	if f.NArg() != 0 || *campaign == "" || *connection.operatorMode {
		return nil, invalid("successor-briefing requires --campaign and an authenticated coordinator session")
	}
	provided := map[string]bool{}
	f.Visit(func(flag *flag.Flag) { provided[flag.Name] = true })
	repo, call, err := connection.operation(ctx, command, provided, client, callerSession)
	if err != nil {
		return nil, err
	}
	return call("ledger-successor-briefing", core.CampaignSuccessorBriefingRequest{
		Repo: repo, Campaign: *campaign, Budget: *budget, Cursor: *cursor,
	})
}
