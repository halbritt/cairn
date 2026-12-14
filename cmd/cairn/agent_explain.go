package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

// cairn agent explain summarizes one caller-owned historical receipt from its
// complete explain-page chain, or compares two such receipts. It reads only
// retained metadata through the caller's own profile: it never reruns a query,
// reconstructs a score or infers a rank, and anything the receipt did not
// record is reported as unknown.

const agentExplainHelp = `Usage: cairn agent [--token-file FILE] [--socket PATH] explain --receipt RECEIPT_ID
           [--receipt RECEIPT_ID] [--record RECORD_ID]... [--search FILE]...
           [--open FILE]... [--page-size N] [--rows N]

Summarize one historical receipt you own, or compare two. The command reads the
receipt's complete explain-page chain with your profile and reports only what
the receipt recorded: each evaluated record's version, rank, reason and packing
bytes, the seal and the coverage. It does not rerun the search. Anything the
receipt did not record is unknown.

  --receipt     receipt to explain; give it twice to compare two receipts
  --record      record to report even if the receipt did not evaluate it
  --search      your saved search output for one of the receipts; adds the
                semantic discovery state and checks the previews it lists
  --open        open evidence for one of the receipts: a JSON object with
                "pull_arguments" from that search and "result", the saved
                whole-pull output
  --page-size   explain-page limit per call, 1-100 (default 100)
  --rows        most candidate or difference rows to list (default 50)

Any refused page, a withdrawn or no longer disclosable member, or a broken
chain makes the whole result unavailable; no partial summary is printed.
`

var (
	explainUUID        = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	explainSealPattern = regexp.MustCompile(`^blake3:[0-9a-f]{64}$`)
)

// explainMaxCandidates is the API's bound on a retained candidate set. Pages
// are limited by encoded bytes as well as count, so the number of pages is not
// bounded by limit; the chain is bounded by its cumulative candidates instead,
// and every continued page must make forward progress.
const explainMaxCandidates = 10000

// explainEvidenceLimit bounds each caller-supplied evidence file; it is
// enforced while reading.
const explainEvidenceLimit = 8 << 20

type explainList []string

func (l *explainList) String() string     { return strings.Join(*l, ",") }
func (l *explainList) Set(v string) error { *l = append(*l, v); return nil }

type explainChain struct {
	ReceiptID          string
	Seal               string
	ExplanationVersion int
	Coverage           string
	Pages              int
	Candidates         []core.CandidateReference
	byRecord           map[string]core.CandidateReference
}

// explainPageCaller is the one API call this command makes.
type explainPageCaller func(ctx context.Context, req core.ExplainPageRequest) (json.RawMessage, error)

func agentExplain(ctx context.Context, client *localapi.Client, args []string) (any, error) {
	return runAgentExplain(ctx, func(ctx context.Context, req core.ExplainPageRequest) (json.RawMessage, error) {
		var raw json.RawMessage
		err := client.Call(ctx, "explain-page", req, &raw)
		return raw, err
	}, args)
}

func runAgentExplain(ctx context.Context, call explainPageCaller, args []string) (any, error) {
	f := flag.NewFlagSet("agent explain", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var receipts, records, searches, opens explainList
	f.Var(&receipts, "receipt", "")
	f.Var(&records, "record", "")
	f.Var(&searches, "search", "")
	f.Var(&opens, "open", "")
	pageSize := f.Int("page-size", 100, "")
	rows := f.Int("rows", 50, "")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return commandHelp(agentExplainHelp), nil
		}
		return nil, invalid(err.Error())
	}
	switch {
	case f.NArg() != 0:
		return nil, invalid("explain takes only flags")
	case len(receipts) != 1 && len(receipts) != 2:
		return nil, invalid("explain needs one --receipt, or two to compare")
	case len(receipts) == 2 && receipts[0] == receipts[1]:
		return nil, invalid("compare two different receipts")
	case *pageSize < 1 || *pageSize > 100:
		return nil, invalid("--page-size must be 1-100")
	case *rows < 0 || *rows > 10000:
		return nil, invalid("--rows must be 0-10000")
	}
	for _, id := range append(append([]string{}, receipts...), records...) {
		if !explainUUID.MatchString(id) {
			return nil, invalid("receipt and record IDs must be lowercase UUIDs")
		}
	}
	chains := make([]explainChain, len(receipts))
	for i, id := range receipts {
		chain, err := readExplainChain(ctx, call, id, *pageSize)
		if err != nil {
			return nil, err
		}
		chains[i] = chain
	}
	semantic := map[string]explainSemantic{}
	for _, path := range searches {
		id, state, err := readExplainSearch(path, chains)
		if err != nil {
			return nil, err
		}
		if _, dup := semantic[id]; dup {
			return nil, invalid("give at most one --search per receipt")
		}
		semantic[id] = state
	}
	opened := map[string]map[string]string{}
	for _, path := range opens {
		id, record, err := readExplainOpen(path, chains)
		if err != nil {
			return nil, err
		}
		if opened[id] == nil {
			opened[id] = map[string]string{}
		}
		opened[id][record] = "caller_evidence"
	}
	if len(chains) == 1 {
		return summarizeExplainChain(chains[0], records, semantic[chains[0].ReceiptID], opened[chains[0].ReceiptID], *rows), nil
	}
	return compareExplainChains(chains, records, semantic, opened, *rows)
}

// readExplainChain follows every explain-page from the start. The chain is
// complete only when each page belongs to the same sealed receipt, entries
// strictly ascend by record ID and version across pages, each cursor is the
// last entry of its page, and the final page reports no more.
func readExplainChain(ctx context.Context, call explainPageCaller, receiptID string, limit int) (explainChain, error) {
	chain := explainChain{ReceiptID: receiptID, byRecord: map[string]core.CandidateReference{}}
	incomplete := func(detail string) (explainChain, error) {
		return explainChain{}, &core.Error{Code: "REPLAY_INCOMPLETE", Message: "receipt " + receiptID + " explanation chain is incomplete: " + detail + "; no partial result"}
	}
	req := core.ExplainPageRequest{ReceiptID: receiptID, Limit: limit}
	lastID, lastVersion := "", 0
	for {
		raw, err := call(ctx, req)
		if err != nil {
			if core.Code(err) == "PAYLOAD_UNAVAILABLE" {
				return explainChain{}, &core.Error{Code: "PAYLOAD_UNAVAILABLE", Message: "receipt " + receiptID + " inspection is unavailable: a required member was withdrawn or is no longer disclosable to this profile; no partial result"}
			}
			return explainChain{}, err
		}
		var page core.ExplanationPage
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&page) != nil {
			return incomplete("a page is not a supported explanation page")
		}
		chain.Pages++
		switch {
		case page.Schema != "cairn.receipt-candidates/1" || !page.Historical || page.ReceiptID != receiptID:
			return incomplete("a page names another receipt or format")
		case !explainSealPattern.MatchString(page.Seal):
			return incomplete("a page has no valid seal")
		case page.Coverage != "retained_evaluated_set" || page.ExplanationVersion != 2:
			return incomplete("a page has unsupported coverage or explanation version")
		case chain.Pages > 1 && (page.Seal != chain.Seal || page.Coverage != chain.Coverage || page.ExplanationVersion != chain.ExplanationVersion):
			return incomplete("pages disagree on seal, coverage or explanation version")
		case len(page.Candidates) > limit:
			return incomplete("a page holds more entries than requested")
		}
		chain.Seal, chain.Coverage, chain.ExplanationVersion = page.Seal, page.Coverage, page.ExplanationVersion
		for _, c := range page.Candidates {
			if !explainUUID.MatchString(c.RecordID) || c.Version < 1 || c.Rank < 0 || c.Reason == "" {
				return incomplete("an entry lacks a record, version, rank or reason")
			}
			if c.RecordID < lastID || (c.RecordID == lastID && c.Version <= lastVersion) {
				return incomplete("entries are out of order or repeated")
			}
			if _, dup := chain.byRecord[c.RecordID]; dup {
				return incomplete("a record appears with two versions")
			}
			if len(chain.Candidates) == explainMaxCandidates {
				return incomplete(fmt.Sprintf("more than %d candidates, beyond the retained bound", explainMaxCandidates))
			}
			lastID, lastVersion = c.RecordID, c.Version
			chain.byRecord[c.RecordID] = c
			chain.Candidates = append(chain.Candidates, c)
		}
		if !page.More {
			if page.NextAfterRecordID != "" || page.NextAfterVersion != 0 {
				return incomplete("the last page carries a cursor")
			}
			return chain, nil
		}
		if len(page.Candidates) == 0 || page.NextAfterRecordID != lastID || page.NextAfterVersion != lastVersion {
			return incomplete("a continuation cursor does not name the page's last entry")
		}
		req.AfterRecordID, req.AfterVersion = lastID, lastVersion
	}
}

var explainBudgetReasons = map[string]bool{"OPTIONAL_BUDGET": true, "TOTAL_BUDGET": true, "WINDOW_BUDGET": true, "CATEGORY_BUDGET": true, "WHOLE_PULL_BUDGET": true}

// explainOutcome groups a recorded reason; the reason itself is always shown.
func explainOutcome(reason string) string {
	switch {
	case reason == "SELECTED":
		return "delivered"
	case reason == "INDEXED":
		return "previewed"
	case explainBudgetReasons[reason]:
		return "omitted_budget"
	case reason == "BROWSE_OFFSET" || reason == "PAGE_OFFSET":
		return "omitted_offset"
	case reason == "REDUNDANT":
		return "omitted_redundant"
	case strings.HasPrefix(reason, "NO_") || reason == "KIND_FILTERED":
		return "not_matched"
	}
	return "excluded"
}

type explainRecord struct {
	RecordID   string  `json:"record_id"`
	Evaluated  string  `json:"evaluated"`
	Version    *int    `json:"version"`
	Rank       *int    `json:"rank"`
	RankState  string  `json:"rank_state"`
	Reason     *string `json:"reason"`
	Outcome    string  `json:"outcome"`
	Previewed  string  `json:"previewed"`
	Opened     string  `json:"opened"`
	CostBytes  *int    `json:"cost_bytes"`
	CostState  string  `json:"cost_state"`
	BodySHA256 *string `json:"body_sha256,omitempty"`
	Note       string  `json:"note,omitempty"`
}

func explainRecordFor(chain explainChain, recordID string, opened map[string]string) explainRecord {
	c, ok := chain.byRecord[recordID]
	if !ok {
		return explainRecord{RecordID: recordID, Evaluated: "unknown", RankState: "unknown", Outcome: "unknown", Previewed: "unknown", Opened: "unknown", CostState: "unknown",
			Note: "not in this receipt's retained evaluated set; the receipt does not say whether the record existed then or why it was not evaluated"}
	}
	version, rank, reason := c.Version, c.Rank, c.Reason
	r := explainRecord{RecordID: recordID, Evaluated: "yes", Version: &version, Rank: &rank, RankState: "ranked", Reason: &reason,
		Outcome: explainOutcome(c.Reason), Previewed: "no", Opened: "unknown", CostBytes: c.Cost, CostState: "recorded", BodySHA256: c.BodySHA256}
	if c.Rank == 0 {
		r.Rank, r.RankState = nil, "unranked"
	}
	switch r.Outcome {
	case "previewed":
		r.Previewed = "yes"
	case "delivered":
		r.Previewed = "delivered_in_package"
	}
	if c.Cost == nil {
		r.CostState = "unknown"
	}
	if opened[recordID] != "" {
		r.Opened = opened[recordID]
	}
	return r
}

type explainSemantic struct {
	State    string `json:"state"`
	Degraded *bool  `json:"degraded"`
	Source   string `json:"source"`
}

func explainSemanticFor(s explainSemantic) explainSemantic {
	if s.Source == "" {
		return explainSemantic{State: "unknown", Source: "not recorded on explain pages; pass your saved search output with --search"}
	}
	return s
}

type explainSummary struct {
	ReceiptID          string          `json:"receipt_id"`
	Seal               string          `json:"seal"`
	ExplanationVersion int             `json:"explanation_version"`
	Coverage           string          `json:"coverage"`
	Chain              string          `json:"chain"`
	Pages              int             `json:"pages"`
	Evaluated          int             `json:"evaluated"`
	Outcomes           map[string]int  `json:"outcomes"`
	Reasons            map[string]int  `json:"reasons"`
	Ranked             int             `json:"ranked"`
	Unranked           int             `json:"unranked"`
	CostUnknown        int             `json:"cost_unknown"`
	Opened             int             `json:"opened_with_evidence"`
	Semantic           explainSemantic `json:"semantic"`
}

func explainSummaryOf(chain explainChain, semantic explainSemantic, opened map[string]string) explainSummary {
	s := explainSummary{ReceiptID: chain.ReceiptID, Seal: chain.Seal, ExplanationVersion: chain.ExplanationVersion, Coverage: chain.Coverage,
		Chain: "complete", Pages: chain.Pages, Evaluated: len(chain.Candidates), Outcomes: map[string]int{}, Reasons: map[string]int{},
		Opened: len(opened), Semantic: explainSemanticFor(semantic)}
	for _, c := range chain.Candidates {
		s.Outcomes[explainOutcome(c.Reason)]++
		s.Reasons[c.Reason]++
		if c.Rank == 0 {
			s.Unranked++
		} else {
			s.Ranked++
		}
		if c.Cost == nil {
			s.CostUnknown++
		}
	}
	return s
}

var explainLimits = []string{
	"historical: built from retained receipt metadata; no query was rerun and no score was reconstructed",
	"evaluated means the record is in the receipt's retained evaluated set; records skipped before evaluation are not listed and stay unknown",
	"rank is the recorded pre-packing rank; 0 is reported as unranked, not inferred",
	"cost_bytes is the recorded packing cost, not the cost of a later pull; unrecorded cost is unknown",
	"opened is unknown unless --open evidence binds a whole pull to this receipt; that evidence is supplied by the caller, not attested by the API",
	"the seal is reported, not verified",
}

func summarizeExplainChain(chain explainChain, records []string, semantic explainSemantic, opened map[string]string, rows int) any {
	listed := []explainRecord{}
	for i, c := range chain.Candidates {
		if i >= rows {
			break
		}
		listed = append(listed, explainRecordFor(chain, c.RecordID, opened))
	}
	asked := []explainRecord{}
	for _, id := range records {
		asked = append(asked, explainRecordFor(chain, id, opened))
	}
	return struct {
		Schema     string          `json:"schema"`
		Historical bool            `json:"historical"`
		Receipt    explainSummary  `json:"receipt"`
		Records    []explainRecord `json:"records"`
		Candidates []explainRecord `json:"candidates"`
		Truncated  int             `json:"candidates_not_listed"`
		Limits     []string        `json:"limits"`
	}{"cairn.receipt-explanation/1", true, explainSummaryOf(chain, semantic, opened), asked, listed, len(chain.Candidates) - len(listed), explainLimits}
}

type explainDifference struct {
	RecordID string        `json:"record_id"`
	Changes  []string      `json:"changes"`
	First    explainRecord `json:"first"`
	Second   explainRecord `json:"second"`
}

func compareExplainChains(chains []explainChain, records []string, semantic map[string]explainSemantic, opened map[string]map[string]string, rows int) (any, error) {
	a, b := chains[0], chains[1]
	ids := map[string]bool{}
	for _, chain := range chains {
		for id := range chain.byRecord {
			ids[id] = true
		}
	}
	ordered := make([]string, 0, len(ids))
	for id := range ids {
		ordered = append(ordered, id)
	}
	sort.Strings(ordered)
	counts := map[string]int{}
	differences := []explainDifference{}
	total := 0
	for _, id := range ordered {
		d := explainDifferenceFor(a, b, id, opened)
		for _, change := range d.Changes {
			counts[change]++
		}
		if len(d.Changes) == 0 {
			counts["unchanged"]++
			continue
		}
		total++
		if len(differences) < rows {
			differences = append(differences, d)
		}
	}
	asked := []explainDifference{}
	for _, id := range records {
		asked = append(asked, explainDifferenceFor(a, b, id, opened))
	}
	return struct {
		Schema      string              `json:"schema"`
		Historical  bool                `json:"historical"`
		Receipts    []explainSummary    `json:"receipts"`
		SameSeal    bool                `json:"same_seal"`
		Counts      map[string]int      `json:"counts"`
		Records     []explainDifference `json:"records"`
		Differences []explainDifference `json:"differences"`
		Truncated   int                 `json:"differences_not_listed"`
		Limits      []string            `json:"limits"`
	}{"cairn.receipt-comparison/1", true,
		[]explainSummary{explainSummaryOf(a, semantic[a.ReceiptID], opened[a.ReceiptID]), explainSummaryOf(b, semantic[b.ReceiptID], opened[b.ReceiptID])},
		a.Seal == b.Seal, counts, asked, differences, total - len(differences),
		append([]string{"a record evaluated by only one receipt is unknown in the other: the other receipt does not say why it was absent"}, explainLimits...)}, nil
}

// explainDifferenceFor names each recorded fact that differs. A fact that one
// side did not record is reported as unknown, never as a change.
func explainDifferenceFor(a, b explainChain, id string, opened map[string]map[string]string) explainDifference {
	first, second := explainRecordFor(a, id, opened[a.ReceiptID]), explainRecordFor(b, id, opened[b.ReceiptID])
	d := explainDifference{RecordID: id, Changes: []string{}, First: first, Second: second}
	switch {
	case first.Evaluated != "yes" && second.Evaluated != "yes":
		d.Changes = append(d.Changes, "evaluated_by_neither")
		return d
	case first.Evaluated != "yes":
		d.Changes = append(d.Changes, "only_second")
		return d
	case second.Evaluated != "yes":
		d.Changes = append(d.Changes, "only_first")
		return d
	}
	if *first.Version != *second.Version {
		d.Changes = append(d.Changes, "version")
	}
	if first.RankState != second.RankState || (first.Rank != nil && *first.Rank != *second.Rank) {
		d.Changes = append(d.Changes, "rank")
	}
	if *first.Reason != *second.Reason {
		d.Changes = append(d.Changes, "reason")
	}
	switch {
	case first.CostBytes == nil || second.CostBytes == nil:
		if first.CostBytes != nil || second.CostBytes != nil {
			d.Changes = append(d.Changes, "cost_unknown_on_one_side")
		}
	case *first.CostBytes != *second.CostBytes:
		d.Changes = append(d.Changes, "cost_bytes")
	}
	return d
}

// readExplainJSON reads a small caller file, unwrapping a saved CLI envelope.
func readExplainJSON(path string, into any) error {
	file, err := os.Open(path)
	if err != nil {
		return invalid(err.Error())
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, explainEvidenceLimit+1))
	if err != nil {
		return invalid(err.Error())
	}
	if len(data) > explainEvidenceLimit {
		return invalid(path + " is larger than 8 MiB")
	}
	return decodeExplainJSON(path, data, into)
}

func decodeExplainJSON(label string, data []byte, into any) error {
	var envelope struct {
		Schema string          `json:"schema"`
		OK     *bool           `json:"ok"`
		Data   json.RawMessage `json:"data"`
	}
	if json.Unmarshal(data, &envelope) == nil && envelope.Schema == "cairn.response/1" {
		if envelope.OK == nil || !*envelope.OK || len(envelope.Data) == 0 {
			return invalid(label + " holds a failed response")
		}
		data = envelope.Data
	}
	if json.Unmarshal(data, into) != nil {
		return invalid(label + " is not the expected JSON")
	}
	return nil
}

func explainChainFor(chains []explainChain, receiptID string) (explainChain, bool) {
	for _, chain := range chains {
		if chain.ReceiptID == receiptID {
			return chain, true
		}
	}
	return explainChain{}, false
}

// readExplainSearch accepts saved search output only when it names one of the
// receipts, carries its seal and lists exactly the records that receipt
// recorded as previewed, with the same versions and body digests.
func readExplainSearch(path string, chains []explainChain) (string, explainSemantic, error) {
	var view struct {
		ReceiptID  string `json:"receipt_id"`
		SourceSeal string `json:"source_seal"`
		Discovery  *struct {
			State string `json:"state"`
		} `json:"discovery"`
		Index []struct {
			RecordID   string `json:"record_id"`
			Version    int    `json:"version"`
			BodySHA256 string `json:"body_sha256"`
		} `json:"index"`
	}
	if err := readExplainJSON(path, &view); err != nil {
		return "", explainSemantic{}, err
	}
	chain, ok := explainChainFor(chains, view.ReceiptID)
	if !ok {
		return "", explainSemantic{}, invalid(path + " is not the search output of an explained receipt")
	}
	if view.SourceSeal != chain.Seal {
		return "", explainSemantic{}, invalid(path + " has a different seal from receipt " + chain.ReceiptID)
	}
	listed := map[string]bool{}
	for _, entry := range view.Index {
		c, found := chain.byRecord[entry.RecordID]
		if !found || c.Reason != "INDEXED" || c.Version != entry.Version || listed[entry.RecordID] || (c.BodySHA256 != nil && *c.BodySHA256 != entry.BodySHA256) {
			return "", explainSemantic{}, invalid(path + " lists a preview the receipt did not record")
		}
		listed[entry.RecordID] = true
	}
	for _, c := range chain.Candidates {
		if c.Reason == "INDEXED" && !listed[c.RecordID] {
			return "", explainSemantic{}, invalid(path + " omits a preview the receipt recorded")
		}
	}
	s := explainSemantic{State: "not_requested", Source: "supplied search output (seal matched)"}
	if view.Discovery != nil {
		s.State = view.Discovery.State
		switch s.State {
		case "ready", "not_needed":
			degraded := false
			s.Degraded = &degraded
		case "unavailable", "invalid_result":
			degraded := true
			s.Degraded = &degraded
		default:
			s.State = "unknown"
		}
	}
	return view.ReceiptID, s, nil
}

// readExplainOpen accepts open evidence only for a whole pull made with one
// receipt's pull arguments, returning a version that receipt previewed or
// delivered, whose body matches the digest the receipt retained.
func readExplainOpen(path string, chains []explainChain) (string, string, error) {
	var evidence struct {
		PullArguments struct {
			ReceiptID string `json:"receipt_id"`
			Handle    string `json:"handle"`
		} `json:"pull_arguments"`
		Result json.RawMessage `json:"result"`
	}
	if err := readExplainJSON(path, &evidence); err != nil {
		return "", "", err
	}
	chain, ok := explainChainFor(chains, evidence.PullArguments.ReceiptID)
	if !ok || evidence.PullArguments.Handle == "" {
		return "", "", invalid(path + " does not hold pull arguments from an explained receipt")
	}
	var result struct {
		Span      json.RawMessage `json:"span"`
		Selection struct {
			Record struct {
				RecordID string `json:"record_id"`
				Version  int    `json:"version"`
				Body     string `json:"body"`
			} `json:"record"`
		} `json:"selection"`
	}
	if len(bytes.TrimSpace(evidence.Result)) == 0 {
		return "", "", invalid(path + " has no pull result")
	}
	if err := decodeExplainJSON(path+" result", evidence.Result, &result); err != nil {
		return "", "", err
	}
	if len(result.Span) > 0 && string(result.Span) != "null" {
		return "", "", invalid(path + " holds a partial pull; only a whole pull is open evidence")
	}
	record := result.Selection.Record
	c, found := chain.byRecord[record.RecordID]
	switch {
	case !found || c.Version != record.Version:
		return "", "", invalid(path + " pulled a record version the receipt did not evaluate")
	case c.Reason != "INDEXED" && c.Reason != "SELECTED":
		return "", "", invalid(path + " pulled a record the receipt did not preview or deliver")
	case c.BodySHA256 == nil:
		return "", "", invalid(path + ": the receipt retained no body digest to bind the pull to")
	}
	sum := sha256.Sum256([]byte(record.Body))
	if hex.EncodeToString(sum[:]) != *c.BodySHA256 {
		return "", "", invalid(fmt.Sprintf("%s: the pulled body does not match the digest receipt %s retained", path, chain.ReceiptID))
	}
	return chain.ReceiptID, record.RecordID, nil
}
