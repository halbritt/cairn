package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

const campaignHelp = `Cairn campaign staffing and durable lifecycle (authenticated API or --operator)

Subcommands:
  cairn campaign config get [--project NAME] [--revision N] [--effective]
  cairn campaign config set --operator [--project NAME] (--file PATH | --stdin) [--expected-revision N] [--request-id UUID]
  cairn campaign preview [--project NAME] [--workspace PATH] [--start-id UUID] [--role ROLE]... [--dispatch | --no-dispatch] [--override-file PATH] [--role-override ROLE=JSON]...
  cairn campaign start --campaign NAME [--project NAME] [--workspace PATH] [--description TEXT | --description-file PATH] [--dispatch | --no-dispatch] [--override-file PATH] [--role-override ROLE=JSON]... [--expected-snapshot ID] [--reply-to PRINCIPAL] [--request-id UUID]
  cairn campaign accept --start-id UUID [--reason TEXT] [--request-id UUID]
  cairn campaign decline --start-id UUID [--reason TEXT] [--request-id UUID]
  cairn campaign status (--start-id UUID | --campaign NAME) [--snapshots]
  cairn campaign list [--chief PRINCIPAL] [--state open|awaiting_lead|lead_unavailable|enrolling|ready|partial|cancelled|completed] [--after ORDINAL] [--limit N]
  cairn campaign retry --start-id UUID [--role ROLE]... [--project NAME] [--workspace PATH] [--dispatch | --no-dispatch] [--override-file PATH] [--role-override ROLE=JSON]... [--expected-snapshot ID] [--request-id UUID]
  cairn campaign result --start-id UUID --outcome completed|failed|abandoned --record-id UUID --version N [--summary TEXT] [--request-id UUID]
  cairn campaign result (--start-id UUID | --campaign NAME)  (read-only: inspect start & reviewed result)
  cairn campaign cancel --start-id UUID [--reason TEXT] [--request-id UUID]
  cairn campaign reconcile --start-id UUID [--request-id UUID]
  cairn campaign launchers [--name NAME] [--include-offline] [--limit N]

Preferences JSON schema:
  {"dispatch": false, "require_cross_model_review": true, "roles": {"lead": {"required_capabilities": [...], "required_harness": "...", "required_model": "...", "allowed_routes": [...], "preferred_harnesses": [...], "preferred_models": [...], "preferred_routes": [...]}}}
Fixed roles: lead, builder, reviewer, documentarian (plus optional dispatch).
Preference layers merge in order: built-in < collection < project < request override.
Any layer can require cross-model review. A narrower layer cannot turn that requirement off.
Preferences choose among host-authorized capacity and cannot unlock forbidden routes.

For a new start, use the same sensitivity in preview and start. Retry previews use the saved start sensitivity.

Common flags: --profile NAME | --token-file FILE | --operator, --socket PATH, --repo COLLECTION | --collection COLLECTION, --session AGENT_UUID:EXECUTION_UUID | (--agent-id UUID --execution-id UUID)
`

func campaignCommand(ctx context.Context, args []string, input io.Reader, client *localapi.Client, callerSession *core.AgentSessionRef) (any, error) {
	if len(args) == 0 || isHelpFlag(args[0]) || args[0] == "help" {
		return commandHelp(campaignHelp), nil
	}
	switch args[0] {
	case "config":
		return campaignConfigCommand(ctx, args[1:], input, client, callerSession)
	case "preview":
		return campaignPreviewCommand(ctx, args[1:], input, client, callerSession)
	case "start":
		return campaignStartCreateCommand(ctx, args[1:], input, client, callerSession)
	case "accept":
		return campaignDecisionCommand(ctx, false, args[1:], client, callerSession)
	case "decline":
		return campaignDecisionCommand(ctx, true, args[1:], client, callerSession)
	case "status":
		return campaignStatusCommand(ctx, args[1:], client, callerSession)
	case "list":
		return campaignListCommand(ctx, args[1:], client, callerSession)
	case "retry":
		return campaignRetryCommand(ctx, args[1:], input, client, callerSession)
	case "result":
		return campaignResultCommand(ctx, args[1:], client, callerSession)
	case "cancel":
		return campaignCancelCommand(ctx, args[1:], client, callerSession)
	case "reconcile":
		return campaignReconcileCommand(ctx, args[1:], client, callerSession)
	case "launchers":
		return campaignLaunchersCommand(ctx, args[1:], client, callerSession)
	default:
		return nil, invalid("unknown campaign subcommand; expected config, preview, start, accept, decline, status, list, retry, result, cancel, reconcile, or launchers")
	}
}

func campaignConfigCommand(ctx context.Context, args []string, input io.Reader, client *localapi.Client, callerSession *core.AgentSessionRef) (any, error) {
	if len(args) == 0 || isHelpFlag(args[0]) || args[0] == "help" {
		return commandHelp(campaignHelp), nil
	}
	sub := args[0]
	if sub != "get" && sub != "set" {
		return nil, invalid("unknown campaign config subcommand; expected get or set")
	}
	f := flags("campaign config " + sub)
	conn := registerLedgerConnectionFlags(f)
	project := f.String("project", "", "optional explicit project name (omit for collection level)")
	revision := f.Int64("revision", 0, "optional profile revision to read (0 selects latest)")
	effective := f.Bool("effective", false, "include effective merged preferences")
	filePath := f.String("file", "", "JSON preferences file (- for stdin)")
	stdin := f.Bool("stdin", false, "read JSON preferences from stdin")
	expectedRev := f.Int64("expected-revision", 0, "expected current profile revision (0 to create)")
	requestID := f.String("request-id", "", "stable mutation UUID (generated when omitted)")

	if err := f.Parse(args[1:]); err != nil {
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
	allowed := map[string]bool{"project": true, "revision": true, "effective": true}
	if sub == "set" {
		allowed = map[string]bool{"project": true, "file": true, "stdin": true, "expected-revision": true, "request-id": true}
	}
	for name := range provided {
		if !isLedgerConnectionFlag(name) && !allowed[name] {
			return nil, invalid(fmt.Sprintf("--%s is not valid for campaign config %s", name, sub))
		}
	}
	if sub == "set" && !*conn.operatorMode {
		return nil, &core.Error{Code: "AUTHORITY_DENIED", Message: "campaign config set requires --operator; agent/API profiles cannot mutate collection or project staffing profiles"}
	}
	repo, callOp, err := conn.operation(ctx, "campaign", provided, client, callerSession)
	if err != nil {
		return nil, err
	}
	if sub == "get" {
		return callOp("campaign-staffing-get", core.CampaignStaffingProfileQuery{
			Repo:             repo,
			Project:          *project,
			Revision:         *revision,
			IncludeEffective: *effective,
		})
	}
	if provided["file"] && *stdin {
		return nil, invalid("cannot combine --file and --stdin")
	}
	if !provided["file"] && !*stdin {
		return nil, invalid("campaign config set requires --file PATH or --stdin")
	}
	src := *filePath
	if *stdin {
		src = "-"
	}
	prefs, err := readCampaignStaffingPreferences(src, input)
	if err != nil {
		return nil, err
	}
	return callOp("campaign-staffing-set", core.SetCampaignStaffingProfileRequest{
		RequestID:        resolveCampaignRequestID(*requestID),
		Repo:             repo,
		Project:          *project,
		ExpectedRevision: *expectedRev,
		Preferences:      prefs,
	})
}

func campaignPreviewCommand(ctx context.Context, args []string, input io.Reader, client *localapi.Client, callerSession *core.AgentSessionRef) (any, error) {
	f := flags("campaign preview")
	conn := registerLedgerConnectionFlags(f)
	project := f.String("project", "", "optional explicit project name")
	workspace := f.String("workspace", "", "optional canonical absolute workspace path")
	localOnly := f.Bool("local", false, "compatibility flag, content is shared within its authorized scope")
	shareable := f.Bool("shareable", false, "compatibility flag, content is shared within its authorized scope")
	startID := f.String("start-id", "", "optional open start UUID to preview a retry")
	dispatchOn := f.Bool("dispatch", false, "enable optional dispatch role for this preview")
	dispatchOff := f.Bool("no-dispatch", false, "disable optional dispatch role for this preview")
	overrideFile := f.String("override-file", "", "optional JSON staffing preferences override file (- for stdin)")
	var roles []string
	f.Func("role", "role to preview for retry (requires --start-id); repeatable", func(v string) error {
		roles = append(roles, v)
		return nil
	})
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
	sensitivity, err := campaignSensitivity(*localOnly, *shareable)
	if err != nil {
		return nil, err
	}
	provided := map[string]bool{}
	f.Visit(func(opt *flag.Flag) { provided[opt.Name] = true })
	repo, callOp, err := conn.operation(ctx, "campaign", provided, client, callerSession)
	if err != nil {
		return nil, err
	}
	overrides, err := buildCampaignStaffingOverrides(*overrideFile, roleOverrides, *dispatchOn, *dispatchOff, input)
	if err != nil {
		return nil, err
	}
	return callOp("campaign-start-preview", core.CampaignStartPreviewInput{
		Repo:        repo,
		Project:     *project,
		Workspace:   *workspace,
		Sensitivity: sensitivity,
		Overrides:   overrides,
		StartID:     *startID,
		Roles:       roles,
	})
}

func campaignSensitivity(localOnly, shareable bool) (string, error) {
	switch {
	case localOnly && shareable:
		return "", invalid("cannot combine --local and --shareable")
	case localOnly:
		return "local", nil
	case shareable:
		return "shareable", nil
	default:
		return "", nil
	}
}

func resolveCampaignRequestID(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" {
		return uuid.NewString()
	}
	return id
}

func readCampaignStaffingPreferences(path string, input io.Reader) (core.CampaignStaffingPreferences, error) {
	var empty core.CampaignStaffingPreferences
	if strings.TrimSpace(path) == "" {
		return empty, invalid("empty preferences file path")
	}
	reader := input
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return empty, invalid(fmt.Sprintf("open preferences file: %v", err))
		}
		defer file.Close()
		reader = file
	}
	raw, err := io.ReadAll(io.LimitReader(reader, localapi.DefaultRequestBodyLimit+1))
	if err != nil {
		return empty, invalid(fmt.Sprintf("read preferences: %v", err))
	}
	if int64(len(raw)) > localapi.DefaultRequestBodyLimit {
		return empty, invalid("preferences payload exceeds limit")
	}
	var prefs core.CampaignStaffingPreferences
	if err := localapi.DecodeRequest(raw, &prefs); err != nil {
		return empty, err
	}
	return prefs, nil
}

func buildCampaignStaffingOverrides(overrideFile string, roleOverrides []string, dispatchOn, dispatchOff bool, input io.Reader) (core.CampaignStaffingPreferences, error) {
	var overrides core.CampaignStaffingPreferences
	if dispatchOn && dispatchOff {
		return overrides, invalid("cannot combine --dispatch and --no-dispatch")
	}
	if overrideFile != "" {
		var err error
		overrides, err = readCampaignStaffingPreferences(overrideFile, input)
		if err != nil {
			return overrides, err
		}
	}
	if dispatchOn {
		v := true
		overrides.Dispatch = &v
	} else if dispatchOff {
		v := false
		overrides.Dispatch = &v
	}
	for _, spec := range roleOverrides {
		role, rawJSON, ok := strings.Cut(spec, "=")
		role = strings.TrimSpace(role)
		if !ok || role == "" || strings.TrimSpace(rawJSON) == "" {
			return overrides, invalid("--role-override must be ROLE=JSON")
		}
		var rp core.CampaignStaffingRolePreferences
		if err := localapi.DecodeRequest([]byte(rawJSON), &rp); err != nil {
			return overrides, invalid(fmt.Sprintf("invalid --role-override for %s: %v", role, err))
		}
		if overrides.Roles == nil {
			overrides.Roles = map[string]core.CampaignStaffingRolePreferences{}
		}
		overrides.Roles[role] = rp
	}
	return overrides, nil
}
