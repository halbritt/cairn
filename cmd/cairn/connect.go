package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/halbritt/cairn/internal/statefile"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

const connectHelp = `Usage:
  cairn connect preview --client codex|claude --home DIR [--project DIR]
      (--practice ROOT --role seed|recall | --profile NAME --collection NAME)
      [--tools memory|read-only]
  cairn connect apply --state-dir DIR --plan PLAN_ID
  cairn connect undo --state-dir DIR (--receipt RECEIPT_ID | --all)
  cairn connect status --state-dir DIR [--repair]
  cairn connect verify --state-dir DIR --receipt RECEIPT_ID --stage probe
  cairn connect verify --state-dir DIR --receipt RECEIPT_ID --stage open --seed cli
  cairn connect verify --state-dir DIR --challenge CHALLENGE_ID --stage check
      --answer FILE|- [--client-evidence FILE]

Connect one client home to Cairn's memory facade, with an explicit preview,
apply, verify and undo. Preview reads the selected client file and writes an
owner-only plan with a redacted minimal diff, shadowing and duplicate findings
and a repair for each blocking finding. Apply changes only that file, and only
when it still holds the previewed bytes; it keeps a private backup. A second
apply of the same entry changes zero bytes and reports the receipt that
installed it, whose verify and undo commands stay valid. Undo restores the
backup only while the file still holds the bytes that apply installed.

The entry launches the resolved, hashed cairn that ran preview. With
--practice it must be the manifest's binary (same SHA-256); the manifest path
itself is never executed.

Supported targets:
  codex   user scope, DIR/config.toml for CODEX_HOME=DIR (--home is required;
          there is no implicit default home)
  claude  project scope, PROJECT/.mcp.json; DIR is the directory holding
          .claude.json (HOME or CLAUDE_CONFIG_DIR), inspected read-only

Refused, with the existing alternative: Claude user or local scope (use
claude-config with claude mcp add-json), OpenCode, Agy, Hermes, Muse and the
Windows plugins (use their generators or guides), and messaging or
documentarian facades (use codex-config or claude-config and merge manually).
For messaging, apply's data.messaging lists the steps that move a profile
connection to cairn plugin install with the same profile and collection.

Tools: memory serves the ten memory tools; read-only lists seven of them in the
Codex allowlist (no cairn_remember, cairn_edit or cairn_assess). Claude Code
has no generated allowlist, so read-only is not enforced there and preview says
so. The facade serves the memory tools in both cases.

Verify reports five stages separately: generated, applied, server_responding,
client_seen and exact_recall. The probe launches the installed command itself;
it proves the server answers, never that a client connected. client_seen and
whole-pull recall need client evidence (a Claude Code session or Codex rollout
transcript from the recall home); without it those stages are reported
unverified. A pasted answer, a scope label or server records alone never
establish them.

State lives in the practice root's connect directory, or CAIRN_HOME/connect
for --profile. Connect never reads a token, restarts a client, or edits global
settings.`

type connectFinding struct {
	Severity string `json:"severity"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Repair   string `json:"repair,omitempty"`
}

type connectSource struct {
	Kind       string `json:"kind"`
	Root       string `json:"root,omitempty"`
	Role       string `json:"role,omitempty"`
	Profile    string `json:"profile"`
	Collection string `json:"collection"`
	Socket     string `json:"socket"`
	TokenFile  string `json:"token_file"`
	PracticeID string `json:"practice_id,omitempty"`
	APIBuild   string `json:"api_build,omitempty"`
}

type connectDiff struct {
	UnchangedLines int      `json:"unchanged_lines"`
	Removed        []string `json:"removed"`
	Added          []string `json:"added"`
}

type connectPlan struct {
	Schema      string           `json:"schema"`
	PlanID      string           `json:"plan_id"`
	CreatedAt   time.Time        `json:"created_at"`
	StateDir    string           `json:"state_dir"`
	Client      string           `json:"client"`
	Home        string           `json:"home"`
	Project     string           `json:"project,omitempty"`
	Target      string           `json:"target"`
	Source      connectSource    `json:"source"`
	Tools       string           `json:"tools"`
	Allowlist   []string         `json:"allowlist"`
	ServedTools []string         `json:"served_tools"`
	Command     []string         `json:"command"`
	Executable  string           `json:"executable_sha256"`
	EntrySHA256 string           `json:"entry_sha256"`
	Before      connectFileState `json:"before"`
	After       connectFileState `json:"after"`
	Changed     bool             `json:"changed"`
	Findings    []connectFinding `json:"findings"`
	Diff        connectDiff      `json:"diff"`
}

type connectReceipt struct {
	Schema      string           `json:"schema"`
	ReceiptID   string           `json:"receipt_id"`
	PlanID      string           `json:"plan_id"`
	AppliedAt   time.Time        `json:"applied_at"`
	Client      string           `json:"client"`
	Home        string           `json:"home"`
	Project     string           `json:"project,omitempty"`
	Target      string           `json:"target"`
	Source      connectSource    `json:"source"`
	Tools       string           `json:"tools"`
	Allowlist   []string         `json:"allowlist"`
	ServedTools []string         `json:"served_tools"`
	Command     []string         `json:"command"`
	Executable  string           `json:"executable_sha256"`
	EntrySHA256 string           `json:"entry_sha256"`
	Before      connectFileState `json:"before"`
	After       connectFileState `json:"after"`
	Changed     bool             `json:"changed"`
	Backup      string           `json:"backup,omitempty"`
}

type connectUndone struct {
	Schema    string    `json:"schema"`
	ReceiptID string    `json:"receipt_id"`
	UndoneAt  time.Time `json:"undone_at"`
	Restored  string    `json:"restored"`
}

const (
	connectPlanSchema    = "cairn.connect-plan/1"
	connectReceiptSchema = "cairn.connect-receipt/1"
	connectUndoneSchema  = "cairn.connect-undone/1"
)

var connectReadOnlyTools = []string{"cairn_search", "cairn_pull", "cairn_pull_evidence", "cairn_prepare_note", "cairn_history", "cairn_assessments", "cairn_client_info"}

// connectExecutable is the Cairn executable a generated entry launches.
var connectExecutable = os.Executable

func connectCommand(ctx context.Context, args []string, input io.Reader) (any, error) {
	if len(args) == 0 || isHelpFlag(args[0]) || args[0] == "help" {
		return commandHelp(connectHelp), nil
	}
	switch args[0] {
	case "preview":
		return connectPreview(ctx, args[1:])
	case "apply":
		return connectApply(ctx, args[1:])
	case "undo":
		return connectUndo(args[1:])
	case "status":
		return connectStatus(args[1:])
	case "verify":
		return connectVerify(ctx, args[1:], input)
	}
	return nil, invalid("unknown connect operation " + fmt.Sprintf("%q", args[0]) + "; use cairn connect --help")
}

func parseConnectFlags(f *flag.FlagSet, args []string) (bool, error) {
	f.SetOutput(io.Discard)
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return true, nil
		}
		return false, invalid(err.Error())
	}
	if f.NArg() != 0 {
		return false, invalid("connect takes no positional arguments after the operation")
	}
	return false, nil
}

type connectInputs struct {
	Client, Home, Project, Practice, Role, Profile, Repo, Tools string
}

// connectResolved is everything derived from the inputs, recomputed at
// preview and again at apply.
type connectResolved struct {
	Inputs    connectInputs
	StateDir  string
	Source    connectSource
	Target    string
	Base      string
	Label     string
	Allowlist []string
	Served    []string
	Command   []string
	// ExecutableSHA256 is the digest of the resolved executable the entry
	// launches; for a practice root it equals the manifest's binary_sha256.
	ExecutableSHA256 string
	Entry            string
	Expected         map[string]any
}

func resolveConnect(ctx context.Context, in connectInputs) (connectResolved, error) {
	return resolveConnectReady(ctx, in, true)
}

// resolveConnectReady derives the entry; ready also requires the practice run
// to report ready. Verify passes false so an unavailable API is reported at
// the server_responding stage instead of here.
func resolveConnectReady(ctx context.Context, in connectInputs, ready bool) (connectResolved, error) {
	r := connectResolved{Inputs: in}
	practiceBinarySHA256 := ""
	switch in.Client {
	case "codex", "claude":
	case "":
		return r, invalid("--client is required (codex or claude)")
	case "opencode":
		return r, invalid("connect does not edit OpenCode configuration; use cairn opencode-config or cairn opencode-install as described in docs/mcp/opencode.md")
	case "agy", "hermes", "muse", "windows":
		return r, invalid("connect does not edit " + in.Client + " configuration; follow its guide under docs/mcp/")
	default:
		return r, invalid("--client must be codex or claude")
	}
	home, err := connectAbsolute("--home", in.Home)
	if err != nil {
		return r, err
	}
	r.Inputs.Home = home
	if in.Project != "" {
		project, err := connectAbsolute("--project", in.Project)
		if err != nil {
			return r, err
		}
		r.Inputs.Project = project
		if err := checkConnectBaseDir("--project", project); err != nil {
			return r, err
		}
	}
	if err := checkConnectBaseDir("--home", home); err != nil {
		return r, err
	}
	if in.Client == "claude" && r.Inputs.Project == "" {
		return r, invalid("claude connects project scope only; pass --project DIR (user and local scope: use claude-config with claude mcp add-json)")
	}
	var runLabel string
	switch {
	case in.Practice != "" && in.Profile != "":
		return r, invalid("choose --practice or --profile, not both")
	case in.Practice != "":
		root, err := connectAbsolute("--practice", in.Practice)
		if err != nil {
			return r, err
		}
		r.Inputs.Practice = root
		if in.Repo != "" {
			return r, invalid("--collection comes from the practice manifest; omit it with --practice")
		}
		manifest, err := loadPracticeChecked(root, ready)
		if err != nil {
			return r, err
		}
		if ready {
			if err := practiceReady(ctx, root, manifest); err != nil {
				return r, err
			}
		}
		if in.Role != "seed" && in.Role != "recall" {
			return r, invalid("--role must be seed or recall with --practice")
		}
		profile, _ := manifest.profile(in.Role)
		r.Source = connectSource{Kind: "practice", Root: root, Role: in.Role, Profile: profile.Name, Collection: manifest.Collection,
			Socket: manifest.Socket, TokenFile: profile.TokenFile, PracticeID: manifest.PracticeID, APIBuild: manifest.APIBuild}
		r.StateDir = filepath.Join(root, "connect")
		runLabel = manifest.PracticeID
		practiceBinarySHA256 = manifest.BinarySHA256
	case in.Profile != "":
		if in.Role != "" {
			return r, invalid("--role applies only with --practice")
		}
		if !practiceProfilePattern.MatchString(in.Profile) {
			return r, invalid("--profile must be a local profile name")
		}
		if strings.TrimSpace(in.Repo) == "" {
			return r, invalid("--collection (the one the profile was created with) is required with --profile")
		}
		cairnHome, err := dataDirectory()
		if err != nil {
			return r, err
		}
		if err := checkConnectPrivateDir("CAIRN_HOME", cairnHome); err != nil {
			return r, err
		}
		token := filepath.Join(cairnHome, "event-profiles", in.Profile+".token")
		if ready {
			if err := checkTokenFileShape("profile token file", token); err != nil {
				return r, err
			}
		}
		r.Source = connectSource{Kind: "profile", Profile: in.Profile, Collection: in.Repo, Socket: filepath.Join(cairnHome, "api.sock"), TokenFile: token}
		r.StateDir = filepath.Join(cairnHome, "connect")
		runLabel = in.Client
	default:
		return r, invalid("choose a practice root (--practice ROOT --role seed|recall) or a profile (--profile NAME --collection NAME)")
	}
	switch in.Tools {
	case "":
		r.Inputs.Tools = "memory"
		if in.Role == "recall" {
			r.Inputs.Tools = "read-only"
		}
	case "memory", "read-only":
	case "messaging", "documentarian":
		return r, invalid("connect configures memory facades only; for " + in.Tools + " use codex-config or claude-config and merge the entry manually")
	default:
		return r, invalid("--tools must be memory or read-only")
	}
	r.Served = slices.Clone(mcpMemoryToolNames)
	if in.Client == "codex" {
		r.Allowlist = slices.Clone(mcpMemoryToolNames)
		if r.Inputs.Tools == "read-only" {
			r.Allowlist = slices.Clone(connectReadOnlyTools)
		}
	}
	mcpArgs := []string{"--socket", r.Source.Socket, "--token-file", r.Source.TokenFile, "--repo", r.Source.Collection}
	switch {
	case in.Client == "codex" && in.Role != "seed":
		mcpArgs = append(mcpArgs, "--codex-thread")
	case in.Role == "seed":
		mcpArgs = append(mcpArgs, "--task", "connect-seed", "--run", runLabel)
	case in.Role == "recall":
		mcpArgs = append(mcpArgs, "--task", "connect-recall", "--run", runLabel)
	default:
		mcpArgs = append(mcpArgs, "--task", "connect", "--run", runLabel)
	}
	mcpArgs = append(mcpArgs, "--client-harness", in.Client)
	f := flags("connect")
	o := mcpFlags(f)
	if err := f.Parse(mcpArgs); err != nil {
		return r, invalid(err.Error())
	}
	if err := o.validate(f.NArg()); err != nil {
		return r, err
	}
	executable, err := connectExecutable()
	if err != nil {
		return r, installationError("Cairn executable", err)
	}
	executable, r.ExecutableSHA256, err = verifyBinaryFile("Cairn executable", executable)
	if err != nil {
		return r, err
	}
	if r.Source.Kind == "practice" && r.ExecutableSHA256 != practiceBinarySHA256 {
		return r, invalid("this cairn executable is not the practice binary (its digest differs from the manifest's binary_sha256); run connect with the practice package's cairn")
	}
	if r.Command, err = o.command(executable); err != nil {
		return r, err
	}
	if in.Client == "codex" {
		r.Base, r.Target, r.Label = home, filepath.Join(home, "config.toml"), "Codex configuration"
		r.Entry, err = renderCodexEntry(r.Command, r.Allowlist)
		r.Expected = codexExpectedEntry(r.Command, r.Allowlist)
	} else {
		for _, arg := range r.Command {
			if strings.Contains(arg, "${") {
				return r, invalid("Claude configuration requires arguments without environment expansion (${)")
			}
		}
		r.Base, r.Target, r.Label = r.Inputs.Project, filepath.Join(r.Inputs.Project, ".mcp.json"), "Claude project configuration"
		r.Entry, err = renderClaudeEntry(r.Command, "")
		r.Expected = claudeExpectedEntry(r.Command)
	}
	return r, err
}

// planFor inspects the target and computes the edit and findings.
func (r connectResolved) planFor() (clientTarget, []byte, []connectFinding, error) {
	before, err := inspectClientTarget(r.Label, r.Base, r.Target)
	if err != nil {
		return before, nil, nil, err
	}
	var after []byte
	var findings []connectFinding
	if r.Inputs.Client == "codex" {
		after, err = spliceCodexConfig(r.Label+" "+r.Target, before.Data, r.Entry, r.Expected)
		findings = inspectCodex(r.Inputs.Home, r.Inputs.Project, before.Data)
	} else {
		after, err = spliceClaudeConfig(r.Label+" "+r.Target, before.Data, r.Command)
		findings = inspectClaude(r.Inputs.Home, r.Inputs.Project, before.Data)
		if r.Inputs.Tools == "read-only" {
			findings = append(findings, connectFinding{Severity: "warn", Code: "ROLE_NOT_ENFORCED",
				Message: "Claude Code has no generated allowlist; all ten served memory tools stay available, including cairn_remember, cairn_edit and cairn_assess",
				Repair:  "deny those tools in the client's own permission settings if the role must be read-only"})
		}
	}
	if err != nil {
		return before, nil, findings, err
	}
	return before, after, findings, nil
}

func blockingFindings(findings []connectFinding) []connectFinding {
	blocks := []connectFinding{}
	for _, finding := range findings {
		if finding.Severity == "block" {
			blocks = append(blocks, finding)
		}
	}
	return blocks
}

func blockedError(blocks []connectFinding) error {
	parts := make([]string, len(blocks))
	for i, block := range blocks {
		parts[i] = block.Code + ": " + block.Message + " (repair: " + block.Repair + ")"
	}
	return invalid("connect is blocked: " + strings.Join(parts, "; "))
}

func ensureConnectState(stateDir string) error {
	if err := ensureConnectPrivateDir("connect state directory", stateDir); err != nil {
		return err
	}
	for _, kind := range []string{"plans", "receipts", "pending", "backups", "challenges"} {
		if err := ensureConnectPrivateDir("connect state directory", filepath.Join(stateDir, kind)); err != nil {
			return err
		}
	}
	return nil
}

func connectPreview(ctx context.Context, args []string) (any, error) {
	f := flags("connect preview")
	var in connectInputs
	f.StringVar(&in.Client, "client", "", "client to connect: codex or claude")
	f.StringVar(&in.Home, "home", "", "client home: CODEX_HOME for codex; the directory holding .claude.json for claude")
	f.StringVar(&in.Project, "project", "", "project directory (required for claude; checked for a shadowing project layer for codex)")
	f.StringVar(&in.Practice, "practice", "", "retained practice root (cairn.practice/1)")
	f.StringVar(&in.Role, "role", "", "practice role: seed or recall")
	f.StringVar(&in.Profile, "profile", "", "local profile name under CAIRN_HOME")
	collectionName := collectionFlag(f, "the collection the profile was created with (with --profile)")
	f.StringVar(&in.Tools, "tools", "", "memory or read-only (default memory; read-only for the recall role)")
	if help, err := parseConnectFlags(f, args); help || err != nil {
		if help {
			return commandHelp(connectHelp), nil
		}
		return nil, err
	}
	var err error
	if in.Repo, err = collectionName(); err != nil {
		return nil, err
	}
	r, err := resolveConnect(ctx, in)
	if err != nil {
		return connectPreviewRefusal(in, nil, err)
	}
	before, after, findings, err := r.planFor()
	if err != nil {
		return connectPreviewRefusal(in, findings, err)
	}
	plan := connectPlan{Schema: connectPlanSchema, PlanID: newConnectID(), CreatedAt: time.Now().UTC(), StateDir: r.StateDir,
		Client: in.Client, Home: r.Inputs.Home, Project: r.Inputs.Project, Target: r.Target, Source: r.Source, Tools: r.Inputs.Tools,
		Allowlist: r.Allowlist, ServedTools: r.Served, Command: r.Command, Executable: r.ExecutableSHA256, EntrySHA256: sha256Hex([]byte(r.Entry)), Before: before.state(),
		After: clientTarget{Data: after, SHA256: sha256Hex(after), Mode: modeAfter(before)}.state(), Changed: string(after) != string(before.Data) || before.Absent,
		Findings: findings, Diff: redactedDiff(before.Data, after)}
	if blocks := blockingFindings(findings); len(blocks) > 0 {
		return plan, blockedError(blocks)
	}
	if err := ensureConnectState(r.StateDir); err != nil {
		return nil, err
	}
	path, _ := connectStatePath(r.StateDir, "plans", plan.PlanID, ".json")
	if err := writeConnectStateFile(path, plan); err != nil {
		return nil, err
	}
	next := "cairn connect apply --state-dir " + r.StateDir + " --plan " + plan.PlanID
	if !plan.Changed {
		next += " (records that the entry is already installed; changes zero bytes)"
	}
	return map[string]any{"plan": plan, "next": next}, nil
}

// connectPreviewRefusal reports every group- or world-writable path that
// preview checks in one pass, so a home made under umask 002 needs one round
// of chmod commands rather than one preview per path. Nothing is changed.
func connectPreviewRefusal(in connectInputs, findings []connectFinding, err error) (any, error) {
	data := map[string]any{}
	if findings != nil {
		data["findings"] = findings
	}
	var writable *connectWritableError
	if !errors.As(err, &writable) {
		if len(data) == 0 {
			return nil, err
		}
		return data, err
	}
	var paths []string
	absolute := func(path string) string {
		if path == "" {
			return ""
		}
		if abs, err := filepath.Abs(path); err == nil {
			return abs
		}
		return ""
	}
	home, project := absolute(in.Home), absolute(in.Project)
	paths = append(paths, project, home)
	switch in.Client {
	case "codex":
		if home != "" {
			paths = append(paths, filepath.Join(home, "config.toml"))
		}
	case "claude":
		if project != "" {
			paths = append(paths, filepath.Join(project, ".mcp.json"))
		}
	}
	if executable, err := connectExecutable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(executable); err == nil {
			paths = append(paths, resolved)
		}
	}
	paths = append(paths, writable.path)
	repairs := connectWritableRepairs(paths)
	data["repairs"] = repairs
	return data, invalid("connect preview refused group- or world-writable paths that you own. Run these commands, then run the preview again: " +
		strings.Join(repairs, "; "))
}

func modeAfter(before clientTarget) fs.FileMode {
	if before.Absent {
		return 0o600
	}
	return before.Mode
}

func loadConnectPlan(stateDir, id string) (connectPlan, error) {
	var plan connectPlan
	path, err := connectStatePath(stateDir, "plans", id, ".json")
	if err != nil {
		return plan, err
	}
	if err := readConnectStateFile(path, &plan); err != nil {
		return plan, err
	}
	if plan.Schema != connectPlanSchema || plan.PlanID != id || plan.StateDir != stateDir {
		return plan, invalid("plan " + id + " does not belong to this state directory")
	}
	return plan, nil
}

func loadConnectReceipt(stateDir, id string) (connectReceipt, error) {
	var receipt connectReceipt
	path, err := connectStatePath(stateDir, "receipts", id, ".json")
	if err != nil {
		return receipt, err
	}
	if err := readConnectStateFile(path, &receipt); err != nil {
		return receipt, err
	}
	if receipt.Schema != connectReceiptSchema || receipt.ReceiptID != id {
		return receipt, invalid("receipt " + id + " is not a valid connect receipt")
	}
	return receipt, nil
}

func connectStateDirFlag(f *flag.FlagSet) *string {
	return f.String("state-dir", "", "connect state directory printed by preview (required)")
}

func checkedStateDir(path string) (string, error) {
	absolute, err := connectAbsolute("--state-dir", path)
	if err != nil {
		return "", err
	}
	return absolute, checkConnectPrivateDir("connect state directory", absolute)
}

func lockConnectState(stateDir string) (func(), error) {
	return lockOwnedPath(filepath.Join(stateDir, "connect.lock"), "connect", 15*time.Second)
}

func connectApply(ctx context.Context, args []string) (any, error) {
	f := flags("connect apply")
	stateFlag := connectStateDirFlag(f)
	planID := f.String("plan", "", "plan identifier printed by preview")
	if help, err := parseConnectFlags(f, args); help || err != nil {
		if help {
			return commandHelp(connectHelp), nil
		}
		return nil, err
	}
	stateDir, err := checkedStateDir(*stateFlag)
	if err != nil {
		return nil, err
	}
	unlock, err := lockConnectState(stateDir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	plan, err := loadConnectPlan(stateDir, *planID)
	if err != nil {
		return nil, err
	}
	in := connectInputs{Client: plan.Client, Home: plan.Home, Project: plan.Project, Tools: plan.Tools}
	if plan.Source.Kind == "practice" {
		in.Practice, in.Role = plan.Source.Root, plan.Source.Role
	} else {
		in.Profile, in.Repo = plan.Source.Profile, plan.Source.Collection
	}
	r, err := resolveConnect(ctx, in)
	if err != nil {
		return nil, err
	}
	if r.StateDir != stateDir || r.Target != plan.Target || r.Source != plan.Source || !slices.Equal(r.Command, plan.Command) ||
		!slices.Equal(r.Allowlist, plan.Allowlist) || r.ExecutableSHA256 != plan.Executable || sha256Hex([]byte(r.Entry)) != plan.EntrySHA256 {
		return nil, connectConflict("the plan no longer matches the current inputs (executable, practice root or profile changed); preview again")
	}
	before, after, findings, err := r.planFor()
	if err != nil {
		return nil, err
	}
	if before.state() != plan.Before {
		return nil, connectConflict(r.Label + " " + r.Target + " changed since it was previewed; preview again")
	}
	if sha256Hex(after) != plan.After.SHA256 {
		return nil, connectConflict("the computed edit differs from the preview; preview again")
	}
	if blocks := blockingFindings(findings); len(blocks) > 0 {
		return nil, blockedError(blocks)
	}
	if !plan.Changed {
		return repeatApply(stateDir, plan)
	}
	receipt := connectReceipt{Schema: connectReceiptSchema, ReceiptID: newConnectID(), PlanID: plan.PlanID, AppliedAt: time.Now().UTC(),
		Client: plan.Client, Home: plan.Home, Project: plan.Project, Target: plan.Target, Source: plan.Source, Tools: plan.Tools,
		Allowlist: plan.Allowlist, ServedTools: plan.ServedTools, Command: plan.Command, Executable: plan.Executable, EntrySHA256: plan.EntrySHA256,
		Before: plan.Before, After: plan.After, Changed: plan.Changed}
	if !before.Absent {
		backup, _ := connectStatePath(stateDir, "backups", receipt.ReceiptID, ".orig")
		if err := writeConnectBackup(backup, before.Data); err != nil {
			return nil, err
		}
		receipt.Backup = backup
	}
	// The receipt is written before the file changes. State is always derived
	// from the file's bytes, so a receipt whose install failed reads as
	// not_installed rather than installed.
	receiptPath, _ := connectStatePath(stateDir, "receipts", receipt.ReceiptID, ".json")
	if err := writeConnectStateFile(receiptPath, receipt); err != nil {
		return nil, err
	}
	if err := installClientTarget(stateDir, r.Label, r.Base, before, after, receipt.ReceiptID); err != nil {
		return map[string]any{"receipt": receipt, "state": "not_installed"}, err
	}
	return applyResult(stateDir, receipt, true, "installed"), nil
}

func applyResult(stateDir string, receipt connectReceipt, changed bool, state string) map[string]any {
	next := []string{
		"restart or start a fresh session of the selected client from this home; already running sessions keep their old configuration",
		"cairn connect verify --state-dir " + stateDir + " --receipt " + receipt.ReceiptID + " --stage probe",
	}
	if receipt.Changed {
		next = append(next, "undo: cairn connect undo --state-dir "+stateDir+" --receipt "+receipt.ReceiptID)
	} else {
		next = append(next, "undo: nothing to restore; connect did not write this entry")
	}
	return map[string]any{"receipt": receipt, "changed": changed, "state": state, "next": next,
		"messaging": connectMessaging(stateDir, receipt)}
}

// repeatApply handles a plan whose file already holds the generated entry. It
// writes nothing. When a receipt in this state directory installed exactly
// these bytes, that receipt stays the one to verify and undo. Otherwise the
// entry was put there by something else: a no-change receipt records it for
// verification, with nothing for undo to restore.
func repeatApply(stateDir string, plan connectPlan) (any, error) {
	receipts, err := listConnectReceipts(stateDir)
	if err != nil {
		return nil, err
	}
	for _, existing := range receipts {
		if !existing.Changed || existing.Target != plan.Target || existing.After != plan.After || existing.EntrySHA256 != plan.EntrySHA256 ||
			existing.Source != plan.Source || existing.Executable != plan.Executable || !slices.Equal(existing.Command, plan.Command) {
			continue
		}
		if state, _, err := receiptState(stateDir, existing); err == nil && state == "installed" {
			return applyResult(stateDir, existing, false, "already_installed"), nil
		}
	}
	receipt := connectReceipt{Schema: connectReceiptSchema, ReceiptID: newConnectID(), PlanID: plan.PlanID, AppliedAt: time.Now().UTC(),
		Client: plan.Client, Home: plan.Home, Project: plan.Project, Target: plan.Target, Source: plan.Source, Tools: plan.Tools,
		Allowlist: plan.Allowlist, ServedTools: plan.ServedTools, Command: plan.Command, Executable: plan.Executable, EntrySHA256: plan.EntrySHA256,
		Before: plan.Before, After: plan.After, Changed: false}
	path, _ := connectStatePath(stateDir, "receipts", receipt.ReceiptID, ".json")
	if err := writeConnectStateFile(path, receipt); err != nil {
		return nil, err
	}
	return applyResult(stateDir, receipt, false, "present_unmanaged"), nil
}

func writeConnectBackup(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return invalid("connect backup " + path + ": " + err.Error())
	}
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return invalid("connect backup " + path + ": " + err.Error())
	}
	return statefile.SyncDir(filepath.Dir(path))
}

func receiptBase(receipt connectReceipt) (string, string) {
	if receipt.Client == "codex" {
		return receipt.Home, "Codex configuration"
	}
	return receipt.Project, "Claude project configuration"
}

// receiptState derives a receipt's state from the target's current bytes.
func receiptState(stateDir string, receipt connectReceipt) (string, clientTarget, error) {
	undone, _ := connectStatePath(stateDir, "receipts", receipt.ReceiptID, ".undone.json")
	if _, err := os.Lstat(undone); err == nil {
		return "undone", clientTarget{}, nil
	}
	base, label := receiptBase(receipt)
	current, err := inspectClientTarget(label, base, receipt.Target)
	if err != nil {
		return "unknown", current, err
	}
	if !receipt.Changed {
		// Connect wrote nothing for this receipt; it only records an entry
		// that was already present.
		if current.state() == receipt.After {
			return "present_unmanaged", current, nil
		}
		return "no_change", current, nil
	}
	switch current.state() {
	case receipt.After:
		return "installed", current, nil
	case receipt.Before:
		return "not_installed", current, nil
	}
	return "changed_since_apply", current, nil
}

func listConnectReceipts(stateDir string) ([]connectReceipt, error) {
	entries, err := os.ReadDir(filepath.Join(stateDir, "receipts"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	receipts := []connectReceipt{}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".undone.json") {
			continue
		}
		receipt, err := loadConnectReceipt(stateDir, strings.TrimSuffix(name, ".json"))
		if err != nil {
			return nil, err
		}
		receipts = append(receipts, receipt)
	}
	sort.Slice(receipts, func(i, j int) bool { return receipts[i].AppliedAt.After(receipts[j].AppliedAt) })
	return receipts, nil
}

type connectUndoResult struct {
	ReceiptID string `json:"receipt_id"`
	Target    string `json:"target"`
	Result    string `json:"result"`
	Repair    string `json:"repair,omitempty"`
}

func connectUndo(args []string) (any, error) {
	f := flags("connect undo")
	stateFlag := connectStateDirFlag(f)
	receiptID := f.String("receipt", "", "receipt identifier printed by apply")
	all := f.Bool("all", false, "undo every installed receipt in this state directory, newest first")
	if help, err := parseConnectFlags(f, args); help || err != nil {
		if help {
			return commandHelp(connectHelp), nil
		}
		return nil, err
	}
	if (*receiptID == "") == !*all {
		return nil, invalid("choose --receipt RECEIPT_ID or --all")
	}
	stateDir, err := checkedStateDir(*stateFlag)
	if err != nil {
		return nil, err
	}
	unlock, err := lockConnectState(stateDir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	var receipts []connectReceipt
	if *all {
		if receipts, err = listConnectReceipts(stateDir); err != nil {
			return nil, err
		}
	} else {
		receipt, err := loadConnectReceipt(stateDir, *receiptID)
		if err != nil {
			return nil, err
		}
		receipts = []connectReceipt{receipt}
	}
	results := []connectUndoResult{}
	refused := 0
	for _, receipt := range receipts {
		result := undoReceipt(stateDir, receipt)
		if result.Result == "refused" {
			refused++
		}
		results = append(results, result)
	}
	data := map[string]any{"results": results, "refused": refused}
	if refused > 0 {
		return data, connectConflict(fmt.Sprintf("%d client change(s) could not be undone safely; follow each repair", refused))
	}
	return data, nil
}

func undoReceipt(stateDir string, receipt connectReceipt) connectUndoResult {
	result := connectUndoResult{ReceiptID: receipt.ReceiptID, Target: receipt.Target}
	state, current, err := receiptState(stateDir, receipt)
	manual := "remove the cairn entry from " + receipt.Target + " manually ([mcp_servers.cairn] for Codex, mcpServers.cairn for Claude), then run cairn connect status"
	switch {
	case err != nil:
		result.Result, result.Repair = "refused", err.Error()
		return result
	case state == "undone" || state == "no_change" || state == "present_unmanaged" || state == "not_installed":
		result.Result = state
		return result
	case state == "changed_since_apply":
		result.Result, result.Repair = "refused", receipt.Target+" changed since apply; "+manual
		return result
	}
	base, label := receiptBase(receipt)
	restored := "original"
	if receipt.Before.Absent {
		info, err := os.Lstat(receipt.Target)
		stat, ok := ownedStat(info)
		if err != nil || !ok || uint64(stat.Dev) != current.Dev || stat.Ino != current.Ino {
			result.Result, result.Repair = "refused", receipt.Target+" changed during undo; "+manual
			return result
		}
		if err := os.Remove(receipt.Target); err != nil {
			result.Result, result.Repair = "refused", err.Error()
			return result
		}
		_ = statefile.SyncDir(base)
		restored = "absent"
	} else {
		data, err := readConnectPrivateFile("connect backup", receipt.Backup, connectMaxClientFile)
		if err != nil || sha256Hex(data) != receipt.Before.SHA256 || filepath.Dir(receipt.Backup) != filepath.Join(stateDir, "backups") {
			result.Result, result.Repair = "refused", "the private backup is missing or altered; "+manual
			return result
		}
		if err := installClientTarget(stateDir, label, base, current, data, newConnectID()); err != nil {
			result.Result, result.Repair = "refused", err.Error()
			return result
		}
	}
	marker, _ := connectStatePath(stateDir, "receipts", receipt.ReceiptID, ".undone.json")
	if err := writeConnectStateFile(marker, connectUndone{Schema: connectUndoneSchema, ReceiptID: receipt.ReceiptID, UndoneAt: time.Now().UTC(), Restored: restored}); err != nil {
		result.Result, result.Repair = "undone_unrecorded", err.Error()
		return result
	}
	result.Result = "undone"
	return result
}

type connectLeftover struct {
	AttemptID string `json:"attempt_id"`
	Temp      string `json:"temp"`
	Verified  bool   `json:"verified"`
	Removed   bool   `json:"removed,omitempty"`
	Repair    string `json:"repair,omitempty"`
}

func connectStatus(args []string) (any, error) {
	f := flags("connect status")
	stateFlag := connectStateDirFlag(f)
	repair := f.Bool("repair", false, "remove leftover temporary files that the journal verifies as this tool's own")
	if help, err := parseConnectFlags(f, args); help || err != nil {
		if help {
			return commandHelp(connectHelp), nil
		}
		return nil, err
	}
	stateDir, err := checkedStateDir(*stateFlag)
	if err != nil {
		return nil, err
	}
	receipts, err := listConnectReceipts(stateDir)
	if err != nil {
		return nil, err
	}
	type row struct {
		ReceiptID string `json:"receipt_id"`
		Client    string `json:"client"`
		Target    string `json:"target"`
		Role      string `json:"role,omitempty"`
		State     string `json:"state"`
		Detail    string `json:"detail,omitempty"`
	}
	rows := []row{}
	unresolved := 0
	for _, receipt := range receipts {
		state, _, err := receiptState(stateDir, receipt)
		item := row{ReceiptID: receipt.ReceiptID, Client: receipt.Client, Target: receipt.Target, Role: receipt.Source.Role, State: state}
		if err != nil {
			item.Detail = err.Error()
		}
		if state == "installed" || state == "changed_since_apply" || state == "unknown" {
			unresolved++
		}
		rows = append(rows, item)
	}
	leftovers := []connectLeftover{}
	entries, _ := os.ReadDir(filepath.Join(stateDir, "pending"))
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".created.json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		var journal connectTempJournal
		path, err := connectStatePath(stateDir, "pending", id, ".json")
		if err != nil || readConnectStateFile(path, &journal) != nil || journal.AttemptID != id {
			continue
		}
		if _, err := os.Lstat(journal.Temp); err != nil {
			continue
		}
		leftover := connectLeftover{AttemptID: id, Temp: journal.Temp}
		var created connectTempJournal
		createdPath, _ := connectStatePath(stateDir, "pending", id, ".created.json")
		if readConnectStateFile(createdPath, &created) == nil && created.Temp == journal.Temp && created.AttemptID == id {
			info, err := os.Lstat(journal.Temp)
			stat, owned := ownedStat(info)
			leftover.Verified = err == nil && owned && info.Mode().IsRegular() && uint64(stat.Dev) == created.Dev && stat.Ino == created.Ino
			if leftover.Verified && *repair {
				leftover.Removed = removeJournaledTemp(created) == nil
			}
		}
		if !leftover.Verified {
			leftover.Repair = "the journal cannot prove this file is connect's own; inspect " + journal.Temp + " and remove it manually if it is"
		} else if !leftover.Removed {
			leftover.Repair = "cairn connect status --state-dir " + stateDir + " --repair"
		}
		leftovers = append(leftovers, leftover)
	}
	return map[string]any{"state_dir": stateDir, "receipts": rows, "unresolved": unresolved, "leftover_temp_files": leftovers}, nil
}

// redactedDiff shows the one changed region by line, replacing the user's
// home directory with ~. Unchanged lines are only counted.
func redactedDiff(before, after []byte) connectDiff {
	a, b := splitLines(before), splitLines(after)
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	redact := func(lines []string) []string {
		home, _ := os.UserHomeDir()
		out := make([]string, len(lines))
		for i, line := range lines {
			line = strings.TrimSuffix(line, "\n")
			if home != "" && home != "/" {
				line = strings.ReplaceAll(line, home, "~")
			}
			out[i] = line
		}
		return out
	}
	return connectDiff{UnchangedLines: prefix + suffix, Removed: redact(a[prefix : len(a)-suffix]), Added: redact(b[prefix : len(b)-suffix])}
}
