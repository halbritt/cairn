package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"regexp"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/buildinfo"
	"github.com/halbritt/cairn/localapi"
)

type agentSubcommandSpec struct {
	Name          string
	Operation     string
	AcceptsArgs   bool
	DistinctQuery bool
	Help          func() (commandHelp, error)
	Dispatch      func(ctx context.Context, client *localapi.Client, session *core.AgentSessionRef, socketPath, tokenPath string, args []string, input io.Reader) (any, error)
}

var eventCommandOperations = map[string]string{
	"publish":                 "event-publish",
	"notice-flush":            "event-notice-flush",
	"notice-pending":          "event-notice-pending",
	"inbox":                   "event-next",
	"ack":                     "event-complete",
	"complete":                "event-complete",
	"retry":                   "event-retry",
	"renew":                   "event-renew",
	"subscribe":               "event-subscribe",
	"unsubscribe":             "event-subscribe",
	"subscriptions":           "event-subscriptions",
	"events":                  "event-list",
	"event-status":            "event-inspect",
	"event-fanout":            "event-fanout",
	"event-pressure":          "event-pressure",
	"event-admission-preview": "event-admission-preview",
	"event-stats":             "event-metrics",
	"response-group":          "event-group",
	"response-group-recovery": "event-group-recovery",
	"response-groups":         "event-groups",
	"closures":                "event-closures",
	"close-replies":           "event-close-replies",
}

var agentSubcommands map[string]agentSubcommandSpec

func init() {
	agentSubcommands = buildAgentSubcommandCatalog()
}

func lookupAgentSubcommand(name string) (agentSubcommandSpec, bool) {
	spec, ok := agentSubcommands[name]
	return spec, ok
}

func buildAgentSubcommandCatalog() map[string]agentSubcommandSpec {
	catalog := make(map[string]agentSubcommandSpec, len(localapi.Operations())+len(eventCommandOperations)+8)
	for _, op := range localapi.Operations() {
		name := op.Name
		sub := agentSubcommandSpec{
			Name:          name,
			Operation:     name,
			DistinctQuery: name == "compile" || name == "index" || name == "recompile",
		}
		if topic, ok := agentJSONHelp[name]; ok {
			topic := topic
			sub.Help = func() (commandHelp, error) {
				return formatAgentJSONHelp(name, topic), nil
			}
		} else {
			// Every catalog operation has offline help: hand-written topics
			// carry examples; the rest is derived from the declared spec.
			spec := op
			sub.Help = func() (commandHelp, error) {
				return derivedAgentJSONHelp(spec), nil
			}
		}
		catalog[name] = sub
	}
	for cmd, backingOp := range eventCommandOperations {
		cmd := cmd
		catalog[cmd] = agentSubcommandSpec{
			Name:        cmd,
			Operation:   backingOp,
			AcceptsArgs: true,
			Help:        func() (commandHelp, error) { return commandHelp(eventHelp), nil },
			Dispatch: func(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, _, _ string, args []string, input io.Reader) (any, error) {
				return eventCommand(ctx, cmd, args, input, client)
			},
		}
	}
	overrides := []agentSubcommandSpec{
		{
			Name: "claude-documentarian-stop-failure", Operation: "documentarian-provider-failure", AcceptsArgs: true,
			Help: func() (commandHelp, error) {
				return commandHelp("cairn agent claude-documentarian-stop-failure --repo COLLECTION --campaign CAMPAIGN [--coordination-state-root DIR]\nRecords a classified native Claude StopFailure for the bound documentarian execution.\n"), nil
			},
			Dispatch: claudeDocumentarianStopFailure,
		},
		{
			Name:        "explain",
			Operation:   "explain-page",
			AcceptsArgs: true,
			Help:        func() (commandHelp, error) { return commandHelp(agentExplainHelp), nil },
			Dispatch: func(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, _, _ string, args []string, _ io.Reader) (any, error) {
				return agentExplain(ctx, client, args)
			},
		},
		{
			Name:      "version",
			Operation: "version",
			Dispatch: func(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, _, _ string, _ []string, _ io.Reader) (any, error) {
				var server localapi.VersionInfo
				if err := client.Call(ctx, "version", struct{}{}, &server); err != nil {
					return nil, err
				}
				serverProtocol, declared := server.ServerProtocol()
				return struct {
					Schema         string                 `json:"schema"`
					Client         buildinfo.Info         `json:"client"`
					Server         buildinfo.Info         `json:"server"`
					ClientProtocol localapi.ProtocolRange `json:"client_protocol"`
					ServerProtocol localapi.ProtocolRange `json:"server_protocol"`
					Protocol       int                    `json:"protocol"`
				}{"cairn.version/1", buildinfo.Read(), server.Info, localapi.Protocol, serverProtocol, localapi.Protocol.Effective(serverProtocol, declared)}, nil
			},
		},
		{
			Name:        "wait",
			Operation:   "wait-create",
			AcceptsArgs: true,
			Help:        func() (commandHelp, error) { return commandHelp(waitHelp), nil },
			Dispatch: func(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, _, _ string, args []string, input io.Reader) (any, error) {
				return waitCommand(ctx, args, input, client)
			},
		},
		{
			Name:        "status",
			Operation:   "status-get",
			AcceptsArgs: true,
			Help:        func() (commandHelp, error) { return commandHelp(statusHelp), nil },
			Dispatch: func(ctx context.Context, client *localapi.Client, session *core.AgentSessionRef, _, _ string, args []string, input io.Reader) (any, error) {
				return statusCommand(ctx, args, input, client, session)
			},
		},
		{
			Name:        "team",
			Operation:   "team-campaign-list",
			AcceptsArgs: true,
			Help:        func() (commandHelp, error) { return commandHelp(teamHelp), nil },
			Dispatch: func(ctx context.Context, client *localapi.Client, session *core.AgentSessionRef, _, _ string, args []string, input io.Reader) (any, error) {
				return teamCommand(ctx, args, input, client, session)
			},
		},
		{
			Name:        "campaign",
			Operation:   "campaign-start-preview",
			AcceptsArgs: true,
			Help:        func() (commandHelp, error) { return commandHelp(campaignHelp), nil },
			Dispatch: func(ctx context.Context, client *localapi.Client, session *core.AgentSessionRef, _, _ string, args []string, input io.Reader) (any, error) {
				return campaignCommand(ctx, args, input, client, session)
			},
		},
		{
			Name:        "ledger",
			Operation:   "ledger-get",
			AcceptsArgs: true,
			Help:        func() (commandHelp, error) { return commandHelp(ledgerHelp), nil },
			Dispatch: func(ctx context.Context, client *localapi.Client, session *core.AgentSessionRef, _, _ string, args []string, input io.Reader) (any, error) {
				return ledgerCommand(ctx, args, input, client, session)
			},
		},
		{
			Name:        "ticket",
			Operation:   "ledger-get",
			AcceptsArgs: true,
			Help:        func() (commandHelp, error) { return commandHelp(ticketHelp), nil },
			Dispatch: func(ctx context.Context, client *localapi.Client, session *core.AgentSessionRef, _, _ string, args []string, _ io.Reader) (any, error) {
				return ticketCommand(ctx, args, client, session)
			},
		},
		{
			Name:        "clients",
			Operation:   "clients",
			AcceptsArgs: true,
			Help:        clientsOperationHelp,
			Dispatch: func(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, _, _ string, args []string, _ io.Reader) (any, error) {
				return agentClients(ctx, client, args)
			},
		},
		{
			Name:        "refusal-stats",
			Operation:   "refusal-stats",
			AcceptsArgs: true,
			Help:        refusalStatsOperationHelp,
			Dispatch: func(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, _, _ string, args []string, _ io.Reader) (any, error) {
				return agentRefusalStats(ctx, client, args)
			},
		},
		{
			Name:        "evidence",
			Operation:   "evidence",
			AcceptsArgs: true,
			Help:        evidenceOperationHelp,
			Dispatch: func(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, _, _ string, args []string, input io.Reader) (any, error) {
				if len(args) > 0 {
					req, err := evidenceFileRequest(args)
					if err != nil {
						return nil, err
					}
					var result json.RawMessage
					if err := client.Call(ctx, "evidence", req, &result); err != nil {
						return nil, err
					}
					return result, nil
				}
				return callAgentJSONOperation(ctx, client, agentSubcommandSpec{Name: "evidence", Operation: "evidence"}, input)
			},
		},
		{
			Name:        "remember",
			Operation:   "create",
			AcceptsArgs: true,
			Help:        rememberOperationHelp,
			Dispatch: func(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, _, _ string, args []string, input io.Reader) (any, error) {
				req, err := rememberRequest(args, input)
				if err != nil {
					return nil, err
				}
				var result json.RawMessage
				if err := client.Call(ctx, "create", req, &result); err != nil {
					return nil, err
				}
				return result, nil
			},
		},
		{
			Name:        "send",
			Operation:   "create",
			AcceptsArgs: true,
			Help:        func() (commandHelp, error) { return commandHelp(sendHelp), nil },
			Dispatch: func(ctx context.Context, client *localapi.Client, session *core.AgentSessionRef, _, _ string, args []string, input io.Reader) (any, error) {
				return agentSend(ctx, client, session, args, input)
			},
		},
		{
			Name:        "run",
			Operation:   "compile",
			AcceptsArgs: true,
			Dispatch: func(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, _, _ string, args []string, _ io.Reader) (any, error) {
				return runTask(ctx, client, args)
			},
		},
		{
			Name:        "start",
			Operation:   "index",
			AcceptsArgs: true,
			Dispatch: func(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, _, _ string, args []string, _ io.Reader) (any, error) {
				return prepareAgentStart(ctx, client, args)
			},
		},
		{
			Name:        "search",
			Operation:   "index",
			AcceptsArgs: true,
			Help:        searchOperationHelp,
			Dispatch: func(ctx context.Context, client *localapi.Client, session *core.AgentSessionRef, socketPath, tokenPath string, args []string, input io.Reader) (any, error) {
				return agentSearch(ctx, client, session, args, socketPath, tokenPath, input)
			},
		},
		{
			Name:        "pull",
			Operation:   "expand",
			AcceptsArgs: true,
			Help:        func() (commandHelp, error) { return pullOperationHelp("pull"), nil },
			Dispatch: func(ctx context.Context, client *localapi.Client, session *core.AgentSessionRef, socketPath, tokenPath string, args []string, input io.Reader) (any, error) {
				if len(args) > 0 {
					return agentPull(ctx, client, session, socketPath, tokenPath, "pull", args)
				}
				return agentPullJSON(ctx, client, session, socketPath, tokenPath, input)
			},
		},
		{
			Name:        "pull-batch",
			Operation:   "expand",
			AcceptsArgs: true,
			Help: func() (commandHelp, error) {
				return commandHelp("cairn agent pull-batch < batch.json\nFetches up to 32 exact pulls under one stated aggregate budget.\nInput: {\"budget_bytes\":N,\"items\":[{\"pull_arguments\":{...},\"record_id\":\"...\",\"version\":1,\"purpose\":\"...\"}]}.\nEvery item is named in the result; a fetched item that cannot fit reports fetched_not_emitted with the credit it spent.\nThis command always reads fresh bodies from the API (no already-delivered shortcut).\n"), nil
			},
			Dispatch: func(ctx context.Context, client *localapi.Client, session *core.AgentSessionRef, socketPath, tokenPath string, args []string, input io.Reader) (any, error) {
				return agentPullBatch(ctx, client, session, socketPath, tokenPath, args, input)
			},
		},
		{
			Name:        "index-refs",
			Operation:   "index-refs",
			AcceptsArgs: true,
			Help: func() (commandHelp, error) {
				return commandHelp("cairn agent index-refs --repo COLLECTION --task TASK --run RUN RECORD_UUID:VERSION...\nResolves exact record versions into a fresh index with pull arguments, without a new search.\nstatuses name every reference: included, version_changed, omitted_budget or unavailable. A newer version is never substituted.\nUses the authenticated API. Help does not read stdin or connect to the API.\n"), nil
			},
			Dispatch: func(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, socketPath, tokenPath string, args []string, _ io.Reader) (any, error) {
				return agentIndexRefs(ctx, client, nil, socketPath, tokenPath, args)
			},
		},
		{
			Name:        "sources",
			Operation:   "source-list",
			AcceptsArgs: true,
			Help: func() (commandHelp, error) {
				return commandHelp("cairn agent sources list|retain|drop ...\nLists or edits this session's durable source inventory (exact references only; requires_refetch is always true).\nUse the top-level --agent-id and --execution-id flags to select the session. Re-fetch listed sources with index-refs.\n"), nil
			},
			Dispatch: func(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, _, _ string, args []string, _ io.Reader) (any, error) {
				return agentSources(ctx, client, nil, args)
			},
		},
		{
			Name:        "history-diff",
			Operation:   "history",
			AcceptsArgs: true,
			Help:        func() (commandHelp, error) { return commandHelp(historyDiffHelp), nil },
			Dispatch: func(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, _, _ string, args []string, input io.Reader) (any, error) {
				return agentHistoryDiff(ctx, client, args, input)
			},
		},
		{
			Name:        "pull-evidence",
			Operation:   "expand-evidence",
			AcceptsArgs: true,
			Help:        func() (commandHelp, error) { return pullOperationHelp("pull-evidence"), nil },
			Dispatch: func(ctx context.Context, client *localapi.Client, session *core.AgentSessionRef, socketPath, tokenPath string, args []string, input io.Reader) (any, error) {
				if len(args) > 0 {
					return agentPull(ctx, client, session, socketPath, tokenPath, "pull-evidence", args)
				}
				return callAgentJSONOperation(ctx, client, agentSubcommandSpec{Name: "pull-evidence", Operation: "expand-evidence"}, input)
			},
		},
	}
	for _, sub := range overrides {
		spec, ok := localapi.LookupOperation(sub.Operation)
		if !ok {
			panic("agent subcommand " + sub.Name + " references unknown localapi operation " + sub.Operation)
		}
		if sub.Help == nil && !sub.AcceptsArgs {
			sub.Help = func() (commandHelp, error) { return derivedAgentJSONHelp(spec), nil }
		}
		catalog[sub.Name] = sub
	}
	return catalog
}

func agentRequest(ctx context.Context, args []string, input io.Reader) (any, error) {
	f := flags("agent")
	tokenFile := f.String("token-file", "", "owner-only API token file")
	profile := f.String("profile", "", "local profile name instead of --token-file")
	socket := f.String("socket", "", "Cairn Unix socket")
	agentID := f.String("agent-id", "", "registered session UUID")
	executionID := f.String("execution-id", "", "current session execution UUID")
	writerSession := f.String("writer-session", "", "native conversation ID whose registered session ordinary memory writes are attributed to (campaign routing; not with --agent-id)")
	if err := f.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return commandHelp(agentHelp), nil
		}
		return nil, invalid(err.Error())
	}
	if f.NArg() >= 2 && (f.Arg(1) == "--help" || f.Arg(1) == "-h") {
		if f.NArg() != 2 {
			return nil, invalid("operation help takes no additional arguments")
		}
		return agentOperationHelp(f.Arg(0))
	}
	provided := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { provided[fl.Name] = true })
	var session *core.AgentSessionRef
	if provided["agent-id"] || provided["execution-id"] {
		session = &core.AgentSessionRef{AgentID: *agentID, ExecutionID: *executionID}
		if err := session.Validate(); err != nil {
			return nil, err
		}
	}
	if provided["writer-session"] && (session != nil || *writerSession == "") {
		return nil, invalid("--writer-session requires a native conversation ID and no session flags")
	}
	socketPath := *socket
	tokenPath := *tokenFile
	enrolled, err := enrolledMachine()
	if err != nil {
		return nil, err
	}
	if enrolled != nil {
		agentCollection = enrolled.Collection
	}
	if provided["socket"] && socketPath == "" {
		return nil, invalid("empty agent socket path")
	}
	if provided["token-file"] && tokenPath == "" {
		return nil, invalid("empty agent token file path")
	}
	if provided["profile"] {
		if *profile == "" {
			return nil, invalid("empty agent profile name")
		}
		if tokenPath, err = agentProfileToken(*profile, tokenPath); err != nil {
			return nil, err
		}
	}
	if socketPath == "" || tokenPath == "" {
		directory, err := dataDirectory()
		if err != nil {
			return nil, err
		}
		if socketPath == "" {
			socketPath = filepath.Join(directory, "api.sock")
		}
		if tokenPath == "" {
			tokenPath = filepath.Join(directory, defaultAgentToken(enrolled))
		}
	}
	if f.NArg() < 1 {
		return nil, invalid("agent requires an API operation and JSON on stdin")
	}
	operation := f.Arg(0)
	sub, ok := lookupAgentSubcommand(operation)
	if !ok {
		return nil, invalid("unknown agent operation")
	}
	if !sub.AcceptsArgs && f.NArg() != 1 {
		return nil, invalid("agent operation requires one JSON request on stdin")
	}
	client, err := localapi.NewClient(socketPath, tokenPath)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	client = client.WithDiagnostics(cliDiagnostics())
	if session != nil {
		client = client.ForAgentSession(*session)
	} else if provided["writer-session"] {
		client = client.ForWriter(core.MemoryWriter{NativeSessionID: *writerSession})
	}
	if sub.Dispatch != nil {
		return sub.Dispatch(ctx, client, session, socketPath, tokenPath, f.Args()[1:], input)
	}
	return callAgentJSONOperationWithSession(ctx, client, session, socketPath, tokenPath, sub, input)
}

func callAgentJSONOperation(ctx context.Context, client *localapi.Client, sub agentSubcommandSpec, input io.Reader) (any, error) {
	return callAgentJSONOperationWithSession(ctx, client, nil, "", "", sub, input)
}

func callAgentJSONOperationWithSession(ctx context.Context, client *localapi.Client, session *core.AgentSessionRef, socketPath, tokenPath string, sub agentSubcommandSpec, input io.Reader) (any, error) {
	operation := sub.Operation
	limit := localapi.RequestBodyLimit(operation)
	body, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, invalid(fmt.Sprintf("request exceeds %d KiB", limit/1024))
	}
	if !json.Valid(body) {
		return nil, invalid("expected a JSON request")
	}
	// The explicit JSON compile/replay commands need the same mixed-version
	// guard as search. Legacy requests gain no additional version lookup.
	distinct := false
	if sub.DistinctQuery {
		var fields struct {
			SemanticQuery string `json:"semantic_query"`
		}
		if err := json.Unmarshal(body, &fields); err != nil {
			return nil, invalid("invalid query input request")
		}
		distinct = fields.SemanticQuery != ""
		if distinct {
			choice, err := new(localapi.PreviewCapabilityChoice).ResolveInputs(ctx, client)
			if err != nil {
				return nil, err
			}
			if err = choice.RequireDistinctInput(operation == "recompile"); err != nil {
				return nil, err
			}
		}
	}
	var result json.RawMessage
	if err = client.Call(ctx, operation, json.RawMessage(body), &result); err != nil {
		return nil, err
	}
	if distinct {
		var pkg core.Package
		if operation == "index" {
			var index core.IndexResult
			if err = json.Unmarshal(result, &index); err == nil {
				pkg = index.Package
			}
		} else if operation == "recompile" {
			var replay struct {
				Package core.Package `json:"package"`
			}
			if err = json.Unmarshal(result, &replay); err == nil {
				pkg = replay.Package
			}
		} else {
			err = json.Unmarshal(result, &pkg)
		}
		if err != nil {
			return nil, invalid("invalid distinct query response; do not retry")
		}
		if operation == "recompile" {
			err = localapi.ConfirmDistinctReplaySchema(pkg.Semantic.Schema)
		} else {
			err = localapi.ConfirmDistinctQuerySchema(pkg.Semantic.Schema)
		}
		if err != nil {
			return nil, err
		}
	}
	if isCLIRecordMutation(operation) {
		var recRef struct {
			RecordID string `json:"record_id"`
		}
		_ = json.Unmarshal(result, &recRef)
		if recRef.RecordID == "" {
			_ = json.Unmarshal(body, &recRef)
		}
		if recRef.RecordID != "" {
			invalidateCLIPullDedup(session, socketPath, tokenPath, recRef.RecordID)
		}
	}
	return result, nil
}

var agentProfileName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

func agentProfileToken(profile, token string) (string, error) {
	if profile == "" {
		return token, nil
	}
	if token != "" || !agentProfileName.MatchString(profile) {
		return "", invalid("--profile must name a provisioned profile and cannot combine with --token-file")
	}
	directory, err := dataDirectory()
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, "event-profiles", profile+".token"), nil
}
