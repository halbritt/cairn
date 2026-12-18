package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/buildinfo"
	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/outputbound"
	"github.com/halbritt/cairn/localapi"
	"github.com/halbritt/cairn/mcpapi"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpOptions struct {
	socket  string
	token   string
	harness string
	config  mcpapi.Config
	pins    core.ContextPins
}

func mcpFlags(f *flag.FlagSet) *mcpOptions {
	o := &mcpOptions{}
	f.StringVar(&o.socket, "socket", "", "Cairn Unix socket (required)")
	f.StringVar(&o.token, "token-file", "", "owner-only ordinary agent token (required)")
	f.StringVar(&o.config.Scope.Repo, "repo", "", "repository identity (required)")
	f.StringVar(&o.config.Scope.TaskID, "task", "", "host task identity (required unless --codex-thread)")
	f.StringVar(&o.config.Scope.RunID, "run", "", "host run identity (required unless --codex-thread)")
	f.BoolVar(&o.config.CodexThread, "codex-thread", false, "group searches by Codex tool-call thread metadata instead of --task/--run")
	f.IntVar(&o.config.AvailableTokens, "tokens", 16000, "memory input room per tool result")
	f.IntVar(&o.config.RecallWindowBytes, "recall-window-bytes", 0, "shared recall allowance per context window in UTF-8 bytes (256-1000000; 0 disables); search arguments may only lower it")
	f.IntVar(&o.config.MaxTokens, "max-tokens", 160000, "maximum explicit search input room and pull output; --tokens remains the default")
	f.IntVar(&o.config.OutputMaxBytes, "output-max-bytes", outputbound.DefaultOutputMaxBytes, "maximum bounded output bytes for non-strict tools (0 = unbounded)")
	f.StringVar(&o.config.SearchView, "search-view", "compact/1", "model-facing search presentation: compact/1 or full")
	f.StringVar(&o.config.ToolProfile, "tool-profile", "compact/2", "model-facing tool descriptions: compact/1 (search/pull), compact/2 (all tools), or full")
	f.BoolVar(&o.config.Documentarian, "documentarian", false, "expose campaign editorial tools on a session-bound messaging facade")
	f.StringVar(&o.config.EventsDir, "messaging-events-dir", "", "enable signed MCP inbox events and persist subscriptions in this owner-only directory")
	f.BoolVar(&o.config.Messaging, "messaging", false, "also expose session inbox tools (agents, send, inbox, ack, complete, renew, event status)")
	f.StringVar(&o.config.NativeSessionID, "native-session", "", "fixed native conversation ID for Claude, Muse or a legacy launcher (requires --messaging)")
	f.StringVar(&o.config.CoordinationStateRoot, "coordination-state-root", "", "coordination state directory for host-process session lookup (requires --messaging)")
	f.StringVar(&o.pins.Revision, "revision", "", "declared repository revision")
	f.StringVar(&o.pins.WorkspaceSHA256, "workspace-sha256", "", "declared workspace digest")
	f.StringVar(&o.pins.TaskClass, "task-class", "", "task category")
	f.StringVar(&o.pins.TaskPhase, "task-phase", "", "declared task phase (exact label)")
	f.StringVar(&o.pins.BindingID, "binding", "", "binding identity")
	f.StringVar(&o.pins.CapabilityID, "capability", "", "capability identity")
	f.StringVar(&o.harness, "client-harness", "", "optional harness label for session identity and client observations (codex, claude, opencode, hermes, agy, muse, other); never verified or inferred")
	return o
}

func (o *mcpOptions) validate(positional int) error {
	if positional != 0 || o.socket == "" || o.token == "" {
		return invalid("MCP requires --socket and --token-file and accepts no positional arguments")
	}
	if err := validateHarnessText(o.socket, o.token, o.config.CoordinationStateRoot); err != nil {
		return err
	}
	if o.config.CoordinationStateRoot != "" {
		absolute, err := filepath.Abs(o.config.CoordinationStateRoot)
		if err != nil {
			return err
		}
		o.config.CoordinationStateRoot = absolute
	}
	if o.harness != "" && !map[string]bool{"codex": true, "claude": true, "opencode": true, "hermes": true, "agy": true, "muse": true, "other": true}[o.harness] {
		return invalid("--client-harness must be one of codex, claude, opencode, hermes, agy, muse, other")
	}
	o.config.ClientHarness = o.harness
	if o.pins != (core.ContextPins{}) {
		o.config.Context = &o.pins
	}
	if o.config.OutputMaxBytes == 0 {
		o.config.UnboundedOutput = true
	}
	return o.config.Validate()
}

// declaration is what this MCP process reports about itself. The harness is
// only ever the explicitly configured label; absent configuration is unknown.
func (o *mcpOptions) declaration() localapi.ClientDiagnostics {
	harness := o.harness
	if harness == "" {
		harness = "unknown"
	}
	return localapi.ClientDiagnostics{Surface: "mcp", Harness: harness, RetrievalCapabilities: localapi.CurrentRetrievalCapabilities(), ReaderCapabilities: localapi.CurrentReaderCapabilities()}
}

func serveMCP(ctx context.Context, args []string) error {
	server, client, declared, o, err := buildMCPServer(args, nil, os.Stderr)
	if err != nil {
		return err
	}
	if client != nil {
		defer client.Close()
	}
	if o != nil && o.config.EventsDir != "" {
		return mcpapi.RunMessagingEvents(ctx, server, &mcp.StdioTransport{}, declared, o.config)
	}
	return server.Run(ctx, &mcp.StdioTransport{})
}

// buildMCPServer is `cairn mcp`. With --installation it serves what that
// installation record allows (see installationMCPServer); otherwise the flags
// configure it. A nil client means no API connection was opened.
func buildMCPServer(args []string, store *installation.Store, diagnostic io.Writer) (*mcp.Server, *localapi.Client, *localapi.Client, *mcpOptions, error) {
	f := flags("mcp")
	o := mcpFlags(f)
	id := f.String("installation", "", "installation ID: take the connection, harness and access from that installation record, with no other flag")
	if err := parseHarnessFlags(f, args, os.Stdout); err != nil {
		return nil, nil, nil, nil, err
	}
	installed := false
	f.Visit(func(option *flag.Flag) { installed = installed || option.Name == "installation" })
	if installed {
		return installationMCPServer(f, o, *id, store, diagnostic)
	}
	if err := o.validate(f.NArg()); err != nil {
		return nil, nil, nil, nil, err
	}
	resolveMCPOutputMax(f, o)
	o.config.ConfigureSessionIdentity(defaultCoordinationStateRoot)
	return startMCPServer(o, nil)
}

// startMCPServer opens the API client and builds the facade. A non-nil
// allowed list limits the tools to those names.
func startMCPServer(o *mcpOptions, allowed []string) (*mcp.Server, *localapi.Client, *localapi.Client, *mcpOptions, error) {
	client, err := localapi.NewClient(o.socket, o.token)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	// The facade declares itself once, at construction, so replacing the installed
	// executable never changes what an already running process reports.
	declared := client.WithDiagnostics(o.declaration())
	server, err := mcpapi.NewServer(declared, o.config)
	if err != nil {
		client.Close()
		return nil, nil, nil, nil, err
	}
	if allowed != nil {
		server.AddReceivingMiddleware(allowTools(allowed))
	}
	return server, client, declared, o, nil
}

// installationToolNames is what each installation access level may use. Each
// level is a list of the tools it allows, so a tool added to the facade later
// is offered to no installation until it is added here.
func installationToolNames(access installation.Access) []string {
	switch access {
	case installation.AccessReadOnly:
		return slices.Clone(connectReadOnlyTools)
	case installation.AccessMemory:
		return slices.Clone(mcpMemoryToolNames)
	case installation.AccessMessaging:
		return append(slices.Clone(mcpMemoryToolNames), mcpMessagingToolNames...)
	}
	return []string{}
}

// allowTools hides every other tool from tools/list and refuses to call it,
// as the server refuses a tool it does not have.
func allowTools(names []string) mcp.Middleware {
	allowed := map[string]bool{}
	for _, name := range names {
		allowed[name] = true
	}
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/call" {
				if call, ok := req.(*mcp.CallToolRequest); !ok || call.Params == nil || !allowed[call.Params.Name] {
					name := ""
					if ok && call.Params != nil {
						name = call.Params.Name
					}
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("unknown tool %q", name)}
				}
			}
			result, err := next(ctx, method, req)
			if listed, ok := result.(*mcp.ListToolsResult); ok && err == nil && method == "tools/list" {
				kept := make([]*mcp.Tool, 0, len(listed.Tools))
				for _, tool := range listed.Tools {
					if tool != nil && allowed[tool.Name] {
						kept = append(kept, tool)
					}
				}
				listed.Tools = kept
			}
			return result, err
		}
	}
}

// installationMCPServer is `cairn mcp --installation ID`. The record alone
// sets the socket, token file, collection, harness label and access; no
// other flag is accepted. A missing, damaged, pending or off record serves no
// tools and says why on diagnostic, so the harness keeps working without
// Cairn, and nothing falls back to another profile or installation.
func installationMCPServer(f *flag.FlagSet, o *mcpOptions, id string, store *installation.Store, diagnostic io.Writer) (*mcp.Server, *localapi.Client, *localapi.Client, *mcpOptions, error) {
	var extra []string
	f.Visit(func(option *flag.Flag) {
		if option.Name != "installation" {
			extra = append(extra, "--"+option.Name)
		}
	})
	if len(extra) > 0 || f.NArg() != 0 {
		return nil, nil, nil, nil, invalid("cairn mcp --installation takes every setting from the installation record; remove " + strings.Join(append(extra, f.Args()...), " "))
	}
	if !installation.ValidID(id) {
		return nil, nil, nil, nil, invalid("--installation needs an installation ID (lowercase letters, digits, '-' and '_'), as the plugin's MCP command names it")
	}
	none := func(format string, args ...any) (*mcp.Server, *localapi.Client, *localapi.Client, *mcpOptions, error) {
		if diagnostic != nil {
			fmt.Fprintf(diagnostic, "cairn mcp: "+format+"; serving no Cairn tools\n", args...)
		}
		return mcp.NewServer(&mcp.Implementation{Name: "cairn", Version: buildinfo.Read().Label()}, nil), nil, nil, nil, nil
	}
	if store == nil {
		var err error
		if store, err = installation.DefaultStore(); err != nil {
			return none("cannot find Cairn's installation records (%v); set HOME or CAIRN_HOME as the installer did", err)
		}
	}
	rec, err := store.Load(id)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return none("installation %s has no record in %s; reinstall the plugin with 'cairn plugin install', or remove it", id, store.Dir)
	case err != nil:
		return none("installation record %s is damaged (%v); reinstall the plugin with 'cairn plugin install'", id, err)
	case rec.State == installation.StatePending:
		return none("installation %s is pending until 'cairn plugin switch %s' turns it on", id, rec.Harness)
	case rec.State == installation.StateOff:
		return none("installation %s is off until 'cairn plugin switch %s' turns it on again", id, rec.Harness)
	case !rec.IsActive():
		return none("installation %s is not active", id)
	}
	if err := rec.Validate(); err != nil {
		return none("installation record %s is damaged (%v); reinstall the plugin with 'cairn plugin install'", id, err)
	}
	o.socket = rec.Connection.Socket
	o.token = rec.Connection.TokenFile
	o.harness = string(rec.Harness)
	o.config.Scope = core.Scope{Repo: rec.Connection.Collection}
	o.config.Messaging = rec.Access == installation.AccessMessaging
	switch rec.Harness {
	case installation.HarnessCodex:
		o.config.CodexThread = true
	default:
		// One task and run per MCP process, as the harness launchers do.
		run := uuid.NewString()
		o.config.Scope.TaskID, o.config.Scope.RunID = string(rec.Harness)+"/"+run, run
	}
	if o.config.Messaging && rec.Harness == installation.HarnessAgy {
		// Antigravity has no session ID in tool calls: the server finds its
		// session from the host process in the coordination state root, which
		// holds one directory per binding. Only the record's own binding is
		// searched, so another installation's session cannot match.
		if rec.StateDir != "" && filepath.Base(rec.StateDir) == rec.Binding {
			o.config.CoordinationStateRoot = filepath.Dir(rec.StateDir)
			o.config.CoordinationBinding = rec.Binding
		} else if diagnostic != nil {
			fmt.Fprintf(diagnostic, "cairn mcp: installation %s state_dir does not end in its binding %q; the inbox tools cannot find this session\n", id, rec.Binding)
		}
	}
	if err := o.validate(0); err != nil {
		return nil, nil, nil, nil, err
	}
	resolveMCPOutputMax(f, o)
	// No default state root: only the record's own may be used.
	o.config.ConfigureSessionIdentity(nil)
	return startMCPServer(o, installationToolNames(rec.Access))
}

func resolveMCPOutputMax(f *flag.FlagSet, o *mcpOptions) {
	outputMaxSet := false
	f.Visit(func(option *flag.Flag) {
		if option.Name == "output-max-bytes" {
			outputMaxSet = true
		}
	})
	if !outputMaxSet {
		resolved := outputbound.ResolveMaxBytes(-1, "CAIRN_MCP_OUTPUT_MAX_BYTES", "CAIRN_TOOL_OUTPUT_MAX_BYTES")
		o.config.OutputMaxBytes = resolved
		o.config.UnboundedOutput = resolved == 0
	} else if outputbound.ResolveMaxBytes(o.config.OutputMaxBytes, "CAIRN_MCP_OUTPUT_MAX_BYTES") == 0 {
		o.config.OutputMaxBytes = 0
		o.config.UnboundedOutput = true
	}
}

func defaultCoordinationStateRoot() string {
	var base string
	if configured := os.Getenv("CAIRN_HOME"); configured != "" {
		abs, err := filepath.Abs(configured)
		if err != nil {
			return ""
		}
		base = abs
	} else if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		base = filepath.Join(xdg, "cairn")
	} else {
		dir, err := dataDirectory()
		if err != nil {
			return ""
		}
		base = dir
	}
	root := filepath.Join(base, "coordination", "state")
	if !filepath.IsAbs(root) {
		return ""
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ""
	}
	return root
}
