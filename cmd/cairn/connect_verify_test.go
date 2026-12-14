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

type tline map[string]any

func block(kind string, fields map[string]any) map[string]any {
	fields["type"] = kind
	return fields
}

func (f evidenceFixture) msg(kind string, at time.Time, content any) tline {
	return tline{"type": kind, "timestamp": at.Format(time.RFC3339Nano), "sessionId": "s1", "cwd": f.receipt.Project, "message": map[string]any{"role": kind, "content": content}}
}

var testPullArguments = map[string]any{"receipt_id": "r-1", "handle": "h-1"}

func resultText(value any) []any {
	raw, _ := json.Marshal(value)
	return []any{map[string]any{"type": "text", "text": string(raw)}}
}

// session returns a coherent transcript: prompt, search offering pull
// arguments, and a pull with exactly those arguments returning pulled.
func (f evidenceFixture) session(start time.Time, pulled map[string]any) []tline {
	at := func(n int) time.Time { return start.Add(time.Duration(n) * time.Second) }
	return []tline{
		f.msg("user", at(0), "Use the Cairn tools to find the practice decision for check TAG12345."),
		f.msg("assistant", at(1), []any{block("tool_use", map[string]any{"id": "t1", "name": "mcp__cairn__cairn_search", "input": map[string]any{"query": "TAG12345"}})}),
		f.msg("user", at(2), []any{block("tool_result", map[string]any{"tool_use_id": "t1", "content": resultText(map[string]any{"index": map[string]any{"entries": []any{map[string]any{"pull_arguments": testPullArguments}}}})})}),
		f.msg("assistant", at(3), []any{block("tool_use", map[string]any{"id": "t2", "name": "mcp__cairn__cairn_pull", "input": testPullArguments})}),
		f.msg("user", at(4), []any{block("tool_result", map[string]any{"tool_use_id": "t2", "content": resultText(map[string]any{"selection": map[string]any{"record": pulled}})})}),
	}
}

func (f evidenceFixture) write(t *testing.T, name string, lines []tline) string {
	t.Helper()
	text := []string{}
	for _, line := range lines {
		raw, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		text = append(text, string(raw))
	}
	path := filepath.Join(f.dir, name+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(text, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (f evidenceFixture) whole() map[string]any {
	return map[string]any{"record_id": f.challenge.RecordID, "version": 2, "body": f.body}
}

func TestClientEvidenceAcceptsOnlyACoherentFreshSessionWithALinkedWholePull(t *testing.T) {
	f := newEvidenceFixture(t)
	after := f.challenge.OpenedAt.Add(time.Minute)
	good := f.session(after, f.whole())
	summary, err := clientEvidence(f.receipt, f.challenge, f.answer, f.write(t, "good", good))
	if err != nil || !summary.WholePull || !summary.LinkedPull || summary.Searches != 1 {
		t.Fatalf("good evidence: %+v %v", summary, err)
	}
	mutate := func(edit func(lines []tline) []tline) []tline {
		raw, _ := json.Marshal(f.session(after, f.whole()))
		var lines []tline
		json.Unmarshal(raw, &lines)
		return edit(lines)
	}
	content := func(line tline) []any { return line["message"].(map[string]any)["content"].([]any) }
	failures := map[string]struct {
		lines []tline
		want  string
	}{
		"old-session":   {f.session(f.challenge.OpenedAt.Add(-time.Minute), f.whole()), "before the challenge opened"},
		"two-sessions":  {mutate(func(l []tline) []tline { l[4]["sessionId"] = "s2"; return l }), "exactly one session"},
		"missing-cwd":   {mutate(func(l []tline) []tline { delete(l[2], "cwd"); return l }), "no cwd"},
		"other-cwd":     {mutate(func(l []tline) []tline { l[1]["cwd"] = "/elsewhere"; return l }), "not the recall project"},
		"no-session-id": {mutate(func(l []tline) []tline { delete(l[3], "sessionId"); return l }), "no session ID"},
		"backwards":     {mutate(func(l []tline) []tline { l[4]["timestamp"] = after.Format(time.RFC3339Nano); return l }), "backwards"},
		"missing-role": {mutate(func(l []tline) []tline {
			delete(l[1]["message"].(map[string]any), "role")
			return l
		}), "role does not match"},
		"swapped-role": {mutate(func(l []tline) []tline {
			l[1]["message"].(map[string]any)["role"] = "user"
			return l
		}), "role does not match"},
		"result-in-assistant": {mutate(func(l []tline) []tline {
			l[3]["message"].(map[string]any)["content"] = append(content(l[3]), content(l[4])...)
			return l[:4]
		}), "assistant message carries a \"tool_result\""},
		"call-in-user": {mutate(func(l []tline) []tline {
			l[4]["message"].(map[string]any)["content"] = append(content(l[3]), content(l[4])...)
			l[3]["message"].(map[string]any)["content"] = []any{map[string]any{"type": "text", "text": "pulling"}}
			return l
		}), "user message carries a \"tool_use\""},
		"pull-only": {mutate(func(l []tline) []tline { return append(l[:1], l[3:]...) }), "no successful cairn_search"},
		"pull-before-search": {mutate(func(l []tline) []tline {
			l[1]["message"], l[3]["message"] = l[3]["message"], l[1]["message"]
			l[2]["message"], l[4]["message"] = l[4]["message"], l[2]["message"]
			return l
		}), "no successful cairn_pull used pull_arguments"},
		"pull-unoffered-args": {mutate(func(l []tline) []tline {
			content(l[3])[0].(map[string]any)["input"] = map[string]any{"receipt_id": "r-other"}
			return l
		}), "no successful cairn_pull used pull_arguments"},
		"unmatched-result": {mutate(func(l []tline) []tline {
			content(l[4])[0].(map[string]any)["tool_use_id"] = "t9"
			return l
		}), "without exactly one earlier matching call"},
		"duplicate-result": {mutate(func(l []tline) []tline { return append(l, l[4]) }), "without exactly one earlier matching call"},
		"duplicate-call-id": {mutate(func(l []tline) []tline {
			content(l[3])[0].(map[string]any)["id"] = "t1"
			return l
		}), "unique id"},
		"input-text-leak": {mutate(func(l []tline) []tline {
			l[0]["message"].(map[string]any)["content"] = []any{map[string]any{"type": "input_text", "text": "record " + f.challenge.RecordID + " value VALUEVALUEVALUEVALUEVALUE1"}}
			return l
		}), "\"input_text\" block"},
		"text-leak": {mutate(func(l []tline) []tline {
			l[0]["message"].(map[string]any)["content"] = "The value is VALUEVALUEVALUEVALUEVALUE1."
			return l
		}), "already contained"},
		"image-block-leak": {mutate(func(l []tline) []tline {
			l[0]["message"].(map[string]any)["content"] = []any{map[string]any{"type": "image", "source": f.challenge.RecordID}}
			return l
		}), "already contained"},
		"other-tool-leak": {mutate(func(l []tline) []tline {
			at := after.Add(500 * time.Millisecond)
			return append([]tline{l[0],
				f.msg("assistant", at, []any{block("tool_use", map[string]any{"id": "b1", "name": "Bash", "input": map[string]any{"command": "cat store"}})}),
				f.msg("user", at, []any{block("tool_result", map[string]any{"tool_use_id": "b1", "content": "VALUEVALUEVALUEVALUEVALUE1"})}),
			}, l[1:]...)
		}), "not Cairn"},
		"assistant-early-value": {mutate(func(l []tline) []tline {
			content(l[1])[0] = map[string]any{"type": "text", "text": "It is VALUEVALUEVALUEVALUEVALUE1."}
			return l
		}), "before Cairn returned it"},
		"message-in-other-entry": {mutate(func(l []tline) []tline {
			l[0]["type"] = "system"
			return l
		}), "carries a message"},
	}
	for name, tc := range failures {
		if _, err := clientEvidence(f.receipt, f.challenge, f.answer, f.write(t, name, tc.lines)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want %q", name, err, tc.want)
		}
	}
	partial := f.whole()
	partial["body"] = ""
	if summary, err := clientEvidence(f.receipt, f.challenge, f.answer, f.write(t, "partial", f.session(after, partial))); err != nil || summary.WholePull {
		t.Fatalf("a partial pull counted as whole: %+v %v", summary, err)
	}
	failedPull := mutate(func(l []tline) []tline {
		content(l[4])[0].(map[string]any)["is_error"] = true
		return l
	})
	if _, err := clientEvidence(f.receipt, f.challenge, f.answer, f.write(t, "failed-pull", failedPull)); err == nil {
		t.Error("an errored pull was credited")
	}
	goodPath := f.write(t, "good2", good)
	outside := filepath.Join(f.receipt.Home, "transcript.jsonl")
	data, _ := os.ReadFile(goodPath)
	os.WriteFile(outside, data, 0o600)
	if _, err := clientEvidence(f.receipt, f.challenge, f.answer, outside); err == nil || !strings.Contains(err.Error(), "projects directory") {
		t.Errorf("transcript outside the recall home accepted: %v", err)
	}
	os.Chmod(goodPath, 0o666)
	if _, err := clientEvidence(f.receipt, f.challenge, f.answer, goodPath); err == nil {
		t.Error("world-writable transcript accepted")
	}
	other := f.receipt
	other.Client = "other"
	if _, err := clientEvidence(other, f.challenge, f.answer, goodPath); err == nil {
		t.Error("unsupported client evidence accepted")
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

func TestPracticeBuildProblemRequiresCleanMatchingFacadeAndAPI(t *testing.T) {
	clean, dirty := false, true
	build := func(revision string, modified *bool) probeBuild {
		return probeBuild{Revision: revision, Modified: modified}
	}
	info := func(facade, api probeBuild) probeInfo {
		var i probeInfo
		i.Facade.Build, i.API.Build = facade, api
		return i
	}
	cases := map[string]struct {
		info probeInfo
		want string
	}{
		"both-clean":         {info(build("abc", &clean), build("abc", &clean)), ""},
		"facade-unstamped":   {info(probeBuild{}, build("abc", &clean)), "facade reports no build revision"},
		"facade-modified":    {info(build("abc", &dirty), build("abc", &clean)), "facade build is not a clean"},
		"facade-no-modified": {info(build("abc", nil), build("abc", &clean)), "facade build is not a clean"},
		"facade-other":       {info(build("def", &clean), build("abc", &clean)), "facade build def differs"},
		"api-unstamped":      {info(build("abc", &clean), probeBuild{}), "API reports no build revision"},
		"api-modified":       {info(build("abc", &clean), build("abc", &dirty)), "API build is not a clean"},
		"api-other":          {info(build("abc", &clean), build("def", &clean)), "API build def differs"},
	}
	for name, tc := range cases {
		got := practiceBuildProblem(tc.info, "abc")
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestWithoutCairnEnvDropsEveryInheritedTarget(t *testing.T) {
	kept := withoutCairnEnv([]string{"HOME=/h", "CAIRN_COLLECTION=x", "CAIRN_REPO=y", "CAIRN_TEST_DATABASE_URL=z", "CAIRN_SOCKET=s", "PATH=/bin", "XCAIRN_KEEP=1"})
	if strings.Join(kept, " ") != "HOME=/h PATH=/bin XCAIRN_KEEP=1" {
		t.Fatalf("kept %v", kept)
	}
}

func TestCodexClientEvidenceAcceptsValidRolloutsAndRefusesBypass(t *testing.T) {
	f := newEvidenceFixture(t)
	f.receipt.Client = "codex"
	f.dir = filepath.Join(f.receipt.Home, "sessions", "2026", "12", "13")
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	after := f.challenge.OpenedAt.Add(time.Minute)
	ts := func(n int) string { return after.Add(time.Duration(n) * time.Second).Format(time.RFC3339Nano) }
	line := func(n int, kind string, payload any) tline {
		return tline{"timestamp": ts(n), "type": kind, "payload": payload}
	}
	mustJSON := func(v any) string { raw, _ := json.Marshal(v); return string(raw) }
	// Use the real facade's list-shaped index (not just index.entries).
	searchOut := mustJSON(map[string]any{"index": []any{map[string]any{"record_id": f.challenge.RecordID, "pull_arguments": testPullArguments}}})
	pullOut := mustJSON(map[string]any{"selection": map[string]any{"record": f.whole()}})

	good := []tline{
		line(0, "session_meta", tline{"id": "codex-s1", "timestamp": ts(0), "cwd": f.receipt.Project}),
		line(1, "turn_context", tline{"cwd": f.receipt.Project}),
		line(2, "response_item", tline{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Look up TAG12345 via Cairn."}}}),
		line(3, "response_item", tline{"type": "function_call", "call_id": "c1", "namespace": "mcp__cairn", "name": "cairn_search", "arguments": mustJSON(map[string]any{"query": "TAG12345"})}),
		line(4, "response_item", tline{"type": "function_call_output", "call_id": "c1", "output": searchOut}),
		line(5, "response_item", tline{"type": "function_call", "call_id": "c2", "namespace": "mcp__cairn__", "name": "cairn_pull", "arguments": mustJSON(testPullArguments)}),
		line(6, "response_item", tline{"type": "function_call_output", "call_id": "c2", "output": pullOut}),
		line(7, "event_msg", tline{"type": "mcp_tool_call_end", "invocation": tline{"server": "cairn", "tool": "cairn_pull"}, "result": pullOut}),
		line(8, "event_msg", tline{"type": "agent_reasoning", "text": "pulled " + f.answer.Value}),
		line(9, "response_item", tline{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": mustJSON(f.answer)}}}),
		line(10, "event_msg", tline{"type": "task_complete", "last_agent_message": mustJSON(f.answer)}),
	}
	goodPath := f.write(t, "rollout-20261213-codex-s1", good)
	summary, err := clientEvidenceBound(f.receipt, f.challenge, f.answer, goodPath, f.receipt.Project, "codex-s1")
	if err != nil || !summary.WholePull || !summary.LinkedPull || summary.SessionID != "codex-s1" || summary.Searches != 1 {
		t.Fatalf("good codex rollout: %+v %v", summary, err)
	}
	if _, err := clientEvidenceBound(f.receipt, f.challenge, f.answer, goodPath, "", "codex-s1"); err == nil || !strings.Contains(err.Error(), "no recall project was pinned") {
		t.Errorf("unpinned project accepted: %v", err)
	}
	if _, err := clientEvidenceBound(f.receipt, f.challenge, f.answer, goodPath, f.receipt.Project, "other-session"); err == nil || !strings.Contains(err.Error(), "does not match --session-id") {
		t.Errorf("mismatched session id accepted: %v", err)
	}

	flat := append([]tline(nil), good[:3]...)
	flat = append(flat,
		line(3, "response_item", tline{"type": "function_call", "call_id": "c1", "name": "mcp__cairn__cairn_search", "arguments": mustJSON(map[string]any{"query": "TAG12345"})}),
		line(4, "response_item", tline{"type": "function_call_output", "call_id": "c1", "output": []any{map[string]any{"type": "input_text", "text": searchOut}}}),
		line(5, "response_item", tline{"type": "function_call", "call_id": "c2", "name": "mcp__cairn__cairn_pull", "arguments": mustJSON(testPullArguments)}),
		line(6, "response_item", tline{"type": "function_call_output", "call_id": "c2", "output": []any{map[string]any{"type": "output_text", "text": pullOut}}}),
		good[9],
	)
	if summary, err := clientEvidence(f.receipt, f.challenge, f.answer, f.write(t, "rollout-flat", flat)); err != nil || !summary.WholePull {
		t.Fatalf("flat codex rollout: %+v %v", summary, err)
	}

	partialOut := mustJSON(map[string]any{"selection": map[string]any{"record": map[string]any{"record_id": f.challenge.RecordID, "version": 2, "body": "partial"}}})
	partial := append([]tline(nil), good[:6]...)
	partial = append(partial, line(6, "response_item", tline{"type": "function_call_output", "call_id": "c2", "output": partialOut}))
	if s, err := clientEvidence(f.receipt, f.challenge, f.answer, f.write(t, "rollout-partial", partial)); err != nil || s.WholePull {
		t.Fatalf("partial codex pull: %+v %v", s, err)
	}

	for name, tc := range map[string]struct {
		lines   []tline
		wantErr string
	}{
		"pull-only":    {[]tline{good[0], good[2], good[5], good[6]}, "cairn_search"},
		"other-server": {[]tline{good[0], good[2], line(3, "response_item", tline{"type": "function_call", "call_id": "c1", "namespace": "mcp__other", "name": "cairn_search", "arguments": "{}"}), line(4, "response_item", tline{"type": "function_call_output", "call_id": "c1", "output": searchOut})}, "cairn_search"},
		"noncairn-evt": {[]tline{good[0], good[2], line(3, "event_msg", tline{"type": "mcp_tool_call_end", "invocation": tline{"server": "other", "tool": "exec"}, "result": f.body})}, "non-cairn mcp_tool_call_end"},
		"bash-leak":    {[]tline{good[0], good[2], line(3, "response_item", tline{"type": "function_call", "call_id": "b1", "name": "exec_command", "arguments": "{}"}), line(4, "response_item", tline{"type": "function_call_output", "call_id": "b1", "output": f.body})}, "not Cairn"},
		"missing-cwd":  {append([]tline{line(0, "session_meta", tline{"id": "s1"})}, good[2:]...), "has no cwd"},
		"changed-cwd":  {append([]tline{good[0], line(1, "turn_context", tline{"cwd": "/tmp/other"})}, good[2:]...), "changed cwd"},
		"wrong-cwd":    {append([]tline{line(0, "session_meta", tline{"id": "s1", "cwd": "/tmp/other"})}, good[2:]...), "not the recall project"},
		"early-answer": {append([]tline{good[0], good[2], line(3, "event_msg", tline{"type": "agent_message", "message": f.answer.Value})}, good[3:]...), "before Cairn returned it"},
		"stale-meta":   {append([]tline{line(0, "session_meta", tline{"id": "s1", "timestamp": f.challenge.OpenedAt.Add(-time.Second).Format(time.RFC3339Nano), "cwd": f.receipt.Project})}, good[2:]...), "precedes the challenge"},
		"stale-entry":  {append([]tline{{"timestamp": f.challenge.OpenedAt.Add(-time.Second).Format(time.RFC3339Nano), "type": "session_meta", "payload": tline{"id": "s1", "cwd": f.receipt.Project}}}, good[2:]...), "before the challenge opened"},
	} {
		if _, err := clientEvidence(f.receipt, f.challenge, f.answer, f.write(t, "bad-"+name, tc.lines)); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s rollout = %v, want substring %q", name, err, tc.wantErr)
		}
	}

	outside := filepath.Join(f.receipt.Home, "rollout-outside.jsonl")
	raw, _ := os.ReadFile(goodPath)
	os.WriteFile(outside, raw, 0o600)
	if _, err := clientEvidence(f.receipt, f.challenge, f.answer, outside); err == nil || !strings.Contains(err.Error(), "sessions directory") {
		t.Errorf("codex rollout outside sessions dir accepted: %v", err)
	}
}
