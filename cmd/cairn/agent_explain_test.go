package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halbritt/cairn/core"
)

const (
	explainReceiptA = "aaaaaaaa-0000-4000-8000-000000000001"
	explainReceiptB = "bbbbbbbb-0000-4000-8000-000000000002"
)

func explainRecordID(n int) string {
	return "00000000-0000-4000-8000-" + strings.Repeat("0", 11) + string(rune('0'+n))
}

func explainDigest(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func explainCandidate(n, version, rank int, reason string, cost *int) core.CandidateReference {
	digest := explainDigest("body " + explainRecordID(n))
	return core.CandidateReference{RecordID: explainRecordID(n), Version: version, Reason: reason, Rank: rank, Cost: cost, BodySHA256: &digest, FactsPresent: true}
}

func explainCost(n int) *int { return &n }

// fakeExplainReceipt serves explain-page the way the API does: entries sorted
// by record ID and version, a cursor after each page, and refusals as errors.
type fakeExplainReceipt struct {
	seal       string
	candidates []core.CandidateReference
	refuseAt   int // refuse the Nth call (1-based) with refuseCode
	refuseCode string
	tamper     func(call int, page *core.ExplanationPage)
	maxRows    int // like the API's 30 KiB page bound: fewer rows than asked
	rawTamper  func(call int, page map[string]any)
	calls      int
}

func explainCaller(t *testing.T, receipts map[string]*fakeExplainReceipt) explainPageCaller {
	return func(_ context.Context, req core.ExplainPageRequest) (json.RawMessage, error) {
		r := receipts[req.ReceiptID]
		if r == nil {
			return nil, &core.Error{Code: "AUTHORITY_DENIED", Message: "receipt is not owned by this profile"}
		}
		r.calls++
		if r.calls > 20000 {
			return nil, &core.Error{Code: "TEST_RUNAWAY", Message: "the client did not stop paging"}
		}
		if r.calls == r.refuseAt {
			return nil, &core.Error{Code: r.refuseCode, Message: "historical candidate inspection unavailable"}
		}
		page := core.ExplanationPage{Schema: "cairn.receipt-candidates/1", Historical: true, ReceiptID: req.ReceiptID, ExplanationVersion: 2, Seal: r.seal, Coverage: "retained_evaluated_set", Candidates: []core.CandidateReference{}}
		start := 0
		if req.AfterRecordID != "" {
			start = -1
			for i, c := range r.candidates {
				if c.RecordID == req.AfterRecordID && c.Version == req.AfterVersion {
					start = i + 1
				}
			}
			if start < 0 {
				return nil, &core.Error{Code: "INVALID_REQUEST", Message: "cursor is not a member of this receipt"}
			}
		}
		rowsPerPage := req.Limit
		if r.maxRows > 0 {
			rowsPerPage = min(rowsPerPage, r.maxRows)
		}
		end := min(start+rowsPerPage, len(r.candidates))
		page.Candidates = append(page.Candidates, r.candidates[start:end]...)
		if end < len(r.candidates) {
			page.More, page.NextAfterRecordID, page.NextAfterVersion = true, r.candidates[end-1].RecordID, r.candidates[end-1].Version
		}
		if r.tamper != nil {
			r.tamper(r.calls, &page)
		}
		raw, err := json.Marshal(page)
		if err != nil || r.rawTamper == nil {
			return raw, err
		}
		var generic map[string]any
		if err := json.Unmarshal(raw, &generic); err != nil {
			return nil, err
		}
		r.rawTamper(r.calls, generic)
		return json.Marshal(generic)
	}
}

func explainSeal(c byte) string { return "blake3:" + strings.Repeat(string(c), 64) }

// The acceptance case: a recorded budget omission, a record absent from the
// evaluation and a candidate with no recorded cost, read across small pages.
func explainFixtureA() *fakeExplainReceipt {
	return &fakeExplainReceipt{seal: explainSeal('a'), candidates: []core.CandidateReference{
		explainCandidate(1, 3, 1, "INDEXED", explainCost(420)),
		explainCandidate(2, 1, 2, "OPTIONAL_BUDGET", explainCost(900)),
		explainCandidate(3, 2, 0, "NO_LEXICAL_MATCH", nil),
		explainCandidate(4, 1, 3, "SELECTED", explainCost(1200)),
		explainCandidate(5, 1, 4, "WINDOW_BUDGET", explainCost(77)),
	}}
}

func runExplain(t *testing.T, receipts map[string]*fakeExplainReceipt, args ...string) (map[string]any, error) {
	t.Helper()
	out, err := runAgentExplain(context.Background(), explainCaller(t, receipts), args)
	if err != nil {
		if out != nil {
			t.Fatalf("an error returned a partial result: %v", out)
		}
		return nil, err
	}
	raw, _ := json.Marshal(out)
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded, nil
}

func explainRecordOf(t *testing.T, result map[string]any, key string, index int) map[string]any {
	t.Helper()
	return result[key].([]any)[index].(map[string]any)
}

func TestExplainSummarizesOneReceiptAcrossSmallPages(t *testing.T) {
	a := explainFixtureA()
	result, err := runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: a}, "--receipt", explainReceiptA, "--page-size", "2",
		"--record", explainRecordID(2), "--record", explainRecordID(9), "--record", explainRecordID(3))
	if err != nil {
		t.Fatal(err)
	}
	receipt := result["receipt"].(map[string]any)
	if result["schema"] != "cairn.receipt-explanation/1" || result["historical"] != true || receipt["chain"] != "complete" || receipt["pages"].(float64) != 3 || a.calls != 3 {
		t.Fatalf("summary header = %v (calls %d)", result, a.calls)
	}
	if receipt["evaluated"].(float64) != 5 || receipt["unranked"].(float64) != 1 || receipt["cost_unknown"].(float64) != 1 || receipt["seal"] != explainSeal('a') {
		t.Fatalf("summary counts = %v", receipt)
	}
	outcomes := receipt["outcomes"].(map[string]any)
	if outcomes["previewed"].(float64) != 1 || outcomes["delivered"].(float64) != 1 || outcomes["omitted_budget"].(float64) != 2 || outcomes["not_matched"].(float64) != 1 {
		t.Fatalf("outcomes = %v", outcomes)
	}
	if semantic := receipt["semantic"].(map[string]any); semantic["state"] != "unknown" || semantic["degraded"] != nil {
		t.Fatalf("semantic state without search output = %v", semantic)
	}
	budget := explainRecordOf(t, result, "records", 0)
	if budget["evaluated"] != "yes" || budget["reason"] != "OPTIONAL_BUDGET" || budget["outcome"] != "omitted_budget" || budget["rank"].(float64) != 2 ||
		budget["version"].(float64) != 1 || budget["cost_bytes"].(float64) != 900 || budget["previewed"] != "no" || budget["opened"] != "unknown" {
		t.Fatalf("budget omission = %v", budget)
	}
	absent := explainRecordOf(t, result, "records", 1)
	if absent["evaluated"] != "unknown" || absent["reason"] != nil || absent["rank"] != nil || absent["outcome"] != "unknown" || absent["cost_state"] != "unknown" || absent["opened"] != "unknown" {
		t.Fatalf("absent record = %v", absent)
	}
	noCost := explainRecordOf(t, result, "records", 2)
	if noCost["cost_bytes"] != nil || noCost["cost_state"] != "unknown" || noCost["rank"] != nil || noCost["rank_state"] != "unranked" {
		t.Fatalf("missing cost or rank = %v", noCost)
	}
	if listed := result["candidates"].([]any); len(listed) != 5 || result["candidates_not_listed"].(float64) != 0 {
		t.Fatalf("listed %d", len(listed))
	}
	// --rows bounds the listing, not the chain.
	result, _ = runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: explainFixtureA()}, "--receipt", explainReceiptA, "--rows", "2")
	if len(result["candidates"].([]any)) != 2 || result["candidates_not_listed"].(float64) != 3 {
		t.Fatalf("rows bound = %v", result["candidates_not_listed"])
	}
}

func TestExplainRefusesIncompleteChains(t *testing.T) {
	cases := map[string]func(call int, page *core.ExplanationPage){
		"seal-changes":   func(call int, p *core.ExplanationPage) { p.Seal = explainSeal(byte('a' + call)) },
		"bad-seal":       func(call int, p *core.ExplanationPage) { p.Seal = "sha256:" + strings.Repeat("a", 64) },
		"other-receipt":  func(call int, p *core.ExplanationPage) { p.ReceiptID = explainReceiptB },
		"not-historical": func(call int, p *core.ExplanationPage) { p.Historical = false },
		"coverage":       func(call int, p *core.ExplanationPage) { p.Coverage = "all_memory" },
		"version":        func(call int, p *core.ExplanationPage) { p.ExplanationVersion = 1 },
		"cursor-on-last": func(call int, p *core.ExplanationPage) {
			p.NextAfterRecordID, p.NextAfterVersion = explainRecordID(5), 1
		},
		"empty-more": func(call int, p *core.ExplanationPage) { p.Candidates = nil },
		// Each case below defeats exactly one guard; the others stay satisfied.
		"cursor-skips-forward": func(call int, p *core.ExplanationPage) {
			if call == 1 {
				p.NextAfterRecordID, p.NextAfterVersion = explainRecordID(3), 2
			}
		},
		"out-of-order": func(call int, p *core.ExplanationPage) {
			if call == 3 {
				p.Candidates = []core.CandidateReference{explainCandidate(0, 1, 9, "NO_LEXICAL_MATCH", explainCost(1))}
			}
		},
		"two-versions": func(call int, p *core.ExplanationPage) {
			if call == 3 {
				p.Candidates = []core.CandidateReference{explainCandidate(4, 2, 9, "NO_LEXICAL_MATCH", explainCost(1))}
			}
		},
		"oversized-page": func(call int, p *core.ExplanationPage) {
			if call == 1 {
				all := explainFixtureA().candidates
				p.Candidates = all[:3]
				p.NextAfterRecordID, p.NextAfterVersion = all[2].RecordID, all[2].Version
			}
		},
		"bad-entry": func(call int, p *core.ExplanationPage) { p.Candidates[0].Version = 0 },
	}
	for name, tamper := range cases {
		a := explainFixtureA()
		a.tamper = func(call int, page *core.ExplanationPage) {
			if name == "cursor-on-last" && page.More {
				return
			}
			tamper(call, page)
		}
		_, err := runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: a}, "--receipt", explainReceiptA, "--page-size", "2")
		if core.Code(err) != "REPLAY_INCOMPLETE" && core.Code(err) != "INVALID_REQUEST" {
			t.Errorf("%s: error %v, want an incomplete chain", name, err)
		}
	}
}

func TestExplainFailsClosedOnWithdrawnMemberAndForeignReceipt(t *testing.T) {
	a := explainFixtureA()
	a.refuseAt, a.refuseCode = 2, "PAYLOAD_UNAVAILABLE"
	_, err := runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: a}, "--receipt", explainReceiptA, "--page-size", "2")
	if core.Code(err) != "PAYLOAD_UNAVAILABLE" || !strings.Contains(err.Error(), "no partial result") {
		t.Fatalf("withdrawn member on page 2: %v", err)
	}
	// A foreign receipt refuses the whole comparison, not just its half.
	_, err = runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: explainFixtureA()}, "--receipt", explainReceiptA, "--receipt", explainReceiptB)
	if core.Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("foreign receipt: %v", err)
	}
	b := explainFixtureA()
	b.refuseAt, b.refuseCode = 1, "PAYLOAD_UNAVAILABLE"
	_, err = runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: explainFixtureA(), explainReceiptB: b}, "--receipt", explainReceiptA, "--receipt", explainReceiptB)
	if core.Code(err) != "PAYLOAD_UNAVAILABLE" {
		t.Fatalf("withdrawn member in the second receipt: %v", err)
	}
}

func writeExplainFile(t *testing.T, value any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "evidence.json")
	raw, _ := json.Marshal(value)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func explainSearchView(seal string, state string, entries ...core.CandidateReference) map[string]any {
	index := []any{}
	for _, c := range entries {
		index = append(index, map[string]any{"record_id": c.RecordID, "version": c.Version, "body_sha256": *c.BodySHA256})
	}
	view := map[string]any{"receipt_id": explainReceiptA, "source_seal": seal, "index": index}
	if state != "" {
		view["discovery"] = map[string]any{"state": state}
	}
	return map[string]any{"schema": "cairn.response/1", "ok": true, "data": view}
}

func TestExplainSearchAndBodyEvidence(t *testing.T) {
	fixture := explainFixtureA()
	previewed := fixture.candidates[0]
	receipts := func() map[string]*fakeExplainReceipt {
		return map[string]*fakeExplainReceipt{explainReceiptA: explainFixtureA()}
	}
	for state, degraded := range map[string]any{"ready": false, "unavailable": true, "invalid_result": true, "": nil} {
		result, err := runExplain(t, receipts(), "--receipt", explainReceiptA, "--search", writeExplainFile(t, explainSearchView(explainSeal('a'), state, previewed)))
		if err != nil {
			t.Fatalf("%q: %v", state, err)
		}
		semantic := result["receipt"].(map[string]any)["semantic"].(map[string]any)
		want := state
		if state == "" {
			want = "not_requested"
		}
		if semantic["state"] != want || semantic["degraded"] != degraded {
			t.Errorf("%q: semantic = %v", state, semantic)
		}
	}
	refusals := map[string]map[string]any{
		"other seal":      explainSearchView(explainSeal('b'), "ready", previewed),
		"omits a preview": explainSearchView(explainSeal('a'), "ready"),
		"extra preview":   explainSearchView(explainSeal('a'), "ready", previewed, fixture.candidates[1]),
		"failed response": {"schema": "cairn.response/1", "ok": false, "status": "AUTHORITY_DENIED"},
		"another receipt": {"receipt_id": explainReceiptB, "source_seal": explainSeal('a')},
	}
	for name, view := range refusals {
		if _, err := runExplain(t, receipts(), "--receipt", explainReceiptA, "--search", writeExplainFile(t, view)); core.Code(err) != "INVALID_REQUEST" {
			t.Errorf("search %s: %v", name, err)
		}
	}

	body := "body " + previewed.RecordID
	result, err := runExplain(t, receipts(), "--receipt", explainReceiptA, "--record", previewed.RecordID, "--record", explainRecordID(4),
		"--body", writeExplainFile(t, explainPullOutput(previewed.RecordID, 3, body, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if got := explainRecordOf(t, result, "records", 0); got["opened"] != "unknown" || got["content_evidence"] != "supplied_body_matches_retained_digest" || got["previewed"] != "yes" {
		t.Fatalf("matching body = %v", got)
	}
	if got := explainRecordOf(t, result, "records", 1); got["opened"] != "unknown" || got["content_evidence"] != "none" || got["previewed"] != "delivered_in_package" {
		t.Fatalf("delivered without a body = %v", got)
	}
	if n := result["receipt"].(map[string]any)["content_evidence_matches"]; n != float64(1) {
		t.Fatalf("content matches = %v", n)
	}
	bodyRefusals := map[string]any{
		"wrong body":    explainPullOutput(previewed.RecordID, 3, "edited body", nil),
		"other version": explainPullOutput(previewed.RecordID, 2, body, nil),
		"partial pull":  explainPullOutput(previewed.RecordID, 3, body, map[string]any{"offset": 0, "length": 4}),
		"not evaluated": explainPullOutput(explainRecordID(9), 1, "x", nil),
		"no body field": map[string]any{"selection": map[string]any{"record": map[string]any{"record_id": previewed.RecordID, "version": 3}}},
		// The earlier {pull_arguments, result} shape is not a pull output;
		// its handle could name any receipt.
		"pull arguments wrapper": map[string]any{"pull_arguments": map[string]any{"receipt_id": explainReceiptA, "handle": "h-1"}, "result": explainPullOutput(previewed.RecordID, 3, body, nil)},
	}
	for name, evidence := range bodyRefusals {
		if _, err := runExplain(t, receipts(), "--receipt", explainReceiptA, "--body", writeExplainFile(t, evidence)); core.Code(err) != "INVALID_REQUEST" {
			t.Errorf("body %s: %v", name, err)
		}
	}
}

func explainPullOutput(record string, version int, body string, span any) map[string]any {
	data := map[string]any{"selection": map[string]any{"record": map[string]any{"record_id": record, "version": version, "body": body}}, "credits_remaining": 1}
	if span != nil {
		data["span"] = span
	}
	return map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": data}
}

// Sol's two-receipt case: both receipts preview the same version and only A
// was pulled. No supplied artifact names the receipt a pull used, so neither
// receipt may report the record as opened, whatever handle accompanies it.
func TestExplainNeverAttributesAnOpenToAReceipt(t *testing.T) {
	shared := explainCandidate(1, 3, 1, "INDEXED", explainCost(420))
	b := &fakeExplainReceipt{seal: explainSeal('b'), candidates: []core.CandidateReference{shared}}
	receipts := map[string]*fakeExplainReceipt{explainReceiptA: explainFixtureA(), explainReceiptB: b}
	aPull := writeExplainFile(t, explainPullOutput(shared.RecordID, 3, "body "+shared.RecordID, nil))
	result, err := runExplain(t, receipts, "--receipt", explainReceiptA, "--receipt", explainReceiptB, "--record", shared.RecordID, "--body", aPull)
	if err != nil {
		t.Fatal(err)
	}
	focus := explainRecordOf(t, result, "records", 0)
	for _, side := range []string{"first", "second"} {
		got := focus[side].(map[string]any)
		if got["opened"] != "unknown" || got["content_evidence"] != "supplied_body_matches_retained_digest" {
			t.Errorf("%s receipt: %v", side, got)
		}
	}
	raw, _ := json.Marshal(result)
	if strings.Contains(string(raw), `"opened":"caller`) || strings.Count(string(raw), `"opened":"unknown"`) != strings.Count(string(raw), `"opened":`) {
		t.Fatalf("an open was attributed: %s", raw)
	}
	// B's genuine handle paired with A's result, or a random handle labeled B,
	// is refused rather than credited.
	for _, handle := range []string{"genuine-b-handle", "random"} {
		wrapper := writeExplainFile(t, map[string]any{"pull_arguments": map[string]any{"receipt_id": explainReceiptB, "handle": handle},
			"result": explainPullOutput(shared.RecordID, 3, "body "+shared.RecordID, nil)})
		receipts[explainReceiptB].calls, receipts[explainReceiptA] = 0, explainFixtureA()
		if _, err := runExplain(t, receipts, "--receipt", explainReceiptB, "--body", wrapper); core.Code(err) != "INVALID_REQUEST" {
			t.Errorf("handle %s: %v", handle, err)
		}
	}
}

func TestExplainComparesTwoCompleteReceipts(t *testing.T) {
	a := explainFixtureA()
	b := &fakeExplainReceipt{seal: explainSeal('b'), candidates: []core.CandidateReference{
		explainCandidate(1, 3, 1, "INDEXED", explainCost(420)),         // unchanged
		explainCandidate(2, 2, 1, "INDEXED", explainCost(950)),         // version, rank, reason, cost
		explainCandidate(3, 2, 0, "NO_LEXICAL_MATCH", explainCost(10)), // cost recorded only here
		explainCandidate(6, 1, 2, "TOTAL_BUDGET", explainCost(5)),      // only second
	}}
	result, err := runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: a, explainReceiptB: b}, "--receipt", explainReceiptA, "--receipt", explainReceiptB,
		"--page-size", "1", "--record", explainRecordID(2), "--record", explainRecordID(9))
	if err != nil {
		t.Fatal(err)
	}
	if result["schema"] != "cairn.receipt-comparison/1" || result["same_seal"] != false || len(result["receipts"].([]any)) != 2 {
		t.Fatalf("comparison header = %v", result)
	}
	counts := result["counts"].(map[string]any)
	want := map[string]float64{"unchanged": 1, "version": 1, "rank": 1, "reason": 1, "cost_bytes": 1, "cost_unknown_on_one_side": 1, "only_first": 2, "only_second": 1}
	for key, n := range want {
		if counts[key] != n {
			t.Errorf("count %s = %v, want %v (%v)", key, counts[key], n, counts)
		}
	}
	focus := explainRecordOf(t, result, "records", 0)
	first, second := focus["first"].(map[string]any), focus["second"].(map[string]any)
	if first["reason"] != "OPTIONAL_BUDGET" || second["reason"] != "INDEXED" || first["version"].(float64) != 1 || second["version"].(float64) != 2 {
		t.Fatalf("focused record = %v", focus)
	}
	if neither := explainRecordOf(t, result, "records", 1); neither["changes"].([]any)[0] != "evaluated_by_neither" {
		t.Fatalf("record in neither = %v", neither)
	}
	if len(result["differences"].([]any)) != 5 || result["differences_not_listed"].(float64) != 0 {
		t.Fatalf("differences = %v", result["differences"])
	}
	// Each receipt is read in full before comparing; an incomplete second
	// chain refuses the comparison.
	b.calls, b.tamper = 0, func(call int, p *core.ExplanationPage) { p.Seal = explainSeal(byte('c' + call)) }
	if _, err := runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: explainFixtureA(), explainReceiptB: b}, "--receipt", explainReceiptA, "--receipt", explainReceiptB, "--page-size", "1"); core.Code(err) != "REPLAY_INCOMPLETE" {
		t.Fatalf("incomplete second chain: %v", err)
	}
}

func TestExplainRefusesBadArguments(t *testing.T) {
	receipts := map[string]*fakeExplainReceipt{explainReceiptA: explainFixtureA()}
	for name, args := range map[string][]string{
		"no receipt": {},
		"three":      {"--receipt", explainReceiptA, "--receipt", explainReceiptB, "--receipt", explainReceiptA},
		"same twice": {"--receipt", explainReceiptA, "--receipt", explainReceiptA},
		"upper":      {"--receipt", strings.ToUpper(explainReceiptA)},
		"page size":  {"--receipt", explainReceiptA, "--page-size", "101"},
		"positional": {"--receipt", explainReceiptA, "extra"},
		"bad record": {"--receipt", explainReceiptA, "--record", "r1"},
	} {
		if _, err := runExplain(t, receipts, args...); core.Code(err) != "INVALID_REQUEST" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The registered command calls only explain-page, with the caller's token.
func TestAgentExplainUsesTheExplainPageEndpoint(t *testing.T) {
	fixture := explainFixtureA()
	caller := explainCaller(t, map[string]*fakeExplainReceipt{explainReceiptA: fixture})
	args := agentCaptureAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/explain-page" || r.Header.Get("Authorization") != "Bearer capture-test-token" {
			t.Errorf("explain called %s", r.URL.Path)
		}
		var req core.ExplainPageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		page, err := caller(r.Context(), req)
		if err != nil {
			t.Error(err)
		}
		json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": json.RawMessage(page)})
	})
	result, err := run(context.Background(), append(args, "explain", "--receipt", explainReceiptA, "--page-size", "2"), strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(result)
	if !strings.Contains(string(raw), `"chain":"complete"`) || fixture.calls != 3 {
		t.Fatalf("result %s calls %d", raw, fixture.calls)
	}
	help, err := run(context.Background(), append(args, "explain", "--help"), strings.NewReader(""))
	if err != nil || !strings.Contains(string(help.(commandHelp)), "does not rerun the search") {
		t.Fatalf("help = %v %v", help, err)
	}
}

func explainManyCandidates(n int) []core.CandidateReference {
	out := make([]core.CandidateReference, n)
	digest := explainDigest("many")
	for i := range out {
		out[i] = core.CandidateReference{RecordID: fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i), Version: 1, Reason: "INDEXED", Rank: i + 1, Cost: explainCost(378), BodySHA256: &digest, FactsPresent: true}
	}
	return out
}

// The API bounds each page by encoded bytes as well as count. Sol's real
// 10000-candidate receipt returned 79 rows per size-100 page, so 10000
// candidates need 127 pages even at the default limit of 100. The chain is bounded by candidates, not pages.
func TestExplainAcceptsByteLimitedPagesUpToTheCandidateBound(t *testing.T) {
	// The former 10,000-candidate bound no longer refuses (CAIRN-1114).
	r := &fakeExplainReceipt{seal: explainSeal('a'), candidates: explainManyCandidates(10001), maxRows: 79}
	result, err := runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: r}, "--receipt", explainReceiptA, "--rows", "0")
	if err != nil {
		t.Fatal(err)
	}
	receipt := result["receipt"].(map[string]any)
	if receipt["chain"] != "complete" || receipt["evaluated"].(float64) != 10001 || receipt["pages"].(float64) != 127 || r.calls != 127 {
		t.Fatalf("byte-limited chain: %v calls %d", receipt, r.calls)
	}
	// One past the bound refuses, wherever the extra row falls.
	over := &fakeExplainReceipt{seal: explainSeal('a'), candidates: explainManyCandidates(core.MaxScopedCandidates + 1), maxRows: 81}
	if _, err := runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: over}, "--receipt", explainReceiptA); core.Code(err) != "REPLAY_INCOMPLETE" || !strings.Contains(err.Error(), fmt.Sprintf("more than %d candidates", core.MaxScopedCandidates)) {
		t.Fatalf("%d candidates: %v", core.MaxScopedCandidates+1, err)
	}
	// A server that keeps answering "more" with no rows and the same cursor
	// would never end the chain; only the forward-progress rule stops it.
	stall := &fakeExplainReceipt{seal: explainSeal('a'), candidates: explainManyCandidates(300), maxRows: 79,
		tamper: func(call int, p *core.ExplanationPage) {
			if call >= 2 {
				prev := explainManyCandidates(300)[78] // page 1's last entry
				p.Candidates, p.More, p.NextAfterRecordID, p.NextAfterVersion = []core.CandidateReference{}, true, prev.RecordID, prev.Version
			}
		}}
	_, err = runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: stall}, "--receipt", explainReceiptA)
	if core.Code(err) != "REPLAY_INCOMPLETE" || !strings.Contains(err.Error(), "cursor does not name") || stall.calls != 2 {
		t.Fatalf("stalled continuation after %d calls: %v", stall.calls, err)
	}
}

func TestExplainRefusesASealThatIsNotLowercaseHex(t *testing.T) {
	for _, seal := range []string{"blake3:" + strings.Repeat("g", 64), "blake3:" + strings.Repeat("A", 64), "blake3:" + strings.Repeat("a", 63) + " "} {
		r := explainFixtureA()
		r.seal = seal
		if len(seal) != 71 {
			t.Fatalf("fixture seal length %d", len(seal))
		}
		if _, err := runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: r}, "--receipt", explainReceiptA); core.Code(err) != "REPLAY_INCOMPLETE" || !strings.Contains(err.Error(), "no valid seal") {
			t.Errorf("seal %q: %v", seal, err)
		}
	}
}

// The evidence limit is enforced while reading: an endless source stops at
// the limit, a file of exactly 8 MiB is read, and one byte more is refused.
func TestExplainEvidenceReadLimit(t *testing.T) {
	receipts := func() map[string]*fakeExplainReceipt {
		return map[string]*fakeExplainReceipt{explainReceiptA: explainFixtureA()}
	}
	if _, err := runExplain(t, receipts(), "--receipt", explainReceiptA, "--search", "/dev/zero"); core.Code(err) != "INVALID_REQUEST" || !strings.Contains(err.Error(), "larger than 8 MiB") {
		t.Fatalf("endless evidence: %v", err)
	}
	view, _ := json.Marshal(explainSearchView(explainSeal('a'), "ready", explainFixtureA().candidates[0]))
	padded := func(size int) string {
		path := filepath.Join(t.TempDir(), "search.json")
		data := append(append([]byte{}, view...), []byte(strings.Repeat(" ", size-len(view)))...)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if _, err := runExplain(t, receipts(), "--receipt", explainReceiptA, "--search", padded(explainEvidenceLimit)); err != nil {
		t.Fatalf("evidence of exactly 8 MiB: %v", err)
	}
	if _, err := runExplain(t, receipts(), "--receipt", explainReceiptA, "--search", padded(explainEvidenceLimit+1)); core.Code(err) != "INVALID_REQUEST" || !strings.Contains(err.Error(), "larger than 8 MiB") {
		t.Fatalf("evidence one byte over: %v", err)
	}
}

// A field the API always sends must be present: a missing field is refused,
// never decoded as an observed zero. Null packing cost stays unknown.
func TestExplainRefusesPagesMissingRequiredFields(t *testing.T) {
	entry := func(m map[string]any) map[string]any { return m["candidates"].([]any)[0].(map[string]any) }
	cases := map[string]func(m map[string]any){
		"no more":          func(m map[string]any) { delete(m, "more") },
		"null more":        func(m map[string]any) { m["more"] = nil },
		"no candidates":    func(m map[string]any) { delete(m, "candidates") },
		"null candidates":  func(m map[string]any) { m["candidates"] = nil },
		"no seal":          func(m map[string]any) { delete(m, "seal") },
		"no historical":    func(m map[string]any) { delete(m, "historical") },
		"no rank":          func(m map[string]any) { delete(entry(m), "rank") },
		"null rank":        func(m map[string]any) { entry(m)["rank"] = nil },
		"no version":       func(m map[string]any) { delete(entry(m), "version") },
		"no reason":        func(m map[string]any) { delete(entry(m), "reason") },
		"no cost field":    func(m map[string]any) { delete(entry(m), "cost_bytes") },
		"no digest field":  func(m map[string]any) { delete(entry(m), "body_sha256") },
		"no facts_present": func(m map[string]any) { delete(entry(m), "facts_present") },
	}
	for name, tamper := range cases {
		r := explainFixtureA()
		r.rawTamper = func(call int, m map[string]any) {
			if call == 1 {
				tamper(m)
			}
		}
		// One page, so the page is also the last: no later chain check
		// can catch the missing field.
		if _, err := runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: r}, "--receipt", explainReceiptA); core.Code(err) != "REPLAY_INCOMPLETE" || !strings.Contains(err.Error(), " no ") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Present but null cost is the API's unknown cost and is accepted.
	r := explainFixtureA()
	r.rawTamper = func(call int, m map[string]any) { entry(m)["cost_bytes"] = nil }
	result, err := runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: r}, "--receipt", explainReceiptA, "--page-size", "2")
	if err != nil {
		t.Fatal(err)
	}
	if n := result["receipt"].(map[string]any)["cost_unknown"]; n != float64(3) {
		t.Fatalf("null costs reported %v unknown, want 3", n)
	}
}

// An authentic empty receipt is complete with nothing evaluated.
func TestExplainAcceptsAnEmptyReceipt(t *testing.T) {
	r := &fakeExplainReceipt{seal: explainSeal('a'), candidates: []core.CandidateReference{}}
	result, err := runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: r}, "--receipt", explainReceiptA, "--record", explainRecordID(1))
	if err != nil {
		t.Fatal(err)
	}
	receipt := result["receipt"].(map[string]any)
	if receipt["chain"] != "complete" || receipt["evaluated"] != float64(0) || receipt["pages"] != float64(1) {
		t.Fatalf("empty receipt = %v", receipt)
	}
	if got := explainRecordOf(t, result, "records", 0); got["evaluated"] != "unknown" {
		t.Fatalf("record in an empty receipt = %v", got)
	}
}

// Review e7e65185: receipt A retained a digest for a version and receipt B
// retained none (or a different one) for the same version. A body matching A
// must mark only A, in every row, difference and summary, in either order.
func TestExplainBodyEvidenceIsBoundToEachReceiptsDigest(t *testing.T) {
	inA := explainCandidate(1, 3, 1, "INDEXED", explainCost(420))
	body := writeExplainFile(t, explainPullOutput(inA.RecordID, 3, "body "+inA.RecordID, nil))
	other := explainDigest("another body")
	for _, bDigest := range []struct {
		name   string
		digest *string
	}{{"missing", nil}, {"unequal", &other}} {
		inB := inA
		inB.Rank, inB.BodySHA256 = 2, bDigest.digest // rank differs, so the record is also a listed difference
		receipts := func() map[string]*fakeExplainReceipt {
			return map[string]*fakeExplainReceipt{
				explainReceiptA: {seal: explainSeal('a'), candidates: []core.CandidateReference{inA}},
				explainReceiptB: {seal: explainSeal('b'), candidates: []core.CandidateReference{inB}},
			}
		}
		for _, order := range [][2]string{{explainReceiptA, explainReceiptB}, {explainReceiptB, explainReceiptA}} {
			name := bDigest.name + " A-first"
			if order[0] == explainReceiptB {
				name = bDigest.name + " B-first"
			}
			t.Run(name, func(t *testing.T) {
				result, err := runExplain(t, receipts(), "--receipt", order[0], "--receipt", order[1], "--record", inA.RecordID, "--body", body)
				if err != nil {
					t.Fatal(err)
				}
				want := map[string]string{"first": "none", "second": "none"}
				aSide := "first"
				if order[0] == explainReceiptB {
					aSide = "second"
				}
				want[aSide] = "supplied_body_matches_retained_digest"
				focus := explainRecordOf(t, result, "records", 0)
				listed := explainRecordOf(t, result, "differences", 0)
				for side, value := range want {
					for label, row := range map[string]map[string]any{"records": focus, "differences": listed} {
						got := row[side].(map[string]any)
						if got["content_evidence"] != value || got["opened"] != "unknown" {
							t.Errorf("%s %s: %v", label, side, got)
						}
					}
				}
				for _, summary := range result["receipts"].([]any) {
					s := summary.(map[string]any)
					wantCount := float64(0)
					if s["receipt_id"] == explainReceiptA {
						wantCount = 1
					}
					if s["content_evidence_matches"] != wantCount {
						t.Errorf("summary %v counted %v, want %v", s["receipt_id"], s["content_evidence_matches"], wantCount)
					}
				}
			})
		}
		// Alone, B has no matching retained digest: the body is refused.
		if _, err := runExplain(t, receipts(), "--receipt", explainReceiptB, "--body", body); core.Code(err) != "INVALID_REQUEST" || !strings.Contains(err.Error(), "matches no retained digest") {
			t.Errorf("standalone B (%s): %v", bDigest.name, err)
		}
	}
	// Positive: when both receipts retained the same digest, both are marked
	// and both summaries count it.
	both := map[string]*fakeExplainReceipt{
		explainReceiptA: {seal: explainSeal('a'), candidates: []core.CandidateReference{inA}},
		explainReceiptB: {seal: explainSeal('b'), candidates: []core.CandidateReference{inA}},
	}
	result, err := runExplain(t, both, "--receipt", explainReceiptB, "--receipt", explainReceiptA, "--body", body)
	if err != nil {
		t.Fatal(err)
	}
	for _, summary := range result["receipts"].([]any) {
		if s := summary.(map[string]any); s["content_evidence_matches"] != float64(1) {
			t.Errorf("shared digest: summary %v counted %v", s["receipt_id"], s["content_evidence_matches"])
		}
	}
}
