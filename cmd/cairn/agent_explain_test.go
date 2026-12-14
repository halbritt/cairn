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
	calls      int
}

func explainCaller(t *testing.T, receipts map[string]*fakeExplainReceipt) explainPageCaller {
	return func(_ context.Context, req core.ExplainPageRequest) (json.RawMessage, error) {
		r := receipts[req.ReceiptID]
		if r == nil {
			return nil, &core.Error{Code: "AUTHORITY_DENIED", Message: "receipt is not owned by this profile"}
		}
		r.calls++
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
		return json.Marshal(page)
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

func TestExplainSearchAndOpenEvidence(t *testing.T) {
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

	open := func(receipt, record string, version int, body string, span any) map[string]any {
		result := map[string]any{"selection": map[string]any{"record": map[string]any{"record_id": record, "version": version, "body": body}}}
		if span != nil {
			result["span"] = span
		}
		return map[string]any{"pull_arguments": map[string]any{"receipt_id": receipt, "handle": "h-1", "request_id": "r"},
			"result": map[string]any{"schema": "cairn.response/1", "ok": true, "data": result}}
	}
	body := "body " + previewed.RecordID
	result, err := runExplain(t, receipts(), "--receipt", explainReceiptA, "--record", previewed.RecordID, "--record", explainRecordID(4),
		"--open", writeExplainFile(t, open(explainReceiptA, previewed.RecordID, 3, body, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if got := explainRecordOf(t, result, "records", 0); got["opened"] != "caller_evidence" || got["previewed"] != "yes" {
		t.Fatalf("opened preview = %v", got)
	}
	if got := explainRecordOf(t, result, "records", 1); got["opened"] != "unknown" || got["previewed"] != "delivered_in_package" {
		t.Fatalf("delivered without open evidence = %v", got)
	}
	openRefusals := map[string]map[string]any{
		"wrong body":    open(explainReceiptA, previewed.RecordID, 3, "edited body", nil),
		"other version": open(explainReceiptA, previewed.RecordID, 2, body, nil),
		"other receipt": open(explainReceiptB, previewed.RecordID, 3, body, nil),
		"partial pull":  open(explainReceiptA, previewed.RecordID, 3, body, map[string]any{"offset": 0, "length": 4}),
		"not previewed": open(explainReceiptA, explainRecordID(2), 1, "body "+explainRecordID(2), nil),
		"not evaluated": open(explainReceiptA, explainRecordID(9), 1, "x", nil),
	}
	for name, evidence := range openRefusals {
		if _, err := runExplain(t, receipts(), "--receipt", explainReceiptA, "--open", writeExplainFile(t, evidence)); core.Code(err) != "INVALID_REQUEST" {
			t.Errorf("open %s: %v", name, err)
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

// The API bounds each page by encoded bytes as well as count: 378-byte rows
// fit about 81 to a 30 KiB page, so 10000 candidates need 124 pages even at
// the default limit of 100. The chain is bounded by candidates, not pages.
func TestExplainAcceptsByteLimitedPagesUpToTheCandidateBound(t *testing.T) {
	r := &fakeExplainReceipt{seal: explainSeal('a'), candidates: explainManyCandidates(10000), maxRows: 81}
	result, err := runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: r}, "--receipt", explainReceiptA, "--rows", "0")
	if err != nil {
		t.Fatal(err)
	}
	receipt := result["receipt"].(map[string]any)
	if receipt["chain"] != "complete" || receipt["evaluated"].(float64) != 10000 || receipt["pages"].(float64) != 124 || r.calls != 124 {
		t.Fatalf("byte-limited chain: %v calls %d", receipt, r.calls)
	}
	// One past the bound refuses, wherever the extra row falls.
	over := &fakeExplainReceipt{seal: explainSeal('a'), candidates: explainManyCandidates(10001), maxRows: 81}
	if _, err := runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: over}, "--receipt", explainReceiptA); core.Code(err) != "REPLAY_INCOMPLETE" || !strings.Contains(err.Error(), "more than 10000 candidates") {
		t.Fatalf("10001 candidates: %v", err)
	}
	// A continued page without rows makes no progress and refuses.
	stall := &fakeExplainReceipt{seal: explainSeal('a'), candidates: explainManyCandidates(300), maxRows: 81,
		tamper: func(call int, p *core.ExplanationPage) {
			if call == 2 {
				// No rows, and a cursor that repeats the previous page's
				// last entry: only the forward-progress rule refuses this.
				prev := explainManyCandidates(300)[80]
				p.Candidates, p.NextAfterRecordID, p.NextAfterVersion = nil, prev.RecordID, prev.Version
			}
		}}
	if _, err := runExplain(t, map[string]*fakeExplainReceipt{explainReceiptA: stall}, "--receipt", explainReceiptA); core.Code(err) != "REPLAY_INCOMPLETE" {
		t.Fatalf("stalled continuation: %v", err)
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
