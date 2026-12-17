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
           [--body FILE]... [--page-size N] [--rows N]

Summarize one historical receipt you own, or compare two. The command reads the
receipt's complete explain-page chain with your profile and reports only what
the receipt recorded: each evaluated record's version, rank, reason and packing
bytes, the seal and the coverage. It does not rerun the search. Anything the
receipt did not record is unknown.

  --receipt     receipt to explain; give it twice to compare two receipts
  --record      record to report even if the receipt did not evaluate it
  --search      your saved search output for one of the receipts; adds the
                semantic discovery state and checks the previews it lists
  --body        your saved output of a whole pull; marks a version in each
                receipt whose own retained digest matches its body. This shows
                content, not which receipt the pull used, so opened stays
                unknown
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
const explainMaxCandidates = core.MaxScopedCandidates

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
	var receipts, records, searches, bodies explainList
	f.Var(&receipts, "receipt", "")
	f.Var(&records, "record", "")
	f.Var(&searches, "search", "")
	f.Var(&bodies, "body", "")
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
	content := explainContent{}
	for _, path := range bodies {
		key, digest, err := readExplainBody(path, chains)
		if err != nil {
			return nil, err
		}
		if content[key] == nil {
			content[key] = map[string]bool{}
		}
		content[key][digest] = true
	}
	if len(chains) == 1 {
		return summarizeExplainChain(chains[0], records, semantic[chains[0].ReceiptID], content, *rows), nil
	}
	return compareExplainChains(chains, records, semantic, content, *rows)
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
		if detail := explainPageShape(raw); detail != "" {
			return incomplete(detail)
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

// Wire fields the API always sends. A missing field must not decode to an
// observed zero: missing "more" would end the chain, missing "rank" would read
// as unranked. Nullable fields must be present but may be null (unknown).
var (
	explainPageFields          = []string{"schema", "historical", "receipt_id", "explanation_version", "seal", "coverage", "candidates", "more"}
	explainCandidateFields     = []string{"record_id", "version", "reason", "rank", "lexical_matches", "scope_specificity", "mandatory", "exact_text_match", "entity_match", "failure_match", "facts_present"}
	explainCandidateNullFields = []string{"cost_bytes", "idf_score", "semantic_score", "body_sha256"}
)

// explainPageShape returns why a page lacks a required field, or "".
func explainPageShape(raw []byte) string {
	var page map[string]json.RawMessage
	if json.Unmarshal(raw, &page) != nil {
		return "a page is not a JSON object"
	}
	for _, key := range explainPageFields {
		if value, ok := page[key]; !ok || string(value) == "null" {
			return "a page has no " + key
		}
	}
	var candidates []map[string]json.RawMessage
	if json.Unmarshal(page["candidates"], &candidates) != nil {
		return "a page's candidates are not a list of objects"
	}
	for _, c := range candidates {
		for _, key := range explainCandidateFields {
			if value, ok := c[key]; !ok || string(value) == "null" {
				return "an entry has no " + key
			}
		}
		for _, key := range explainCandidateNullFields {
			if _, ok := c[key]; !ok {
				return "an entry has no " + key + " field"
			}
		}
	}
	return ""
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
	Content    string  `json:"content_evidence"`
	CostBytes  *int    `json:"cost_bytes"`
	CostState  string  `json:"cost_state"`
	BodySHA256 *string `json:"body_sha256,omitempty"`
	Note       string  `json:"note,omitempty"`
}

// explainContent holds the SHA-256 of each supplied whole-pull body, keyed by
// explainContentKey. A body is evidence for one receipt's candidate only when
// that receipt retained a digest and it equals the body's: see matches.
type explainContent map[string]map[string]bool

// matches is the one predicate every row, difference and summary uses. It is
// per candidate, so a body matching receipt A's digest never marks receipt B's
// entry for the same version when B retained no digest or a different one.
func (content explainContent) matches(c core.CandidateReference) bool {
	return c.BodySHA256 != nil && content[explainContentKey(c.RecordID, c.Version)][*c.BodySHA256]
}

func explainContentKey(recordID string, version int) string {
	return fmt.Sprintf("%s@%d", recordID, version)
}

// explainRecordFor reports recorded facts only. opened is always unknown:
// explain-pages record no opens, and a saved pull output names no receipt or
// handle, so no artifact here can show which receipt a record was opened
// through. A matching body is reported separately as content evidence.
func explainRecordFor(chain explainChain, recordID string, content explainContent) explainRecord {
	c, ok := chain.byRecord[recordID]
	if !ok {
		return explainRecord{RecordID: recordID, Evaluated: "unknown", RankState: "unknown", Outcome: "unknown", Previewed: "unknown", Opened: "unknown", Content: "none", CostState: "unknown",
			Note: "not in this receipt's retained evaluated set; the receipt does not say whether the record existed then or why it was not evaluated"}
	}
	version, rank, reason := c.Version, c.Rank, c.Reason
	r := explainRecord{RecordID: recordID, Evaluated: "yes", Version: &version, Rank: &rank, RankState: "ranked", Reason: &reason,
		Outcome: explainOutcome(c.Reason), Previewed: "no", Opened: "unknown", Content: "none", CostBytes: c.Cost, CostState: "recorded", BodySHA256: c.BodySHA256}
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
	if content.matches(c) {
		r.Content = "supplied_body_matches_retained_digest"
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
	ContentMatches     int             `json:"content_evidence_matches"`
	Semantic           explainSemantic `json:"semantic"`
}

func explainSummaryOf(chain explainChain, semantic explainSemantic, content explainContent) explainSummary {
	s := explainSummary{ReceiptID: chain.ReceiptID, Seal: chain.Seal, ExplanationVersion: chain.ExplanationVersion, Coverage: chain.Coverage,
		Chain: "complete", Pages: chain.Pages, Evaluated: len(chain.Candidates), Outcomes: map[string]int{}, Reasons: map[string]int{},
		Semantic: explainSemanticFor(semantic)}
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
		if content.matches(c) {
			s.ContentMatches++
		}
	}
	return s
}

var explainLimits = []string{
	"historical: built from retained receipt metadata; no query was rerun and no score was reconstructed",
	"evaluated means the record is in the receipt's retained evaluated set; records skipped before evaluation are not listed and stay unknown",
	"rank is the recorded pre-packing rank; 0 is reported as unranked, not inferred",
	"cost_bytes is the recorded packing cost, not the cost of a later pull; unrecorded cost is unknown",
	"opened is always unknown: explain pages record no opens and a saved pull names no receipt or handle; content_evidence shows only that a supplied body matches the retained digest of that version, not that this receipt opened it",
	"the seal is reported, not verified",
}

func summarizeExplainChain(chain explainChain, records []string, semantic explainSemantic, content explainContent, rows int) any {
	listed := []explainRecord{}
	for i, c := range chain.Candidates {
		if i >= rows {
			break
		}
		listed = append(listed, explainRecordFor(chain, c.RecordID, content))
	}
	asked := []explainRecord{}
	for _, id := range records {
		asked = append(asked, explainRecordFor(chain, id, content))
	}
	return struct {
		Schema     string          `json:"schema"`
		Historical bool            `json:"historical"`
		Receipt    explainSummary  `json:"receipt"`
		Records    []explainRecord `json:"records"`
		Candidates []explainRecord `json:"candidates"`
		Truncated  int             `json:"candidates_not_listed"`
		Limits     []string        `json:"limits"`
	}{"cairn.receipt-explanation/1", true, explainSummaryOf(chain, semantic, content), asked, listed, len(chain.Candidates) - len(listed), explainLimits}
}

type explainDifference struct {
	RecordID string        `json:"record_id"`
	Changes  []string      `json:"changes"`
	First    explainRecord `json:"first"`
	Second   explainRecord `json:"second"`
}

func compareExplainChains(chains []explainChain, records []string, semantic map[string]explainSemantic, content explainContent, rows int) (any, error) {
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
		d := explainDifferenceFor(a, b, id, content)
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
		asked = append(asked, explainDifferenceFor(a, b, id, content))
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
		[]explainSummary{explainSummaryOf(a, semantic[a.ReceiptID], content), explainSummaryOf(b, semantic[b.ReceiptID], content)},
		a.Seal == b.Seal, counts, asked, differences, total - len(differences),
		append([]string{"a record evaluated by only one receipt is unknown in the other: the other receipt does not say why it was absent"}, explainLimits...)}, nil
}

// explainDifferenceFor names each recorded fact that differs. A fact that one
// side did not record is reported as unknown, never as a change.
func explainDifferenceFor(a, b explainChain, id string, content explainContent) explainDifference {
	first, second := explainRecordFor(a, id, content), explainRecordFor(b, id, content)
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

// readExplainBody accepts a saved whole-pull output and returns its record
// version key and body SHA-256. At least one explained receipt must have
// evaluated that version and retained the same digest, or the file is
// refused. Which receipts it counts for is decided per candidate by
// explainContent.matches. It establishes content only: the output names no
// receipt or handle, so it is never attributed to a receipt as an open.
func readExplainBody(path string, chains []explainChain) (string, string, error) {
	var result struct {
		Span      json.RawMessage `json:"span"`
		Selection *struct {
			Record *struct {
				RecordID string  `json:"record_id"`
				Version  int     `json:"version"`
				Body     *string `json:"body"`
			} `json:"record"`
		} `json:"selection"`
	}
	if err := readExplainJSON(path, &result); err != nil {
		return "", "", err
	}
	if result.Selection == nil || result.Selection.Record == nil || result.Selection.Record.Body == nil {
		return "", "", invalid(path + " is not a saved pull output")
	}
	if len(result.Span) > 0 && string(result.Span) != "null" {
		return "", "", invalid(path + " holds a partial pull; only a whole body can match a retained digest")
	}
	record := result.Selection.Record
	sum := sha256.Sum256([]byte(*record.Body))
	key, digest := explainContentKey(record.RecordID, record.Version), hex.EncodeToString(sum[:])
	supplied := explainContent{key: {digest: true}}
	for _, chain := range chains {
		if c, found := chain.byRecord[record.RecordID]; found && supplied.matches(c) {
			return key, digest, nil
		}
	}
	return "", "", invalid(path + ": its body matches no retained digest of an evaluated record version")
}
