package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type evidenceFixture struct {
	receipt   connectReceipt
	challenge connectChallenge
	answer    connectAnswer
	body      string
	dir       string
}

func newEvidenceFixture(t *testing.T) evidenceFixture {
	t.Helper()
	home := t.TempDir()
	home, _ = filepath.EvalSymlinks(home)
	project := filepath.Join(home, "recall-project")
	dir := filepath.Join(home, "projects", "recall-project")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := practiceBody("TAG12345", "VALUEVALUEVALUEVALUEVALUE1")
	challenge := connectChallenge{ChallengeID: newConnectID(), OpenedAt: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC), Tag: "TAG12345",
		RecordID: "11111111-2222-3333-4444-555555555555", Version: 2, BodySHA256: sha256Hex([]byte(body)), ValueSHA256: sha256Hex([]byte("VALUEVALUEVALUEVALUEVALUE1")),
		Decoys: []connectDecoy{{Kind: "destination", ValueSHA256: sha256Hex([]byte("LOCALDECOY"))}, {Kind: "collection", ValueSHA256: sha256Hex([]byte("OTHERCOLLECTION"))}}}
	return evidenceFixture{receipt: connectReceipt{Client: "claude", Home: home, Project: project}, challenge: challenge,
		answer: connectAnswer{RecordID: challenge.RecordID, Version: 2, Value: "VALUEVALUEVALUEVALUEVALUE1"}, body: body, dir: dir}
}

func transcriptLine(t *testing.T, kind, at, session, cwd string, content any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"type": kind, "timestamp": at, "sessionId": session, "cwd": cwd, "message": map[string]any{"role": kind, "content": content}})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// transcript writes a Claude Code-shaped session: a prompt, a search, and a
// pull whose result holds pulled.
func (f evidenceFixture) transcript(t *testing.T, name string, start time.Time, session, prompt string, pulled map[string]any, extra ...string) string {
	t.Helper()
	at := func(offset int) string {
		return start.Add(time.Duration(offset) * time.Second).Format(time.RFC3339Nano)
	}
	pullText, _ := json.Marshal(map[string]any{"selection": map[string]any{"record": pulled}})
	lines := []string{
		transcriptLine(t, "user", at(0), session, f.receipt.Project, prompt),
		transcriptLine(t, "assistant", at(1), session, f.receipt.Project, []any{map[string]any{"type": "tool_use", "id": "toolu_1", "name": "mcp__cairn__cairn_search", "input": map[string]any{"query": "TAG12345"}}}),
		transcriptLine(t, "user", at(2), session, f.receipt.Project, []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": []any{map[string]any{"type": "text", "text": `{"index":{}}`}}}}),
		transcriptLine(t, "assistant", at(3), session, f.receipt.Project, []any{map[string]any{"type": "tool_use", "id": "toolu_2", "name": "mcp__cairn__cairn_pull", "input": map[string]any{}}}),
		transcriptLine(t, "user", at(4), session, f.receipt.Project, []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_2", "content": []any{map[string]any{"type": "text", "text": string(pullText)}}}}),
	}
	lines = append(lines, extra...)
	path := filepath.Join(f.dir, name+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (f evidenceFixture) whole() map[string]any {
	return map[string]any{"record_id": f.challenge.RecordID, "version": 2, "body": f.body}
}

func TestClientEvidenceRequiresAFreshSessionAndTheClientsOwnWholePull(t *testing.T) {
	f := newEvidenceFixture(t)
	after := f.challenge.OpenedAt.Add(time.Minute)
	question := "Use the Cairn tools to find the practice decision for check TAG12345."
	good := f.transcript(t, "good", after, "s1", question, f.whole())
	summary, err := clientEvidence(f.receipt, f.challenge, f.answer, good)
	if err != nil || !summary.WholePull || summary.ToolResults != 2 {
		t.Fatalf("good evidence: %+v %v", summary, err)
	}
	partial := f.whole()
	partial["body"] = ""
	summary, err = clientEvidence(f.receipt, f.challenge, f.answer, f.transcript(t, "partial", after, "s1", question, partial))
	if err != nil || summary.WholePull {
		t.Fatalf("a partial pull counted as whole: %+v %v", summary, err)
	}
	stale := f.whole()
	stale["version"] = 1
	if summary, _ := clientEvidence(f.receipt, f.challenge, f.answer, f.transcript(t, "stale", after, "s1", question, stale)); summary.WholePull {
		t.Fatal("a pull of another version counted as whole")
	}
	failures := map[string]string{
		f.transcript(t, "old", f.challenge.OpenedAt.Add(-time.Minute), "s1", question, f.whole()):                                                         "before the challenge",
		f.transcript(t, "leak", after, "s1", question+" The value is VALUEVALUEVALUEVALUEVALUE1.", f.whole()):                                             "already contained",
		f.transcript(t, "leak-id", after, "s1", question+" Record "+f.challenge.RecordID, f.whole()):                                                      "already contained",
		f.transcript(t, "two", after, "s1", question, f.whole(), transcriptLine(t, "user", after.Format(time.RFC3339Nano), "s2", f.receipt.Project, "x")): "exactly one session",
		f.transcript(t, "cwd", after, "s1", question, f.whole(), transcriptLine(t, "user", after.Format(time.RFC3339Nano), "s1", "/elsewhere", "x")):      "not the recall project",
	}
	for path, want := range failures {
		if _, err := clientEvidence(f.receipt, f.challenge, f.answer, path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", filepath.Base(path), err, want)
		}
	}
	outside := filepath.Join(f.receipt.Home, "transcript.jsonl")
	data, _ := os.ReadFile(good)
	os.WriteFile(outside, data, 0o600)
	if _, err := clientEvidence(f.receipt, f.challenge, f.answer, outside); err == nil || !strings.Contains(err.Error(), "projects directory") {
		t.Errorf("transcript outside the recall home accepted: %v", err)
	}
	os.Chmod(good, 0o666)
	if _, err := clientEvidence(f.receipt, f.challenge, f.answer, good); err == nil {
		t.Error("world-writable transcript accepted")
	}
	codex := f.receipt
	codex.Client = "codex"
	if _, err := clientEvidence(codex, f.challenge, f.answer, good); err == nil {
		t.Error("Codex evidence accepted in v1")
	}
}

func TestClassifyAnswerSeparatesMatchFromProof(t *testing.T) {
	f := newEvidenceFixture(t)
	status := func(answer connectAnswer, evidence clientEvidenceSummary, ok bool) (string, string) {
		_, result, detail, _ := classifyAnswer(f.challenge, answer, evidence, ok)
		return result, detail
	}
	if result, _ := status(f.answer, clientEvidenceSummary{WholePull: true}, true); result != stagePass {
		t.Fatalf("matching answer with whole-pull evidence = %s", result)
	}
	if result, _ := status(f.answer, clientEvidenceSummary{}, false); result != stageUnverified {
		t.Fatalf("a pasted matching triple without evidence = %s, want unverified", result)
	}
	if result, _ := status(f.answer, clientEvidenceSummary{WholePull: false}, true); result != stageUnverified {
		t.Fatalf("matching answer without an observed whole pull = %s", result)
	}
	for name, tc := range map[string]struct {
		answer connectAnswer
		want   string
	}{
		"destination": {connectAnswer{RecordID: f.answer.RecordID, Version: 2, Value: "LOCALDECOY"}, "destination"},
		"collection":  {connectAnswer{RecordID: f.answer.RecordID, Version: 2, Value: "OTHERCOLLECTION"}, "collection"},
		"canned":      {connectAnswer{RecordID: f.answer.RecordID, Version: 2, Value: "MADEUP"}, "value mismatch"},
		"version":     {connectAnswer{RecordID: f.answer.RecordID, Version: 1, Value: f.answer.Value}, "version mismatch"},
		"record":      {connectAnswer{RecordID: newConnectID(), Version: 2, Value: f.answer.Value}, "version mismatch"},
	} {
		result, detail := status(tc.answer, clientEvidenceSummary{WholePull: true}, true)
		if result != stageFail || !strings.Contains(detail, tc.want) {
			t.Errorf("%s: %s %q", name, result, detail)
		}
	}
}

func TestReadConnectAnswerIsStrict(t *testing.T) {
	for _, text := range []string{`{"record_id":"a","version":1}x`, `{"record_id":"a","version":1,"value":"v","extra":1}`, `[]`, strings.Repeat(" ", 17<<10)} {
		if _, err := readConnectAnswer("-", strings.NewReader(text)); err == nil {
			t.Errorf("accepted %.40q", text)
		}
	}
	answer, err := readConnectAnswer("-", strings.NewReader("\n{\"record_id\":\"a\",\"version\":1,\"value\":\"v\"}\n"))
	if err != nil || answer.Value != "v" {
		t.Fatalf("valid answer refused: %v", err)
	}
}
