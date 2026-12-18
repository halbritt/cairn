package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/runner"
)

func flags(name string) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	// The flag package calls Usage before Parse returns, for help and for
	// parse failures alike. Record which set it was so run can render that
	// set's options when the returned error is the help request.
	f.Usage = func() { usageRequested.Store(f) }
	return f
}

// collectionFlag registers --collection and its older spelling --repo. Call
// the result after Parse; it refuses two different values.
func collectionFlag(f *flag.FlagSet, usage string) func() (string, error) {
	collection := f.String("collection", "", usage)
	repo := f.String("repo", "", "alias for --collection")
	return func() (string, error) {
		provided := map[string]bool{}
		f.Visit(func(opt *flag.Flag) { provided[opt.Name] = true })
		if provided["repo"] && provided["collection"] && *repo != *collection {
			return "", invalid("conflicting --repo and --collection values")
		}
		if provided["repo"] {
			return *repo, nil
		}
		return *collection, nil
	}
}

// generatedUUIDFlag keeps the runtime default while describing it without
// printing a different UUID every time help is rendered.
func generatedUUIDFlag(f *flag.FlagSet, name, usage string) *string {
	value := f.String(name, uuid.NewString(), usage+" (defaults to a generated UUID)")
	f.Lookup(name).DefValue = ""
	return value
}

// usageRequested is the flag set whose Parse most recently asked for usage.
var usageRequested atomic.Pointer[flag.FlagSet]

// flagHelpRequested reports whether err is flag.ErrHelp, either returned
// directly or already converted to INVALID_REQUEST by a command's parser.
func flagHelpRequested(err error) bool {
	if errors.Is(err, flag.ErrHelp) {
		return true
	}
	var refusal *core.Error
	return errors.As(err, &refusal) && refusal.Code == "INVALID_REQUEST" && refusal.Message == flag.ErrHelp.Error()
}

// flagSetHelp renders the options of a command that has no written help
// topic. It reads no stdin and no credentials.
func flagSetHelp(f *flag.FlagSet) commandHelp {
	return flagSetUsage(f, f.Name()+" [flags]")
}

func flagSetUsage(f *flag.FlagSet, usage string) commandHelp {
	var text strings.Builder
	text.WriteString("Usage: cairn " + usage + "\n")
	previous := f.Output()
	f.SetOutput(&text)
	f.PrintDefaults()
	f.SetOutput(previous)
	return commandHelp(text.String())
}

// agentCollection is set only on authenticated agent routes of an enrolled
// machine, where the canonical collection replaces the working directory.
var agentCollection string

func defaultRepo() string {
	if agentCollection != "" {
		return agentCollection
	}
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return cwd
}
func remember(ctx context.Context, s *core.Store, args []string, input io.Reader) (core.Record, error) {
	req, err := rememberRequest(args, input)
	if err != nil {
		return core.Record{}, err
	}
	return s.Create(ctx, req)
}

type rememberOptions struct {
	entities  *[]core.EntityRef
	fromStdin *bool
	repo      *string
	kind      *string
	share     *bool
	task      *string
	run       *string
	request   *string
	pinsJSON  *string
}

func newRememberFlags() (*flag.FlagSet, *rememberOptions) {
	options := &rememberOptions{}
	f := flags("remember")
	options.entities = entityFlags(f)
	options.fromStdin = f.Bool("stdin", false, "read note text from stdin instead of arguments")
	options.repo = f.String("repo", defaultRepo(), "repository identity")
	options.kind = f.String("kind", "note", "record kind")
	options.share = f.Bool("shareable", false, "compatibility flag, content is shared within its authorized scope")
	options.task = f.String("task", "*", "task scope")
	options.run = f.String("run", "*", "run scope")
	options.request = generatedUUIDFlag(f, "request-id", "retry identity")
	options.pinsJSON = f.String("pins", "", "explicit applicability JSON object; omitted means unpinned")
	return f, options
}

func rememberRequest(args []string, input io.Reader) (core.CreateRequest, error) {
	f, options := newRememberFlags()
	if err := f.Parse(args); err != nil {
		return core.CreateRequest{}, invalid(err.Error())
	}
	var pins *core.Applicability
	pinsProvided := false
	f.Visit(func(fl *flag.Flag) { pinsProvided = pinsProvided || fl.Name == "pins" })
	if pinsProvided {
		if err := decode(strings.NewReader(*options.pinsJSON), &pins); err != nil {
			return core.CreateRequest{}, invalid(err.Error())
		}
		if pins == nil {
			return core.CreateRequest{}, invalid("pins must be a JSON object")
		}
	}
	body := strings.Join(f.Args(), " ")
	if *options.fromStdin {
		if f.NArg() != 0 {
			return core.CreateRequest{}, invalid("remember accepts either --stdin or note arguments")
		}
		encoded, err := io.ReadAll(io.LimitReader(input, 65536+1))
		if err != nil {
			return core.CreateRequest{}, err
		}
		body = string(encoded)
	}
	if strings.TrimSpace(body) == "" || len(body) > 65536 || !utf8.ValidString(body) {
		return core.CreateRequest{}, invalid("remember requires 1-65536 bytes of nonblank UTF-8 text")
	}
	sensitivity := "local"
	if *options.share {
		sensitivity = "shareable"
	}
	return core.CreateRequest{RequestID: *options.request, Draft: core.Draft{Entities: *options.entities, Kind: *options.kind, Body: body, Scope: core.Scope{Repo: *options.repo, TaskID: *options.task, RunID: *options.run}, Pins: pins, ClaimType: "self", Sensitivity: sensitivity}}, nil
}
func search(ctx context.Context, s *core.Store, args []string) (core.Package, error) {
	var kinds []string
	f := flags("search")
	entities := entityFlags(f)
	advisory := f.Bool("advisory-conflicts", false, "include qualified competing advisory positions together; context retrieval only")
	signature := f.String("error-signature-sha256", "", "optional reviewed failure signature (SHA-256); a retrieval hint, not observed failure")

	repo := f.String("repo", defaultRepo(), "repository identity")
	f.Func("kind", "optional record kind; repeat for multiple labels (required instructions always apply)", func(value string) error { kinds = append(kinds, value); return nil })
	purpose := f.String("purpose", "context", "consumer purpose")
	dest := f.String("destination", "local", "destination")
	tokens := f.Int("tokens", 32000, "available memory input room")
	revision := f.String("revision", "", "Git object ID")
	workspace := f.String("workspace-sha256", "", "workspace digest")
	taskClass := f.String("task-class", "", "task category")
	taskPhase := f.String("task-phase", "", "declared task phase (exact label)")
	binding := f.String("binding", "", "binding identity")
	capability := f.String("capability", "", "capability identity")
	task := f.String("task", "interactive", "task pin")
	run := generatedUUIDFlag(f, "run", "run pin")
	if err := f.Parse(args); err != nil {
		return core.Package{}, invalid(err.Error())
	}
	return s.Compile(ctx, core.CompileRequest{AdvisoryConflicts: *advisory, Entities: *entities, ErrorSignature: *signature, Kinds: kinds, Context: &core.ContextPins{Revision: *revision, WorkspaceSHA256: *workspace, TaskClass: *taskClass, TaskPhase: *taskPhase, BindingID: *binding, CapabilityID: *capability}, RequestID: uuid.NewString(), Scope: core.Scope{Repo: *repo, TaskID: *task, RunID: *run}, Query: strings.Join(f.Args(), " "), Purpose: *purpose, AvailableTokens: *tokens}, core.Destination{Name: *dest, AllowLocal: *dest == "local"})
}
func runTask(ctx context.Context, s runner.Store, args []string) (runner.Result, error) {
	var kinds []string
	f := flags("run")
	entities := entityFlags(f)
	var outputs []runner.OutputArtifact
	f.Func("artifact", "save a file fingerprint visible to hosted agents after the process exits (LABEL=PATH, repeat at most 16 times)", func(value string) error {
		label, path, ok := strings.Cut(value, "=")
		if !ok {
			return invalid("artifact requires LABEL=PATH")
		}
		outputs = append(outputs, runner.OutputArtifact{Label: label, Path: path})
		return nil
	})
	shareArtifacts := f.Bool("share-artifact-evidence", false, "compatibility flag, the fingerprint manifest is shared without file contents")
	f.Func("kind", "optional record kind; repeat for multiple labels (required instructions always apply)", func(value string) error { kinds = append(kinds, value); return nil })
	attempt := f.String("attempt-id", "", "existing host-observed attempt UUID")
	repo := f.String("repo", defaultRepo(), "repository identity")
	directory := f.String("dir", defaultRepo(), "working directory")
	prompt := f.String("prompt", "", "task prompt")
	promptFile := f.String("prompt-file", "", "read task text from a regular UTF-8 file instead of --prompt")
	query := f.String("query", "", "retrieval query (defaults to inline prompt for fresh compilation; file input stays separate)")
	advisory := f.Bool("advisory-conflicts", false, "include qualified competing advisory positions together; context retrieval only")
	signature := f.String("error-signature-sha256", "", "optional reviewed failure signature (SHA-256); a retrieval hint, not observed failure")
	semantic := f.Bool("semantic", false, "optional semantic index discovery")
	browse := f.Bool("browse", false, "browse an index without a query")
	offset := f.Int("offset", 0, "explicit ranked or browse page offset")
	index := f.Bool("index", false, "deliver compact context with declared native pull tools")
	reader := f.String("expansion-reader", "", "configured ordinary principal for index pulls")
	pullTool := f.String("pull-tool", "", "existing harness pull tool name")
	searchTool := f.String("search-tool", "", "existing harness search tool name")
	receipt := f.String("receipt-id", "", "execute this retained receipt instead of compiling")
	seal := f.String("seal", "", "expected seal of the retained receipt")
	carrier := f.String("carrier", "stdin", "input carrier")
	dest := f.String("destination", "local", "destination")
	tokens := f.Int("tokens", 32000, "available input room reserved for memory")
	timeout := f.Duration("timeout", 10*time.Minute, "process timeout")
	taskClass := f.String("task-class", "unknown", "comparable task category")
	taskPhase := f.String("task-phase", "", "declared task phase (exact label)")
	binding := f.String("binding", "", "execution binding identity")
	capability := f.String("capability", "unknown", "capability identity; distinct from binding")
	revision := f.String("revision", "", "declared repository revision")
	workspace := f.String("workspace-sha256", "", "declared dirty-workspace digest")
	task := f.String("task", "interactive", "task identity")
	run := generatedUUIDFlag(f, "run", "run identity")
	request := generatedUUIDFlag(f, "request-id", "compile and launch identity")
	if err := f.Parse(args); err != nil {
		return runner.Result{}, invalid(err.Error())
	}
	if f.NArg() == 0 {
		return runner.Result{}, invalid("run requires -- COMMAND ARGS...")
	}
	retainedRequested := false
	var hasPrompt, hasFile bool
	f.Visit(func(fl *flag.Flag) {
		hasPrompt = hasPrompt || fl.Name == "prompt"
		hasFile = hasFile || fl.Name == "prompt-file"
		if fl.Name == "receipt-id" || fl.Name == "seal" {
			retainedRequested = true
		}
	})
	if retainedRequested && (*receipt == "" || *seal == "") {
		return runner.Result{}, invalid("retained execution requires both --receipt-id and --seal")
	}
	if hasPrompt && hasFile {
		return runner.Result{}, invalid("run accepts only one of --prompt or --prompt-file")
	}
	if hasFile {
		text, err := readTaskFile(*promptFile, runner.MaxPromptBytes)
		if err != nil {
			return runner.Result{}, err
		}
		if strings.TrimSpace(text) == "" || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			return runner.Result{}, invalid("task file must contain nonempty UTF-8 without NUL bytes")
		}
		*prompt = text
	}
	// A selected task file goes to the child, never implicitly to the memory API.
	if *query == "" && !retainedRequested && !*browse && !hasFile && *signature == "" && len(*entities) == 0 {
		*query = *prompt
	}
	command := f.Args()
	if isOpenCodeCommand(command[0]) && *dest != "hosted" {
		return runner.Result{}, invalid("OpenCode must use --destination hosted; its provider is not a trusted local binding")
	}
	artifacts, err := dataDirectory()
	if err != nil {
		return runner.Result{}, err
	}
	req := runner.Request{AttemptID: *attempt, Compile: core.CompileRequest{AdvisoryConflicts: *advisory, Entities: *entities, ErrorSignature: *signature, Kinds: kinds, RequestID: *request, Scope: core.Scope{Repo: *repo, TaskID: *task, RunID: *run}, Query: *query, Purpose: "context", AvailableTokens: *tokens}, Destination: core.Destination{Name: *dest, AllowLocal: *dest == "local"}, Command: command, Directory: *directory, Carrier: *carrier, Prompt: *prompt, Timeout: *timeout, TaskClass: *taskClass, TaskPhase: *taskPhase, BindingID: *binding, CapabilityID: *capability, Revision: *revision, WorkspaceSHA256: *workspace, ArtifactDirectory: filepath.Join(artifacts, "runs")}
	if *index {
		req.Compile.Mode = "index"
	}
	req.Compile.Semantic = *semantic
	if *browse {
		req.Compile.BrowseOffset = offset
	} else {
		f.Visit(func(fl *flag.Flag) {
			if fl.Name == "offset" {
				req.Compile.PageOffset = offset
			}
		})
	}
	req.Compile.ExpansionReader = *reader
	if *pullTool != "" || *searchTool != "" {
		req.IndexTools = &runner.IndexTools{Pull: *pullTool, Search: *searchTool}
	}
	req.OutputArtifacts, req.ShareArtifactEvidence = outputs, *shareArtifacts
	if retainedRequested {
		req.Retained = &core.RunPackageRequest{ReceiptID: *receipt, Seal: *seal}
	}
	result, err := runner.Run(ctx, s, req, os.Stdout, os.Stderr)
	if err != nil && (core.Code(err) == "STORE_ERROR" || core.ContextEnded(err)) && result.ReceiptID != "" {
		err = &core.Error{Code: "RUN_FAILED", Message: "wrapped task failed; inspect process_state and the run artifact directory", Cause: err}
	}
	return result, err
}

// This catches known launchers and renamed symlinks, not arbitrary wrappers or
// their provider configuration. The operator still declares the destination.
func isOpenCodeCommand(command string) bool {
	knownName := func(path string) bool {
		switch strings.ToLower(filepath.Base(path)) {
		case "opencode", "opencode.exe":
			return true
		}
		return false
	}
	if knownName(command) {
		return true
	}
	path, err := exec.LookPath(command)
	if err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && knownName(resolved)
}
