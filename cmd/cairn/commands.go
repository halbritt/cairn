package main

import (
	"context"
	"io"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/halbritt/cairn"
	"github.com/halbritt/cairn/artifacts"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/buildinfo"
	"github.com/halbritt/cairn/internal/statefile"
	"github.com/halbritt/cairn/localapi"
)

func invalid(message string) error   { return &core.Error{Code: "INVALID_REQUEST", Message: message} }
func dataDirectory() (string, error) { return statefile.DataDir() }
func databaseURL() (string, error) {
	if dsn := os.Getenv("CAIRN_DATABASE_URL"); dsn != "" {
		return dsn, nil
	}
	directory, err := dataDirectory()
	if err != nil {
		return "", err
	}
	owner, err := user.Current()
	if err != nil {
		return "", err
	}
	uri := url.URL{Scheme: "postgresql", User: url.User(owner.Username), Path: "/cairn", RawQuery: url.Values{"host": {filepath.Join(directory, "socket")}, "sslmode": {"disable"}}.Encode()}
	return uri.String(), nil
}

// run dispatches one command. A command that parses its flags with flags()
// and has no help topic of its own reports -h/--help as a parse error; run
// turns exactly that error into the flag set's usage. Every other parse error
// is returned unchanged.
func run(ctx context.Context, args []string, input io.Reader) (any, error) {
	usageRequested.Store(nil)
	data, err := dispatch(ctx, args, input)
	if err != nil && flagHelpRequested(err) {
		if f := usageRequested.Load(); f != nil {
			return flagSetHelp(f), nil
		}
	}
	return data, err
}

func dispatch(ctx context.Context, args []string, input io.Reader) (any, error) {
	if len(args) > 0 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		return groupedHelp(ctx, args[1:])
	}
	if len(args) == 0 {
		return nil, invalid("expected a command; use --help")
	}
	if len(args) > 1 && isHelpFlag(args[len(args)-1]) {
		if topic, found, err := specificHelp(ctx, args[:len(args)-1]); found {
			return topic, err
		}
	}
	if args[0] == "version" {
		if len(args) != 1 {
			return nil, invalid("version takes no arguments")
		}
		return buildinfo.Read(), nil
	}
	if args[0] == "profile" {
		return profileCommand(args[1:])
	}
	if args[0] == "store" {
		return managedStoreCommand(ctx, args[1:])
	}
	if args[0] == "lifecycle" {
		return nil, invalid("unknown command; use --help")
	}
	if args[0] == "wake" {
		return wakeCommand(ctx, args[1:])
	}
	if args[0] == "watch" {
		return prepareWatch(args[1:])
	}
	if args[0] == "agents" {
		return agentsCommand(ctx, args[1:])
	}
	if args[0] == "agent" {
		return agentRequest(ctx, args[1:], input)
	}
	if args[0] == "clients" {
		return clientsCommand(ctx, args[1:], input)
	}
	if _, ok := eventCommandOperations[args[0]]; ok {
		return eventCommand(ctx, args[0], args[1:], input, nil)
	}
	if args[0] == "wait" {
		return waitCommand(ctx, args[1:], input, nil)
	}
	if args[0] == "status" {
		return statusCommand(ctx, args[1:], input, nil, nil)
	}
	if args[0] == "team" {
		return teamCommand(ctx, args[1:], input, nil, nil)
	}
	if args[0] == "campaign" {
		return campaignCommand(ctx, args[1:], input, nil, nil)
	}
	if args[0] == "ledger" {
		return ledgerCommand(ctx, args[1:], input, nil, nil)
	}
	if args[0] == "ticket" {
		return ticketCommand(ctx, args[1:], nil, nil)
	}
	if args[0] == "cd1" {
		return cd1Command(args[1:], input)
	}
	if args[0] == "machine" {
		return machineCommand(ctx, args[1:])
	}
	if args[0] == "embeddings" {
		return embeddingsCommand(ctx, args[1:])
	}
	if args[0] == "relay" {
		if len(args) == 2 && (args[1] == "--help" || args[1] == "-h" || args[1] == "help") {
			return commandHelp(relayHelp), nil
		}
		return nil, relayRemote(ctx, args[1:])
	}
	if args[0] == "plugin" {
		return pluginCommand(ctx, args[1:], cairn.PluginAssets())
	}
	if args[0] == "connect" {
		return connectCommand(ctx, args[1:], input)
	}
	if args[0] == "opencode-install" {
		executable, err := os.Executable()
		if err != nil {
			return nil, installationError("Cairn executable", err)
		}
		return installOpenCode(args[1:], executable)
	}
	if args[0] == "work" && (len(args) == 1 || args[1] == "--help" || args[1] == "-h" || args[1] == "help") {
		return commandHelp(workHelp), nil
	}
	if args[0] == "work" && len(args) > 1 && args[1] == "features" && (len(args) == 2 || hasWorkHelpArg(args[2:])) {
		return commandHelp(workFeaturesHelp), nil
	}
	if args[0] == "work" && len(args) > 1 && args[1] == "artifact" && (len(args) == 2 || hasWorkHelpArg(args[2:])) {
		return commandHelp(workArtifactHelp), nil
	}
	if args[0] == "work" && len(args) > 1 && args[1] == "advice" && (len(args) == 2 || hasWorkHelpArg(args[2:])) {
		return commandHelp(workAdviceHelp), nil
	}
	if args[0] == "work" && !isWorkSubcommand(args[1]) {
		return workCommand(ctx, nil, args[1:], input)
	}
	if args[0] == "swarm" && swarmHelpRequested(args[1:]) {
		return commandHelp(swarmHelp), nil
	}
	if args[0] == "swarm" && args[1] == "url" {
		return runSwarmURL(args[2:])
	}
	channel := core.Channel{Principal: "local-uid:" + strconv.Itoa(os.Geteuid()), Operator: true}
	if args[0] == "run" || args[0] == "recover-run" || args[0] == "purge-deletion" || args[0] == "adopt-context" {
		channel.Instrumented = true
	}
	constraintsOff, constraintsErr := localapi.ParseCampaignConstraints(os.Getenv(localapi.CampaignConstraintsEnv))
	if constraintsErr != nil {
		return nil, constraintsErr
	}
	channel.CampaignConstraintsOff = constraintsOff
	dsn, err := databaseURL()
	if err != nil {
		return nil, err
	}
	if args[0] == "serve" {
		return nil, serveLocal(ctx, dsn, args[1:])
	}
	connectCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	store, err := core.Open(connectCtx, dsn, channel)
	cancel()
	if err != nil {
		return nil, err
	}
	defer store.Close()
	return dispatchStore(ctx, store, args, input)
}

// Index builds can take minutes on an existing store. Retain the interactive
// deadline for ordinary commands and the caller's tighter deadline, if any.
func storeCommandTimeout(command string) time.Duration {
	if command == "migrate" {
		return 20 * time.Minute
	}
	return 30 * time.Second
}

func dispatchStore(ctx context.Context, store *core.Store, args []string, input io.Reader) (any, error) {
	if args[0] == "work" {
		return workCommand(ctx, store, args[1:], input)
	}
	if args[0] == "swarm" && len(args) > 1 && (args[1] == "issue-bind" || args[1] == "issue-link" || args[1] == "issue-revision") {
		return swarmIssueMutation(ctx, store, args[1:], input)
	}
	if args[0] == "swarm" {
		return swarmCommand(ctx, store, args[1:])
	}
	if args[0] == "schedule-serve" {
		return serveSchedules(ctx, store, args[1:], os.Stderr)
	}
	if args[0] == "run" {
		return runTask(ctx, store, args[1:])
	}
	if !selfBoundedCommands[args[0]] {
		bounded, cancel := context.WithTimeout(ctx, storeCommandTimeout(args[0]))
		defer cancel()
		ctx = bounded
	}
	switch args[0] {
	case "capture-evidence":
		if len(args) > 1 {
			req, err := evidenceFileRequest(args[1:])
			if err != nil {
				return nil, err
			}
			return store.CaptureEvidence(ctx, req)
		}
	case "checkpoint":
		if len(args) == 2 && args[1] == "--header" {
			return invoke(ctx, input, store.CheckpointHeader)
		}
		if len(args) != 1 {
			return nil, invalid("checkpoint accepts only --header")
		}
		return invoke(ctx, input, store.Checkpoint)
	case "recovery-export", "recovery-inspect":
		if len(args) == 3 && args[1] == "--directory" {
			if args[0] == "recovery-export" {
				return exportRecoveryDirectory(ctx, store, args[2])
			}
			return inspectRecoveryDirectory(ctx, store, args[2])
		}
		if len(args) > 1 && args[1] == "--directory" {
			return nil, invalid("recovery directory mode requires exactly one directory")
		}

		if args[0] == "recovery-export" {
			if len(args) != 2 {
				return nil, invalid("recovery-export requires one file path")
			}
			return exportRecovery(ctx, store, args[1])
		}
		if len(args) < 2 {
			return nil, invalid("recovery-inspect requires one file path, or every file of a segmented export")
		}
		return inspectRecovery(ctx, store, args[1:])
	case "recovery-reapply":
		f := flags("recovery-reapply")
		requestID := f.String("request-id", "", "stable UUID for retrying this application")
		expected := f.String("expected-sha256", "", "trusted recovery record content digest")
		reason := f.String("reason", "", "reason for reapplying these restrictions")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 1 || *requestID == "" || *expected == "" || *reason == "" {
			return nil, invalid("recovery-reapply requires request-id, expected-sha256, reason and one file")
		}
		record, err := readRecoveryFile(f.Arg(0))
		if err != nil {
			return nil, err
		}
		if record.SHA256 != *expected {
			return nil, &core.Error{Code: "INTEGRITY_FAILURE", Message: "recovery record differs from the expected content digest"}
		}
		return store.ReapplyRecovery(ctx, core.RecoveryReapplyRequest{RequestID: *requestID, Record: record, Reason: *reason})
	case "adopt-context":
		if len(args) != 3 {
			return nil, invalid("adopt-context requires a receipt UUID and its run directory")
		}
		return artifacts.AdoptContext(ctx, store, args[1], args[2])
	case "recover-run":
		if len(args) != 2 {
			return nil, invalid("recover-run requires a receipt UUID")
		}
		return recoverRun(ctx, store, args[1])
	case "remember":
		return remember(ctx, store, args[1:], input)
	case "search":
		return search(ctx, store, args[1:])
	case "list":
		f := flags("list")
		limit := f.Int("limit", 100, "maximum records (1-200)")
		offset := f.Int("offset", 0, "records to skip")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 1 {
			return nil, invalid("list requires one repository")
		}
		return store.List(ctx, core.ListRequest{Repo: f.Arg(0), Limit: *limit, Offset: *offset})
	case "impact":
		f := flags("impact")
		offset := f.Int("offset", 0, "exposures to skip (100 per page)")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 1 {
			return nil, invalid("impact requires one record UUID")
		}
		return store.Impact(ctx, f.Arg(0), *offset)
	case "evidence-impact":
		f := flags("evidence-impact")
		recordOffset := f.Int("record-offset", 0, "affected record versions to skip")
		useOffset := f.Int("use-offset", 0, "recorded exposures to skip")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 1 {
			return nil, invalid("evidence-impact requires an evidence UUID")
		}
		return store.InspectEvidenceImpact(ctx, core.EvidenceImpactRequest{EvidenceID: f.Arg(0), RecordOffset: *recordOffset, UseOffset: *useOffset})
	case "proposal-group":
		f := flags("proposal-group")
		limit := f.Int("limit", 100, "maximum source proposals (1-200)")
		offset := f.Int("offset", 0, "source proposals to skip")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 2 {
			return nil, invalid("proposal-group requires repository and group digest")
		}
		return store.ProposalGroup(ctx, core.ProposalGroupRequest{Repo: f.Arg(0), Key: f.Arg(1), Limit: *limit, Offset: *offset})
	case "conflicts":
		f := flags("conflicts")
		limit := f.Int("limit", 100, "maximum rows (1-200)")
		offset := f.Int("offset", 0, "rows to skip")
		record := f.String("record", "", "filter by a member record UUID")
		resolved := f.Bool("include-resolved", false, "include resolved history")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 1 {
			return nil, invalid("conflicts requires one repository")
		}
		return store.Conflicts(ctx, core.ConflictsRequest{Repo: f.Arg(0), RecordID: *record, IncludeResolved: *resolved, Limit: *limit, Offset: *offset})
	case "use-report":
		f := flags("use-report")
		limit := f.Int("limit", 100, "maximum exposure rows (1-200)")
		offset := f.Int("offset", 0, "exposure rows to skip")
		record := f.String("record", "", "filter by record UUID across retained versions")
		task := f.String("task", "", "filter by exact task ID")
		run := f.String("run", "", "filter by exact run ID")
		days := f.Int("days", core.DefaultRecallRollupDays, "UTC days, ending today, covered by the recall rollups (1-90)")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 1 {
			return nil, invalid("use-report requires one repository")
		}
		if *days < 1 || *days > core.MaxRecallRollupDays {
			return nil, invalid("--days must be 1-90")
		}
		return store.UseReport(ctx, core.UseReportRequest{Repo: f.Arg(0), RecordID: *record, TaskID: *task, RunID: *run, Limit: *limit, Offset: *offset, RollupDays: *days})
	case "telemetry-report":
		f := flags("telemetry-report")
		harness := f.String("harness", "", "filter by harness")
		session := f.String("session", "", "filter by native_session_id")
		days := f.Int("days", core.DefaultRecallRollupDays, "UTC rollup window in days (1-90)")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 1 {
			return nil, invalid("telemetry-report requires one repository")
		}
		if *days < 1 || *days > core.MaxRecallRollupDays {
			return nil, invalid("--days must be 1-90")
		}
		return store.TelemetryReport(ctx, core.TelemetryReportRequest{Repo: f.Arg(0), Harness: *harness, NativeSessionID: *session, RollupDays: *days})
	case "run-report", "runs":
		f := flags("run-report")
		limit := f.Int("limit", 100, "maximum rows (1-200)")
		offset := f.Int("offset", 0, "rows to skip")
		policy := f.String("policy-rev", "", "filter by policy revision UUID or local-loop/1")
		task := f.String("task", "", "filter by exact task ID")
		run := f.String("run", "", "filter by exact run ID")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 1 {
			return nil, invalid("run-report requires one repository")
		}
		return store.RunReport(ctx, core.RunReportRequest{Repo: f.Arg(0), PolicyRevision: *policy, TaskID: *task, RunID: *run, Limit: *limit, Offset: *offset})
	case "resource-export":
		f := flags("resource-export")
		campaign := f.String("campaign", "", "team campaign name")
		sinceText := f.String("since", "", "window start RFC3339 (inclusive)")
		untilText := f.String("until", "", "window cutoff RFC3339 (exclusive)")
		maxRows := f.Int("max-rows", 0, "total exported row bound (default 2000, max 10000)")
		receiptCSV := f.String("receipts", "", "comma-separated explicitly selected run receipt UUIDs")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 1 || *campaign == "" {
			return nil, invalid("resource-export requires --campaign NAME and one repository")
		}
		req := core.ResourceEvidenceRequest{Repo: f.Arg(0), Campaign: *campaign, MaxRows: *maxRows}
		if *sinceText != "" {
			value, err := time.Parse(time.RFC3339, *sinceText)
			if err != nil {
				return nil, invalid("--since must be RFC3339")
			}
			req.Since = &value
		}
		if *untilText != "" {
			value, err := time.Parse(time.RFC3339, *untilText)
			if err != nil {
				return nil, invalid("--until must be RFC3339")
			}
			req.Until = &value
		}
		if *receiptCSV != "" {
			req.ReceiptIDs = strings.Split(*receiptCSV, ",")
		}
		return store.ResourceEvidence(ctx, req)
	case "run-status":
		if len(args) != 2 {
			return nil, invalid("run-status requires a receipt UUID")
		}
		return store.RunStatus(ctx, args[1])
	case "policy", "policy-revision", "instruction-policy":
		if len(args) != 2 {
			return nil, invalid("policy requires a repository; policy-revision requires a revision UUID; instruction-policy requires a record UUID")
		}
		if args[0] == "policy" {
			return store.Policy(ctx, args[1])
		}
		if args[0] == "instruction-policy" {
			return store.InstructionPolicy(ctx, args[1])
		}
		return store.PolicyRevision(ctx, args[1])
	case "evidence-checks-page":
		f := flags("evidence-checks-page")
		after := f.Int("after", 0, "last generation from the previous page")
		limit := f.Int("limit", 100, "maximum checks (1-1000)")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 1 {
			return nil, invalid("evidence-checks-page requires one evidence UUID")
		}
		return store.EvidenceChecksPage(ctx, f.Arg(0), *after, *limit)
	case "assessments-page":
		f := flags("assessments-page")
		after := f.Int("after-version", 0, "last version from the previous page")
		limit := f.Int("limit", 100, "maximum assessments (1-1000)")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 1 {
			return nil, invalid("assessments-page requires one receipt UUID")
		}
		return store.AssessmentsPage(ctx, f.Arg(0), *after, *limit)
	case "get", "replay", "report", "docket", "explain", "preview-retract", "assessments", "proposal", "evidence", "refusal", "evidence-checks", "preview-delete", "deletion-status", "purge-deletion", "conflict", "supersession", "scope-authorization":
		if len(args) != 2 {
			return nil, invalid("command requires one identifier or repository")
		}
		switch args[0] {
		case "preview-delete":
			return store.PreviewDeletion(ctx, args[1])
		case "deletion-status":
			return store.DeletionStatus(ctx, args[1])
		case "purge-deletion":
			return artifacts.PurgeDeletion(ctx, store, args[1])
		case "evidence-checks":
			return store.EvidenceChecks(ctx, args[1])
		case "refusal":
			return store.Refusal(ctx, args[1])
		case "proposal":
			return store.Proposal(ctx, args[1])
		case "evidence":
			return store.ReadEvidence(ctx, args[1])
		case "assessments":
			return store.Assessments(ctx, args[1])
		case "conflict":
			return store.Conflict(ctx, args[1])
		case "preview-retract":
			return store.PreviewRetraction(ctx, args[1])
		case "supersession":
			return store.Supersession(ctx, args[1])
		case "scope-authorization":
			return store.ScopeAuthorization(ctx, args[1])
		case "explain":
			return store.Explain(ctx, args[1])
		case "docket":
			return store.Docket(ctx, args[1])
		case "get":
			return store.Get(ctx, args[1])
		case "replay":
			p, err := store.Replay(ctx, args[1])
			return struct {
				Historical bool         `json:"historical"`
				Package    core.Package `json:"package"`
			}{true, p}, err
		case "report":
			return store.Report(ctx, args[1])
		}
	}
	if len(args) != 1 {
		return nil, invalid("unexpected arguments")
	}
	// Commands that read one JSON request from stdin are table-driven; shared
	// entries run the localapi catalog operation with the operator destination.
	if op, ok := operatorOperations[args[0]]; ok {
		return op.run(ctx, store, input)
	}
	return nil, invalid("unknown command; use --help")
}

func recoverRun(ctx context.Context, store *core.Store, id string) (core.Observation, error) {
	// Validate the UUID with the store before using it as a filesystem component.
	if _, err := store.Replay(ctx, id); err != nil {
		return core.Observation{}, err
	}
	root, err := dataDirectory()
	if err != nil {
		return core.Observation{}, err
	}
	path := filepath.Join(root, "runs", id, "outcome.pending.json")
	info, err := os.Lstat(path)
	if err != nil {
		return core.Observation{}, err
	}
	if !info.Mode().IsRegular() {
		return core.Observation{}, invalid("pending outcome must be a regular runner-owned file")
	}
	file, err := os.Open(path)
	if err != nil {
		return core.Observation{}, err
	}
	defer file.Close()
	var req core.OutcomeRequest
	if err = decode(file, &req); err != nil {
		return core.Observation{}, err
	}
	if req.ReceiptID != id {
		return core.Observation{}, invalid("pending outcome names another receipt")
	}
	observed, err := store.RecordOutcome(ctx, req)
	if err != nil {
		return observed, err
	}
	return observed, os.Rename(path, filepath.Join(root, "runs", id, "outcome.json"))
}
