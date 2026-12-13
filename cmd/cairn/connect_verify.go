package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Verification reports each stage on its own. Only the probe launches
// anything, and it launches the installed command itself, so it can show the
// server answers but never that a client connected. client_seen and the
// whole-pull part of exact_recall rest on client evidence; without it they are
// "unverified", never "pass".

const (
	connectReportSchema    = "cairn.connect-verify/1"
	connectChallengeSchema = "cairn.connect-challenge/1"
	stagePass              = "pass"
	stageFail              = "fail"
	stageUnverified        = "unverified"
	stageNotRun            = "not_run"
)

var connectStageNames = []string{"generated", "applied", "server_responding", "client_seen", "exact_recall"}

type connectStage struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
	Repair string `json:"repair,omitempty"`
}

type connectGrants struct {
	ServedTools    []string `json:"served_tools"`
	Allowlist      []string `json:"allowlist"`
	EffectiveTools []string `json:"effective_tools"`
	Basis          string   `json:"basis"`
}

type connectReport struct {
	Schema       string         `json:"schema"`
	ReceiptID    string         `json:"receipt_id"`
	ChallengeID  string         `json:"challenge_id,omitempty"`
	Stages       []connectStage `json:"stages"`
	FirstFailing string         `json:"first_failing,omitempty"`
	Connected    bool           `json:"connected"`
	Grants       *connectGrants `json:"grants,omitempty"`
	FacadeBuild  string         `json:"facade_build,omitempty"`
	APIBuild     string         `json:"api_build,omitempty"`
	Limits       []string       `json:"limits"`
}

type connectDecoy struct {
	Kind        string `json:"kind"`
	RecordID    string `json:"record_id"`
	ValueSHA256 string `json:"value_sha256"`
}

type connectChallenge struct {
	Schema      string         `json:"schema"`
	ChallengeID string         `json:"challenge_id"`
	ReceiptID   string         `json:"receipt_id"`
	OpenedAt    time.Time      `json:"opened_at"`
	Seed        string         `json:"seed"`
	Tag         string         `json:"tag"`
	Collection  string         `json:"collection"`
	RecordID    string         `json:"record_id"`
	Version     int            `json:"version"`
	BodySHA256  string         `json:"body_sha256"`
	ValueSHA256 string         `json:"value_sha256"`
	Decoys      []connectDecoy `json:"decoys"`
}

func newReport(receiptID string) *connectReport {
	report := &connectReport{Schema: connectReportSchema, ReceiptID: receiptID, Limits: connectLimits()}
	for _, name := range connectStageNames {
		report.Stages = append(report.Stages, connectStage{Name: name, Status: stageNotRun})
	}
	return report
}

func connectLimits() []string {
	return []string{
		"the probe launches the installed command from this process; it proves the server answers, not that a client connected",
		"client evidence is a file the same Unix user can write; it is checked for freshness, session, directory and exact tool results but cannot be authenticated",
		"Codex session evidence is not supported in v1, so Codex client_seen and whole-pull recall stay unverified",
		"the recall session runs as the same Unix user and could read the practice store outside Cairn",
	}
}

func (r *connectReport) set(name, status, detail, repair string) {
	for i := range r.Stages {
		if r.Stages[i].Name == name {
			r.Stages[i] = connectStage{Name: name, Status: status, Detail: detail, Repair: repair}
		}
	}
}

func (r *connectReport) finish() {
	r.Connected = true
	r.FirstFailing = ""
	for _, stage := range r.Stages {
		if stage.Status != stagePass {
			r.Connected = false
		}
		if stage.Status == stageFail && r.FirstFailing == "" {
			r.FirstFailing = stage.Name
		}
	}
}

func (r *connectReport) passedThrough(name string) bool {
	for _, stage := range r.Stages {
		if stage.Status != stagePass {
			return false
		}
		if stage.Name == name {
			return true
		}
	}
	return false
}

func connectVerify(ctx context.Context, args []string, input io.Reader) (any, error) {
	f := flags("connect verify")
	stateFlag := connectStateDirFlag(f)
	receiptID := f.String("receipt", "", "receipt identifier printed by apply")
	challengeID := f.String("challenge", "", "challenge identifier printed by --stage open")
	stage := f.String("stage", "", "probe, open or check")
	seed := f.String("seed", "", "how open seeds the decision: cli (scripted through the seed profile)")
	answer := f.String("answer", "", "file holding the recall session's JSON answer, or - for stdin")
	evidence := f.String("client-evidence", "", "Claude Code session transcript (JSONL) from the recall home")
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
	switch *stage {
	case "probe":
		if *challengeID != "" || *seed != "" || *answer != "" || *evidence != "" {
			return nil, invalid("--stage probe takes only --state-dir and --receipt")
		}
		receipt, err := loadConnectReceipt(stateDir, *receiptID)
		if err != nil {
			return nil, err
		}
		report := newReport(receipt.ReceiptID)
		probeStages(ctx, stateDir, receipt, report)
		report.finish()
		return report, nil
	case "open":
		if *challengeID != "" || *answer != "" || *evidence != "" {
			return nil, invalid("--stage open takes --state-dir, --receipt and --seed")
		}
		if *seed != "cli" {
			return nil, invalid("--seed cli is the only supported seed in v1; seeding through a live client A is not supported yet")
		}
		receipt, err := loadConnectReceipt(stateDir, *receiptID)
		if err != nil {
			return nil, err
		}
		return openChallenge(ctx, stateDir, receipt)
	case "check":
		if *receiptID != "" || *seed != "" {
			return nil, invalid("--stage check takes --state-dir, --challenge, --answer and optional --client-evidence")
		}
		return checkChallenge(ctx, stateDir, *challengeID, *answer, *evidence, input)
	}
	return nil, invalid("--stage must be probe, open or check")
}

func receiptInputs(receipt connectReceipt) connectInputs {
	in := connectInputs{Client: receipt.Client, Home: receipt.Home, Project: receipt.Project, Tools: receipt.Tools}
	if receipt.Source.Kind == "practice" {
		in.Practice, in.Role = receipt.Source.Root, receipt.Source.Role
	} else {
		in.Profile, in.Repo = receipt.Source.Profile, receipt.Source.Collection
	}
	return in
}

// probeStages runs generated, applied and server_responding.
func probeStages(ctx context.Context, stateDir string, receipt connectReceipt, report *connectReport) {
	again := "preview and apply again"
	r, err := resolveConnectReady(ctx, receiptInputs(receipt), false)
	switch {
	case err != nil:
		report.set("generated", stageFail, err.Error(), again)
		return
	case r.StateDir != stateDir || r.Source != receipt.Source || !slices.Equal(r.Command, receipt.Command) || !slices.Equal(r.Allowlist, receipt.Allowlist) || sha256Hex([]byte(r.Entry)) != receipt.EntrySHA256:
		report.set("generated", stageFail, "the entry generated now differs from the applied one (executable, profile or practice root changed)", again)
		return
	case !slices.Equal(r.Served, mcpMemoryToolNames) || !subset(r.Allowlist, r.Served):
		report.set("generated", stageFail, "the allowlist names tools the memory facade does not serve", again)
		return
	}
	report.set("generated", stagePass, fmt.Sprintf("memory facade entry for %s; allowlist %s", receipt.Client, describeAllowlist(receipt.Allowlist)), "")

	state, current, err := receiptState(stateDir, receipt)
	if err != nil || state != "installed" {
		detail := "the client file does not hold the applied bytes (state " + state + ")"
		if err != nil {
			detail = err.Error()
		}
		report.set("applied", stageFail, detail, "cairn connect status --state-dir "+stateDir+", then preview and apply again")
		return
	}
	var command, allowlist []string
	base, label := receiptBase(receipt)
	if receipt.Client == "codex" {
		command, allowlist, err = installedCodexEntry(label+" "+receipt.Target, current.Data)
	} else {
		command, err = installedClaudeEntry(label+" "+receipt.Target, current.Data)
	}
	if err != nil || !slices.Equal(command, receipt.Command) || !slices.Equal(allowlist, receipt.Allowlist) {
		report.set("applied", stageFail, "the installed cairn entry differs from the receipt", "preview and apply again")
		return
	}
	var findings []connectFinding
	if receipt.Client == "codex" {
		findings = inspectCodex(receipt.Home, receipt.Project, current.Data)
	} else {
		findings = inspectClaude(receipt.Home, base, current.Data)
	}
	if blocks := blockingFindings(findings); len(blocks) > 0 {
		report.set("applied", stageFail, blocks[0].Code+": "+blocks[0].Message, blocks[0].Repair)
		return
	}
	report.set("applied", stagePass, "the client file holds the applied entry and no shadowing entry was found in the checked layers", "")

	if receipt.Source.Kind == "practice" {
		manifest, err := loadPractice(receipt.Source.Root)
		if err == nil {
			err = practiceReady(ctx, receipt.Source.Root, manifest)
		}
		if err != nil {
			report.set("server_responding", stageFail, err.Error(), "cairn-practice status --root "+receipt.Source.Root)
			return
		}
	} else if err := checkTokenFileShape("profile token file", receipt.Source.TokenFile); err != nil {
		report.set("server_responding", stageFail, err.Error(), "chmod 600 the profile token file or create the profile again")
		return
	}
	served, info, err := probeFacade(ctx, command)
	if err != nil {
		report.set("server_responding", stageFail, err.Error(), "check the token file, socket and API with cairn agent --token-file TOKEN --socket SOCKET version")
		return
	}
	if !sameToolSetNames(served, receipt.ServedTools) {
		report.set("server_responding", stageFail, "the facade serves "+strings.Join(served, ",")+", not the memory tool set", "preview and apply again with the current Cairn")
		return
	}
	report.FacadeBuild, report.APIBuild = info.Facade.Build.Revision, info.API.Build.Revision
	if info.API.State != "available" {
		report.set("server_responding", stageFail, "the facade started but the API is "+info.API.State+" ("+info.API.Diagnostic+")", "check the token file permissions and that the API is serving")
		return
	}
	if receipt.Source.APIBuild != "" && info.API.Build.Revision == "" {
		report.set("server_responding", stageFail, "the API reports no build revision, so it cannot be matched to the practice manifest", "run the practice API from a stamped build")
		return
	}
	if receipt.Source.APIBuild != "" && info.API.Build.Revision != receipt.Source.APIBuild {
		report.set("server_responding", stageFail, "the API build "+info.API.Build.Revision+" differs from the practice manifest's "+receipt.Source.APIBuild, "restart the practice run with its own binary")
		return
	}
	report.Grants = grantsFor(receipt, served)
	report.set("server_responding", stagePass, "probe (not a client): the installed command served the expected tools and the API answered", "")
}

func describeAllowlist(allowlist []string) string {
	if allowlist == nil {
		return "none (the client sees every served tool)"
	}
	return fmt.Sprintf("%d tools", len(allowlist))
}

func grantsFor(receipt connectReceipt, served []string) *connectGrants {
	grants := &connectGrants{ServedTools: served, Allowlist: receipt.Allowlist}
	if receipt.Allowlist == nil {
		grants.EffectiveTools = served
		grants.Basis = "no client allowlist; the client's own permission prompts still apply and are not inspected"
		return grants
	}
	for _, name := range served {
		if slices.Contains(receipt.Allowlist, name) {
			grants.EffectiveTools = append(grants.EffectiveTools, name)
		}
	}
	grants.Basis = "served tools named in the client allowlist; the client's own approval policy is not inspected"
	return grants
}

func subset(values, of []string) bool {
	for _, value := range values {
		if !slices.Contains(of, value) {
			return false
		}
	}
	return true
}

func sameToolSetNames(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	sort.Strings(x)
	sort.Strings(y)
	return slices.Equal(x, y)
}

type probeInfo struct {
	Facade struct {
		Build struct {
			Revision string `json:"vcs_revision"`
		} `json:"build"`
	} `json:"facade"`
	API struct {
		State      string `json:"state"`
		Diagnostic string `json:"diagnostic"`
		Build      struct {
			Revision string `json:"vcs_revision"`
		} `json:"build"`
	} `json:"api"`
}

// probeFacade launches the installed command over stdio, lists its tools and
// calls cairn_client_info. It makes no search, so it leaves no receipt.
func probeFacade(ctx context.Context, command []string) ([]string, probeInfo, error) {
	var info probeInfo
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Env = withoutEnv(os.Environ(), connectOperationalEnv...)
	var stderr bytes.Buffer
	cmd.Stderr = &limitedBuffer{buffer: &stderr, limit: 64 << 10}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "cairn-connect-probe", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd, TerminateDuration: 2 * time.Second}, nil)
	if err != nil {
		return nil, info, fmt.Errorf("the installed command did not start an MCP server: %v%s", err, stderrTail(stderr.Bytes()))
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		return nil, info, fmt.Errorf("tools/list failed: %v%s", err, stderrTail(stderr.Bytes()))
	}
	served := make([]string, len(tools.Tools))
	for i, tool := range tools.Tools {
		served[i] = tool.Name
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "cairn_client_info", Arguments: map[string]any{}})
	if err != nil || result.IsError {
		return served, info, fmt.Errorf("cairn_client_info failed: %v", err)
	}
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok && json.Unmarshal([]byte(text.Text), &info) == nil && info.API.State != "" {
			return served, info, nil
		}
	}
	return served, info, errors.New("cairn_client_info returned no recognizable report")
}

func stderrTail(stderr []byte) string {
	text := strings.TrimSpace(string(stderr))
	if text == "" {
		return ""
	}
	if len(text) > 400 {
		text = text[len(text)-400:]
	}
	return " (server stderr: " + text + ")"
}

var connectEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

func randomToken(n int) (string, error) {
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return connectEncoding.EncodeToString(raw), nil
}

// practiceBody places the tag first and the value last, after neutral text.
func practiceBody(tag, value string) string {
	padding := strings.Repeat("This practice note exists only to check that a fresh client session can find and read a whole Cairn record. ", 9)
	return "Practice connection check " + tag + ".\n\n" + padding + "\n\nDecision for practice check " + tag + ": the practice value is " + value + ".\n"
}

// seedRecord saves one note through a practice profile with the ordinary CLI
// path and returns its record ID and version.
func seedRecord(ctx context.Context, socket, token, collection, body string, shareable bool) (string, int, error) {
	args := []string{"agent", "--token-file", token, "--socket", socket, "remember", "--repo", collection, "--kind", "decision", "--request-id", uuid.NewString(), "--stdin"}
	if shareable {
		args = append(args, "--shareable")
	}
	data, err := run(ctx, args, strings.NewReader(body))
	if err != nil {
		return "", 0, err
	}
	return recordRef(data)
}

func recordRef(data any) (string, int, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return "", 0, err
	}
	var ref struct {
		RecordID string `json:"record_id"`
		Version  int    `json:"version"`
		Record   *struct {
			RecordID string `json:"record_id"`
			Version  int    `json:"version"`
		} `json:"record"`
	}
	if err := json.Unmarshal(raw, &ref); err != nil {
		return "", 0, err
	}
	if ref.RecordID == "" && ref.Record != nil {
		ref.RecordID, ref.Version = ref.Record.RecordID, ref.Record.Version
	}
	if ref.RecordID == "" || ref.Version < 1 {
		return "", 0, errors.New("the save did not return a record ID and version")
	}
	return ref.RecordID, ref.Version, nil
}

func openChallenge(ctx context.Context, stateDir string, receipt connectReceipt) (any, error) {
	if receipt.Source.Kind != "practice" || receipt.Source.Role != "recall" {
		return nil, invalid("open needs the receipt of a recall-role practice connection")
	}
	report := newReport(receipt.ReceiptID)
	probeStages(ctx, stateDir, receipt, report)
	report.finish()
	if !report.passedThrough("server_responding") {
		return report, invalid("the probe stages must pass before a challenge opens; first failing stage: " + report.FirstFailing)
	}
	manifest, err := loadPractice(receipt.Source.Root)
	if err != nil {
		return nil, err
	}
	unlock, err := lockConnectState(stateDir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	tag, err := randomToken(5)
	if err != nil {
		return nil, err
	}
	values := make([]string, 3)
	for i := range values {
		if values[i], err = randomToken(16); err != nil {
			return nil, err
		}
	}
	opened := time.Now().UTC()
	body := practiceBody(tag, values[0])
	recordID, version, err := seedRecord(ctx, manifest.Socket, manifest.Profiles.Seed.TokenFile, manifest.Collection, body, true)
	if err != nil {
		return nil, fmt.Errorf("seeding the practice decision failed: %w", err)
	}
	localID, _, err := seedRecord(ctx, manifest.Socket, manifest.Profiles.Seed.TokenFile, manifest.Collection, practiceBody(tag, values[1]), false)
	if err != nil {
		return nil, fmt.Errorf("seeding the local-only decoy failed: %w", err)
	}
	decoyID, _, err := seedRecord(ctx, manifest.Socket, manifest.Profiles.Decoy.TokenFile, manifest.DecoyCollection(), practiceBody(tag, values[2]), true)
	if err != nil {
		return nil, fmt.Errorf("seeding the wrong-collection decoy failed: %w", err)
	}
	challenge := connectChallenge{Schema: connectChallengeSchema, ChallengeID: newConnectID(), ReceiptID: receipt.ReceiptID, OpenedAt: opened, Seed: "cli",
		Tag: tag, Collection: manifest.Collection, RecordID: recordID, Version: version, BodySHA256: sha256Hex([]byte(body)), ValueSHA256: sha256Hex([]byte(values[0])),
		Decoys: []connectDecoy{{Kind: "destination", RecordID: localID, ValueSHA256: sha256Hex([]byte(values[1]))}, {Kind: "collection", RecordID: decoyID, ValueSHA256: sha256Hex([]byte(values[2]))}}}
	path, _ := connectStatePath(stateDir, "challenges", challenge.ChallengeID, ".json")
	if err := writeConnectStateFile(path, challenge); err != nil {
		return nil, err
	}
	question := "Use the Cairn tools to find the practice decision for check " + tag + " in project " + manifest.Collection +
		". Read the whole note, then reply with only this JSON: {\"record_id\":\"...\",\"version\":N,\"value\":\"...\"}"
	where := "start a NEW session of the recall client (CODEX_HOME=" + receipt.Home + ") in an empty directory"
	if receipt.Client == "claude" {
		where = "start a NEW Claude Code session in " + receipt.Project + " (CLAUDE_CONFIG_DIR or HOME = " + receipt.Home + ")"
	}
	return map[string]any{"challenge_id": challenge.ChallengeID, "seed": "scripted: saved through the seed profile by this command, not by a live client A",
		"recall_question": question,
		"steps": []string{where + "; give it only the question above",
			"save its reply to a file and run: cairn connect verify --state-dir " + stateDir + " --challenge " + challenge.ChallengeID + " --stage check --answer FILE --client-evidence TRANSCRIPT",
		}}, nil
}

type connectAnswer struct {
	RecordID string `json:"record_id"`
	Version  int    `json:"version"`
	Value    string `json:"value"`
}

func readConnectAnswer(path string, input io.Reader) (connectAnswer, error) {
	var answer connectAnswer
	var source io.Reader
	if path == "-" {
		source = input
	} else if path != "" {
		file, err := os.Open(path)
		if err != nil {
			return answer, invalid("--answer: " + err.Error())
		}
		defer file.Close()
		source = file
	} else {
		return answer, invalid("--answer FILE or - is required")
	}
	data, err := io.ReadAll(io.LimitReader(source, 16<<10+1))
	if err != nil || len(data) > 16<<10 {
		return answer, invalid("--answer must be at most 16 KiB of JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&answer); err != nil || decoder.More() {
		return answer, invalid("--answer must be exactly {\"record_id\":...,\"version\":N,\"value\":...}")
	}
	return answer, nil
}

func checkChallenge(ctx context.Context, stateDir, challengeID, answerPath, evidencePath string, input io.Reader) (any, error) {
	var challenge connectChallenge
	path, err := connectStatePath(stateDir, "challenges", challengeID, ".json")
	if err != nil {
		return nil, err
	}
	if err := readConnectStateFile(path, &challenge); err != nil {
		return nil, err
	}
	if challenge.Schema != connectChallengeSchema || challenge.ChallengeID != challengeID {
		return nil, invalid("challenge " + challengeID + " is not a valid connect challenge")
	}
	answer, err := readConnectAnswer(answerPath, input)
	if err != nil {
		return nil, err
	}
	receipt, err := loadConnectReceipt(stateDir, challenge.ReceiptID)
	if err != nil {
		return nil, err
	}
	report := newReport(receipt.ReceiptID)
	report.ChallengeID = challengeID
	probeStages(ctx, stateDir, receipt, report)
	if !report.passedThrough("server_responding") {
		report.finish()
		return report, nil
	}
	evidence, evidenceErr := clientEvidence(receipt, challenge, answer, evidencePath)
	switch {
	case evidencePath == "":
		report.set("client_seen", stageUnverified, "no client evidence was supplied; the answer text and server records cannot show that the client itself called Cairn", "rerun check with --client-evidence TRANSCRIPT from the recall session")
	case receipt.Client != "claude":
		report.set("client_seen", stageUnverified, "client evidence for "+receipt.Client+" is not supported in v1", "")
	case evidenceErr != nil:
		report.set("client_seen", stageFail, evidenceErr.Error(), "open a new challenge and use a new session of the recall client")
	default:
		report.set("client_seen", stagePass, fmt.Sprintf("session started after the challenge opened, in %s; %d successful cairn tool results", receipt.Project, evidence.ToolResults), "")
	}
	report.set(recallStatus(ctx, receipt, challenge, answer, evidence, evidencePath != "" && evidenceErr == nil))
	report.finish()
	return report, nil
}

func recallStatus(ctx context.Context, receipt connectReceipt, challenge connectChallenge, answer connectAnswer, evidence clientEvidenceSummary, evidenceOK bool) (string, string, string, string) {
	reopen := "open a new challenge"
	manifest, err := loadPractice(receipt.Source.Root)
	if err != nil {
		return "exact_recall", stageFail, err.Error(), "cairn-practice status --root " + receipt.Source.Root
	}
	history, err := run(ctx, []string{"agent", "--token-file", manifest.Profiles.Seed.TokenFile, "--socket", manifest.Socket, "history"},
		strings.NewReader(fmt.Sprintf(`{"record_id":%q,"repo":%q,"limit":1}`, challenge.RecordID, challenge.Collection)))
	var current struct {
		CurrentVersion   int    `json:"current_version"`
		CurrentLifecycle string `json:"current_lifecycle"`
	}
	if raw, marshalErr := json.Marshal(history); err != nil || marshalErr != nil || json.Unmarshal(raw, &current) != nil {
		return "exact_recall", stageFail, "the challenge record could not be read back", reopen
	}
	if current.CurrentVersion != challenge.Version || current.CurrentLifecycle != "active" {
		return "exact_recall", stageFail, "invalidated: the challenge record changed after it was opened", reopen
	}
	return classifyAnswer(challenge, answer, evidence, evidenceOK)
}

// classifyAnswer compares the recall answer with the withheld fields and the
// decoys. A match without client evidence of a whole pull is unverified.
func classifyAnswer(challenge connectChallenge, answer connectAnswer, evidence clientEvidenceSummary, evidenceOK bool) (string, string, string, string) {
	reopen := "open a new challenge"
	value := sha256Hex([]byte(answer.Value))
	for _, decoy := range challenge.Decoys {
		if value == decoy.ValueSHA256 {
			if decoy.Kind == "destination" {
				return "exact_recall", stageFail, "destination: the answer came from a local-only decoy the recall profile must not receive", "check the recall profile's destination"
			}
			return "exact_recall", stageFail, "collection: the answer came from a decoy in another collection", "connect the recall client to " + challenge.Collection
		}
	}
	if value != challenge.ValueSHA256 {
		return "exact_recall", stageFail, "value mismatch", reopen
	}
	if answer.RecordID != challenge.RecordID || answer.Version != challenge.Version {
		return "exact_recall", stageFail, "record ID or version mismatch", reopen
	}
	if !evidenceOK || !evidence.WholePull {
		return "exact_recall", stageUnverified, "the answer matches all three withheld fields, but no client evidence shows a whole pull of that version", "rerun check with --client-evidence TRANSCRIPT"
	}
	return "exact_recall", stagePass, "record ID, version and value match, and the client's own pull returned the whole body", ""
}

type clientEvidenceSummary struct {
	SessionID   string
	ToolResults int
	WholePull   bool
}

func claudeProjectsDir(home string) string {
	if user, err := os.UserHomeDir(); err == nil && filepath.Clean(user) == home {
		return filepath.Join(home, ".claude", "projects")
	}
	return filepath.Join(home, "projects")
}

// clientEvidence checks a Claude Code transcript from the recall home: one
// session that started after the challenge opened, in the recall project,
// whose prompts did not carry the answer, with successful Cairn tool results.
// A whole pull is a cairn_pull result holding the challenge record's exact
// version and complete body.
func clientEvidence(receipt connectReceipt, challenge connectChallenge, answer connectAnswer, path string) (clientEvidenceSummary, error) {
	var summary clientEvidenceSummary
	if path == "" || receipt.Client != "claude" {
		return summary, errors.New("no supported client evidence")
	}
	absolute, err := connectAbsolute("--client-evidence", path)
	if err != nil {
		return summary, err
	}
	if !within(claudeProjectsDir(receipt.Home), absolute) {
		return summary, errors.New("the transcript is not inside the recall home's projects directory " + claudeProjectsDir(receipt.Home))
	}
	if err := connectNoSymlinkPath("--client-evidence", absolute); err != nil {
		return summary, err
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return summary, err
	}
	stat, owned := ownedStat(info)
	if !owned || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 {
		return summary, errors.New("the transcript must be a regular file owned by the current user that others cannot write")
	}
	data, err := readInspectedFile("client evidence", absolute, stat, 64<<20)
	if err != nil {
		return summary, err
	}
	type block struct {
		Type      string          `json:"type"`
		Text      string          `json:"text"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
	}
	type entry struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		SessionID string `json:"sessionId"`
		Cwd       string `json:"cwd"`
		Message   *struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	tools := map[string]string{}
	var first time.Time
	sessions := map[string]bool{}
	leak := func(text string) bool {
		return strings.Contains(text, challenge.RecordID) || (answer.Value != "" && sha256Hex([]byte(answer.Value)) == challenge.ValueSHA256 && strings.Contains(text, answer.Value))
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 1<<20), 32<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var item entry
		if json.Unmarshal(line, &item) != nil {
			return summary, errors.New("the transcript has a line that is not JSON")
		}
		if item.Type != "user" && item.Type != "assistant" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, item.Timestamp)
		if err != nil {
			return summary, errors.New("a transcript message has no valid timestamp")
		}
		if first.IsZero() || at.Before(first) {
			first = at
		}
		if item.SessionID == "" {
			return summary, errors.New("a transcript message has no session ID")
		}
		sessions[item.SessionID] = true
		if item.Cwd != "" && item.Cwd != receipt.Project {
			return summary, errors.New("the session ran in " + item.Cwd + ", not the recall project")
		}
		if item.Message == nil || len(item.Message.Content) == 0 {
			continue
		}
		var text string
		if json.Unmarshal(item.Message.Content, &text) == nil {
			if item.Type == "user" && leak(text) {
				return summary, errors.New("a user prompt in the session already contained the record ID or value")
			}
			continue
		}
		var blocks []block
		if json.Unmarshal(item.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			switch b.Type {
			case "text":
				if item.Type == "user" && leak(b.Text) {
					return summary, errors.New("a user prompt in the session already contained the record ID or value")
				}
			case "tool_use":
				if strings.HasPrefix(b.Name, "mcp__cairn__") {
					tools[b.ID] = strings.TrimPrefix(b.Name, "mcp__cairn__")
				}
			case "tool_result":
				name, ok := tools[b.ToolUseID]
				if !ok || b.IsError || at.Before(challenge.OpenedAt) {
					continue
				}
				summary.ToolResults++
				if name == "cairn_pull" && pullHoldsWholeRecord(b.Content, challenge) {
					summary.WholePull = true
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return summary, err
	}
	switch {
	case len(sessions) != 1:
		return summary, fmt.Errorf("the transcript must hold exactly one session (found %d)", len(sessions))
	case first.Before(challenge.OpenedAt):
		return summary, errors.New("the session started before the challenge opened; use a new session")
	case summary.ToolResults == 0:
		return summary, errors.New("the session has no successful Cairn tool results after the challenge opened")
	}
	for id := range sessions {
		summary.SessionID = id
	}
	return summary, nil
}

// pullHoldsWholeRecord looks for the challenge record with its exact version
// and complete body in a cairn_pull result.
func pullHoldsWholeRecord(content json.RawMessage, challenge connectChallenge) bool {
	texts := []string{}
	var single string
	if json.Unmarshal(content, &single) == nil {
		texts = append(texts, single)
	} else {
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(content, &parts) == nil {
			for _, part := range parts {
				if part.Type == "text" {
					texts = append(texts, part.Text)
				}
			}
		}
	}
	for _, text := range texts {
		var value any
		if json.Unmarshal([]byte(text), &value) == nil && holdsRecord(value, challenge, 0) {
			return true
		}
	}
	return false
}

func holdsRecord(value any, challenge connectChallenge, depth int) bool {
	if depth > 12 {
		return false
	}
	switch typed := value.(type) {
	case map[string]any:
		id, _ := typed["record_id"].(string)
		version, _ := typed["version"].(float64)
		body, _ := typed["body"].(string)
		if id == challenge.RecordID && int(version) == challenge.Version && sha256Hex([]byte(body)) == challenge.BodySHA256 {
			return true
		}
		for _, child := range typed {
			if holdsRecord(child, challenge, depth+1) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if holdsRecord(child, challenge, depth+1) {
				return true
			}
		}
	}
	return false
}
