package main

import (
	"context"
	"flag"
	"io"
	"strings"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

// Wire payloads matching Opus CAIRN-1074 (core/campaign_start.go) and Hydrogen
// CAIRN-1075 (core/campaign_launch.go) JSON contracts identically. Replaced with
// direct core.* aliases when 1074/1075 branches integrate.
type cliCampaignStartCreateReq struct {
	RequestID          string                       `json:"request_id"`
	Repo               string                       `json:"repo,omitempty"`
	Campaign           string                       `json:"campaign"`
	Description        string                       `json:"description,omitempty"`
	Sensitivity        string                       `json:"sensitivity,omitempty"`
	Staffing           core.CampaignStaffingRequest `json:"staffing"`
	ExpectedSnapshotID string                       `json:"expected_snapshot_id,omitempty"`
	ReplyTo            string                       `json:"reply_to,omitempty"`
}

type cliCampaignStartDecisionReq struct {
	RequestID string `json:"request_id"`
	Repo      string `json:"repo,omitempty"`
	StartID   string `json:"start_id"`
	Decline   bool   `json:"decline,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type cliCampaignStartGetReq struct {
	Repo      string `json:"repo,omitempty"`
	StartID   string `json:"start_id,omitempty"`
	Campaign  string `json:"campaign,omitempty"`
	Snapshots bool   `json:"snapshots,omitempty"`
}

type cliCampaignStartListReq struct {
	Repo  string `json:"repo,omitempty"`
	Chief string `json:"chief,omitempty"`
	State string `json:"state,omitempty"`
	After int64  `json:"after,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

type cliCampaignStartRetryReq struct {
	RequestID          string                        `json:"request_id"`
	Repo               string                        `json:"repo,omitempty"`
	StartID            string                        `json:"start_id"`
	Roles              []string                      `json:"roles,omitempty"`
	Staffing           *core.CampaignStaffingRequest `json:"staffing,omitempty"`
	ExpectedSnapshotID string                        `json:"expected_snapshot_id,omitempty"`
}

type cliCampaignStartResultReq struct {
	RequestID string                `json:"request_id"`
	Repo      string                `json:"repo,omitempty"`
	StartID   string                `json:"start_id"`
	Outcome   string                `json:"outcome"`
	Result    core.RecordVersionRef `json:"result"`
	Summary   string                `json:"summary,omitempty"`
}

type cliCampaignStartCancelReq struct {
	RequestID string `json:"request_id"`
	Repo      string `json:"repo,omitempty"`
	StartID   string `json:"start_id"`
	Reason    string `json:"reason,omitempty"`
}

type cliCampaignStartReconcileReq struct {
	RequestID string `json:"request_id"`
	Repo      string `json:"repo,omitempty"`
	StartID   string `json:"start_id"`
}

type cliCampaignLauncherQuery struct {
	Repo           string `json:"repo,omitempty"`
	Name           string `json:"name,omitempty"`
	IncludeOffline bool   `json:"include_offline,omitempty"`
	Limit          int    `json:"limit,omitempty"`
}

func campaignStartCreateCommand(ctx context.Context, args []string, input io.Reader, client *localapi.Client, callerSession *core.AgentSessionRef) (any, error) {
	f := flags("campaign start")
	conn := registerLedgerConnectionFlags(f)
	campaign := f.String("campaign", "", "campaign name (1..64 ASCII letters, digits or _.-)")
	project := f.String("project", "", "explicit project name")
	workspace := f.String("workspace", "", "canonical absolute workspace path")
	description := f.String("description", "", "campaign objective/brief text")
	descriptionFile := f.String("description-file", "", "campaign objective/brief file (- for stdin)")
	localOnly := f.Bool("local", false, "mark campaign start sensitivity local")
	shareableFlag := f.Bool("shareable", false, "mark campaign start sensitivity shareable")
	dispatchOn := f.Bool("dispatch", false, "enable optional dispatch role")
	dispatchOff := f.Bool("no-dispatch", false, "disable optional dispatch role")
	overrideFile := f.String("override-file", "", "optional JSON staffing preferences override file (- for stdin)")
	expectedSnap := f.String("expected-snapshot", "", "expected preview snapshot_id SHA-256")
	replyTo := f.String("reply-to", "", "chief agent inbox for causal progress/result notices")
	requestID := f.String("request-id", "", "stable idempotent start UUID (generated when omitted)")
	var roleOverrides []string
	f.Func("role-override", "role override as ROLE=JSON; repeatable", func(v string) error {
		roleOverrides = append(roleOverrides, v)
		return nil
	})
	if err := f.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return commandHelp(campaignHelp), nil
		}
		return nil, invalid(err.Error())
	}
	if f.NArg() > 0 {
		return nil, invalid("unexpected positional arguments")
	}
	provided := map[string]bool{}
	f.Visit(func(opt *flag.Flag) { provided[opt.Name] = true })
	if strings.TrimSpace(*campaign) == "" {
		return nil, invalid("--campaign is required for campaign start")
	}
	if *localOnly && *shareableFlag {
		return nil, invalid("cannot combine --local and --shareable")
	}
	if provided["description"] && provided["description-file"] {
		return nil, invalid("cannot combine --description and --description-file")
	}
	if *descriptionFile == "-" && *overrideFile == "-" {
		return nil, invalid("cannot read both --description-file and --override-file from stdin")
	}
	desc := *description
	if provided["description-file"] {
		var err error
		desc, err = readTeamDescription(*descriptionFile, input)
		if err != nil {
			return nil, err
		}
	}
	sens := ""
	if *localOnly {
		sens = "local"
	} else if *shareableFlag {
		sens = "shareable"
	}
	repo, callOp, err := conn.operation(ctx, "campaign", provided, client, callerSession)
	if err != nil {
		return nil, err
	}
	overrides, err := buildCampaignStaffingOverrides(*overrideFile, roleOverrides, *dispatchOn, *dispatchOff, input)
	if err != nil {
		return nil, err
	}
	return callOp("campaign-start-create", cliCampaignStartCreateReq{
		RequestID:   resolveCampaignRequestID(*requestID),
		Repo:        repo,
		Campaign:    *campaign,
		Description: desc,
		Sensitivity: sens,
		Staffing: core.CampaignStaffingRequest{
			Repo:      repo,
			Project:   *project,
			Workspace: *workspace,
			Overrides: overrides,
		},
		ExpectedSnapshotID: *expectedSnap,
		ReplyTo:            *replyTo,
	})
}

func campaignDecisionCommand(ctx context.Context, decline bool, args []string, client *localapi.Client, callerSession *core.AgentSessionRef) (any, error) {
	verb := "accept"
	if decline {
		verb = "decline"
	}
	f := flags("campaign " + verb)
	conn := registerLedgerConnectionFlags(f)
	startID := f.String("start-id", "", "campaign start UUID")
	reason := f.String("reason", "", "optional acceptance or decline reason")
	requestID := f.String("request-id", "", "stable mutation UUID")
	if err := f.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return commandHelp(campaignHelp), nil
		}
		return nil, invalid(err.Error())
	}
	if f.NArg() > 0 {
		return nil, invalid("unexpected positional arguments")
	}
	if strings.TrimSpace(*startID) == "" {
		return nil, invalid("--start-id is required for campaign " + verb)
	}
	provided := map[string]bool{}
	f.Visit(func(opt *flag.Flag) { provided[opt.Name] = true })
	repo, callOp, err := conn.operation(ctx, "campaign", provided, client, callerSession)
	if err != nil {
		return nil, err
	}
	return callOp("campaign-start-accept", cliCampaignStartDecisionReq{
		RequestID: resolveCampaignRequestID(*requestID),
		Repo:      repo,
		StartID:   *startID,
		Decline:   decline,
		Reason:    *reason,
	})
}

func campaignStatusCommand(ctx context.Context, args []string, client *localapi.Client, callerSession *core.AgentSessionRef) (any, error) {
	f := flags("campaign status")
	conn := registerLedgerConnectionFlags(f)
	startID := f.String("start-id", "", "campaign start UUID")
	campaign := f.String("campaign", "", "campaign name (reads latest start)")
	snapshots := f.Bool("snapshots", false, "include full decision snapshots and inventory")
	if err := f.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return commandHelp(campaignHelp), nil
		}
		return nil, invalid(err.Error())
	}
	if f.NArg() > 0 {
		return nil, invalid("unexpected positional arguments")
	}
	if (strings.TrimSpace(*startID) == "") == (strings.TrimSpace(*campaign) == "") {
		return nil, invalid("campaign status requires exactly one of --start-id or --campaign")
	}
	provided := map[string]bool{}
	f.Visit(func(opt *flag.Flag) { provided[opt.Name] = true })
	repo, callOp, err := conn.operation(ctx, "campaign", provided, client, callerSession)
	if err != nil {
		return nil, err
	}
	return callOp("campaign-start-get", cliCampaignStartGetReq{
		Repo:      repo,
		StartID:   *startID,
		Campaign:  *campaign,
		Snapshots: *snapshots,
	})
}

func campaignListCommand(ctx context.Context, args []string, client *localapi.Client, callerSession *core.AgentSessionRef) (any, error) {
	f := flags("campaign list")
	conn := registerLedgerConnectionFlags(f)
	chief := f.String("chief", "", "filter by chief principal")
	state := f.String("state", "", "filter by state (open or exact start state)")
	after := f.Int64("after", 0, "exclusive ordinal cursor from next_after")
	limit := f.Int("limit", 0, "maximum starts per page (1..100)")
	if err := f.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return commandHelp(campaignHelp), nil
		}
		return nil, invalid(err.Error())
	}
	if f.NArg() > 0 {
		return nil, invalid("unexpected positional arguments")
	}
	provided := map[string]bool{}
	f.Visit(func(opt *flag.Flag) { provided[opt.Name] = true })
	repo, callOp, err := conn.operation(ctx, "campaign", provided, client, callerSession)
	if err != nil {
		return nil, err
	}
	return callOp("campaign-start-list", cliCampaignStartListReq{
		Repo:  repo,
		Chief: *chief,
		State: *state,
		After: *after,
		Limit: *limit,
	})
}

func campaignRetryCommand(ctx context.Context, args []string, input io.Reader, client *localapi.Client, callerSession *core.AgentSessionRef) (any, error) {
	f := flags("campaign retry")
	conn := registerLedgerConnectionFlags(f)
	startID := f.String("start-id", "", "campaign start UUID")
	project := f.String("project", "", "optional updated project")
	workspace := f.String("workspace", "", "optional updated workspace")
	dispatchOn := f.Bool("dispatch", false, "enable optional dispatch role")
	dispatchOff := f.Bool("no-dispatch", false, "disable optional dispatch role")
	overrideFile := f.String("override-file", "", "optional JSON staffing preferences override file (- for stdin)")
	expectedSnap := f.String("expected-snapshot", "", "expected preview snapshot_id SHA-256")
	requestID := f.String("request-id", "", "stable retry mutation UUID")
	var roles, roleOverrides []string
	f.Func("role", "retry only this role; repeatable (omit for all retryable roles)", func(v string) error {
		roles = append(roles, v)
		return nil
	})
	f.Func("role-override", "role override as ROLE=JSON; repeatable", func(v string) error {
		roleOverrides = append(roleOverrides, v)
		return nil
	})
	if err := f.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return commandHelp(campaignHelp), nil
		}
		return nil, invalid(err.Error())
	}
	if f.NArg() > 0 {
		return nil, invalid("unexpected positional arguments")
	}
	if strings.TrimSpace(*startID) == "" {
		return nil, invalid("--start-id is required for campaign retry")
	}
	provided := map[string]bool{}
	f.Visit(func(opt *flag.Flag) { provided[opt.Name] = true })
	repo, callOp, err := conn.operation(ctx, "campaign", provided, client, callerSession)
	if err != nil {
		return nil, err
	}
	var staffing *core.CampaignStaffingRequest
	if provided["project"] || provided["workspace"] || *dispatchOn || *dispatchOff || *overrideFile != "" || len(roleOverrides) > 0 {
		overrides, err := buildCampaignStaffingOverrides(*overrideFile, roleOverrides, *dispatchOn, *dispatchOff, input)
		if err != nil {
			return nil, err
		}
		staffing = &core.CampaignStaffingRequest{
			Repo:      repo,
			Project:   *project,
			Workspace: *workspace,
			Overrides: overrides,
		}
	}
	return callOp("campaign-start-retry", cliCampaignStartRetryReq{
		RequestID:          resolveCampaignRequestID(*requestID),
		Repo:               repo,
		StartID:            *startID,
		Roles:              roles,
		Staffing:           staffing,
		ExpectedSnapshotID: *expectedSnap,
	})
}

func campaignResultCommand(ctx context.Context, args []string, client *localapi.Client, callerSession *core.AgentSessionRef) (any, error) {
	f := flags("campaign result")
	conn := registerLedgerConnectionFlags(f)
	startID := f.String("start-id", "", "campaign start UUID")
	campaign := f.String("campaign", "", "campaign name (read-only lookup)")
	outcome := f.String("outcome", "", "final outcome to report: completed, failed, or abandoned")
	recordID := f.String("record-id", "", "reviewed result note UUID")
	version := f.Int("version", 0, "reviewed result note version")
	summary := f.String("summary", "", "concise single-line result summary (<=280 bytes)")
	requestID := f.String("request-id", "", "stable mutation UUID")
	if err := f.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return commandHelp(campaignHelp), nil
		}
		return nil, invalid(err.Error())
	}
	if f.NArg() > 0 {
		return nil, invalid("unexpected positional arguments")
	}
	provided := map[string]bool{}
	f.Visit(func(opt *flag.Flag) { provided[opt.Name] = true })
	repo, callOp, err := conn.operation(ctx, "campaign", provided, client, callerSession)
	if err != nil {
		return nil, err
	}
	writing := provided["outcome"] || provided["record-id"] || provided["version"] || provided["summary"] || provided["request-id"]
	if !writing {
		if (strings.TrimSpace(*startID) == "") == (strings.TrimSpace(*campaign) == "") {
			return nil, invalid("campaign result read requires exactly one of --start-id or --campaign")
		}
		return callOp("campaign-start-get", cliCampaignStartGetReq{Repo: repo, StartID: *startID, Campaign: *campaign})
	}
	if strings.TrimSpace(*startID) == "" || strings.TrimSpace(*outcome) == "" || strings.TrimSpace(*recordID) == "" || *version < 1 {
		return nil, invalid("reporting campaign result requires --start-id, --outcome, --record-id, and positive --version")
	}
	if provided["campaign"] {
		return nil, invalid("cannot combine --campaign with result reporting flags; use --start-id")
	}
	return callOp("campaign-start-result", cliCampaignStartResultReq{
		RequestID: resolveCampaignRequestID(*requestID),
		Repo:      repo,
		StartID:   *startID,
		Outcome:   *outcome,
		Result:    core.RecordVersionRef{RecordID: *recordID, Version: *version},
		Summary:   *summary,
	})
}

func campaignCancelCommand(ctx context.Context, args []string, client *localapi.Client, callerSession *core.AgentSessionRef) (any, error) {
	f := flags("campaign cancel")
	conn := registerLedgerConnectionFlags(f)
	startID := f.String("start-id", "", "campaign start UUID")
	reason := f.String("reason", "", "optional cancellation reason")
	requestID := f.String("request-id", "", "stable mutation UUID")
	if err := f.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return commandHelp(campaignHelp), nil
		}
		return nil, invalid(err.Error())
	}
	if f.NArg() > 0 {
		return nil, invalid("unexpected positional arguments")
	}
	if strings.TrimSpace(*startID) == "" {
		return nil, invalid("--start-id is required for campaign cancel")
	}
	provided := map[string]bool{}
	f.Visit(func(opt *flag.Flag) { provided[opt.Name] = true })
	repo, callOp, err := conn.operation(ctx, "campaign", provided, client, callerSession)
	if err != nil {
		return nil, err
	}
	return callOp("campaign-start-cancel", cliCampaignStartCancelReq{
		RequestID: resolveCampaignRequestID(*requestID),
		Repo:      repo,
		StartID:   *startID,
		Reason:    *reason,
	})
}

func campaignReconcileCommand(ctx context.Context, args []string, client *localapi.Client, callerSession *core.AgentSessionRef) (any, error) {
	f := flags("campaign reconcile")
	conn := registerLedgerConnectionFlags(f)
	startID := f.String("start-id", "", "campaign start UUID")
	requestID := f.String("request-id", "", "stable mutation UUID")
	if err := f.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return commandHelp(campaignHelp), nil
		}
		return nil, invalid(err.Error())
	}
	if f.NArg() > 0 {
		return nil, invalid("unexpected positional arguments")
	}
	if strings.TrimSpace(*startID) == "" {
		return nil, invalid("--start-id is required for campaign reconcile")
	}
	provided := map[string]bool{}
	f.Visit(func(opt *flag.Flag) { provided[opt.Name] = true })
	repo, callOp, err := conn.operation(ctx, "campaign", provided, client, callerSession)
	if err != nil {
		return nil, err
	}
	return callOp("campaign-start-reconcile", cliCampaignStartReconcileReq{
		RequestID: resolveCampaignRequestID(*requestID),
		Repo:      repo,
		StartID:   *startID,
	})
}

func campaignLaunchersCommand(ctx context.Context, args []string, client *localapi.Client, callerSession *core.AgentSessionRef) (any, error) {
	f := flags("campaign launchers")
	conn := registerLedgerConnectionFlags(f)
	name := f.String("name", "", "optional exact launcher name filter")
	includeOffline := f.Bool("include-offline", false, "include offline or expired launchers")
	limit := f.Int("limit", 0, "maximum launchers to return")
	if err := f.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return commandHelp(campaignHelp), nil
		}
		return nil, invalid(err.Error())
	}
	if f.NArg() > 0 {
		return nil, invalid("unexpected positional arguments")
	}
	provided := map[string]bool{}
	f.Visit(func(opt *flag.Flag) { provided[opt.Name] = true })
	repo, callOp, err := conn.operation(ctx, "campaign", provided, client, callerSession)
	if err != nil {
		return nil, err
	}
	return callOp("campaign-launcher-list", cliCampaignLauncherQuery{
		Repo:           repo,
		Name:           *name,
		IncludeOffline: *includeOffline,
		Limit:          *limit,
	})
}
