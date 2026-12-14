package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
	"golang.org/x/sys/unix"
)

const (
	historyDiffSchema           = "cairn.history-diff/1"
	historyDiffDefaultMaxBytes  = 131072
	historyDiffMaxBytesCeiling  = 262144
	historyDiffMinBytesFloor    = 512
	historyDiffMaxLinesPerSide  = 4096
	historyDiffMaxEditDistance  = 2048
	historyDiffContextLineCount = 3

	historyDiffHelp = `cairn agent history-diff --record UUID --from V1 --to V2 [--repo COLLECTION] [--max-bytes N]
cairn agent history-diff < request.json

Compare two exact retained versions of one record using authenticated history reads.
Builds a bounded local comparison from separate RepeatableRead history snapshots
with a metadata recheck before emitting output. Does not resolve replacements,
winners, or conflicts. Refuses coordination-envelope scopes, missing/excluded
sides, foreign repositories, and oversized diffs cleanly without partial output.

JSON input fields: {"record_id":"UUID","from_version":1,"to_version":2,"repo":"COLLECTION","max_bytes":131072}
`
)

var coordinationEnvelopeTaskPattern = regexp.MustCompile(`(?i)^(coordination|coordination-result)/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type historyDiffRequest struct {
	RecordID    string `json:"record_id"`
	FromVersion int    `json:"from_version"`
	ToVersion   int    `json:"to_version"`
	Repo        string `json:"repo,omitempty"`
	MaxBytes    int    `json:"max_bytes,omitempty"`
}

type historyDiffSide struct {
	Version        int       `json:"version"`
	Class          string    `json:"class"`
	Kind           string    `json:"kind"`
	WrittenAt      time.Time `json:"written_at"`
	ObservedWriter string    `json:"observed_writer"`
	Witness        string    `json:"witness"`
	BodySHA256     string    `json:"body_sha256"`
	BodyBytes      int       `json:"body_bytes"`
}

type historyDiffLine struct {
	Op   string `json:"op"`
	Text string `json:"text"`
}

type historyDiffHunk struct {
	FromStart int               `json:"from_start"`
	FromLines int               `json:"from_lines"`
	ToStart   int               `json:"to_start"`
	ToLines   int               `json:"to_lines"`
	Lines     []historyDiffLine `json:"lines"`
}

type historyDiffResult struct {
	Schema            string            `json:"schema"`
	Historical        bool              `json:"historical"`
	SeparateSnapshots bool              `json:"separate_snapshots"`
	RecordID          string            `json:"record_id"`
	CurrentVersion    int               `json:"current_version"`
	CurrentClass      string            `json:"current_class"`
	CurrentLifecycle  string            `json:"current_lifecycle"`
	From              historyDiffSide   `json:"from"`
	To                historyDiffSide   `json:"to"`
	TextChanged       bool              `json:"text_changed"`
	Note              string            `json:"note,omitempty"`
	Hunks             []historyDiffHunk `json:"hunks"`
}

func historyDiffUnavailable() error {
	return &core.Error{Code: "NOT_FOUND", Message: "version pair unavailable"}
}

func historyDiffBudgetRefused(message string) error {
	return &core.Error{Code: "BUDGET_REFUSED", Message: message}
}

func isCoordinationEnvelopeTask(taskID string) bool {
	return coordinationEnvelopeTaskPattern.MatchString(taskID)
}

func bodySHA256Hex(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func parseHistoryDiffRequest(args []string, input io.Reader) (historyDiffRequest, error) {
	if len(args) > 0 {
		f := flags("agent history-diff")
		recordID := f.String("record", "", "target record UUID")
		fromVer := f.Int("from", 0, "base positive version number")
		toVer := f.Int("to", 0, "compared positive version number")
		repo := f.String("repo", "", "optional repository guard")
		maxBytes := f.Int("max-bytes", 0, "maximum serialized JSON envelope bytes")
		if err := f.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return historyDiffRequest{}, err
			}
			return historyDiffRequest{}, invalid(err.Error())
		}
		req := historyDiffRequest{
			RecordID:    *recordID,
			FromVersion: *fromVer,
			ToVersion:   *toVer,
			Repo:        *repo,
			MaxBytes:    *maxBytes,
		}
		if f.NArg() > 0 {
			if f.NArg() != 3 || req.RecordID != "" || req.FromVersion != 0 || req.ToVersion != 0 {
				return historyDiffRequest{}, invalid("use flags (--record --from --to) or three positional arguments RECORD_UUID FROM_VERSION TO_VERSION")
			}
			v1, err1 := strconv.Atoi(f.Arg(1))
			v2, err2 := strconv.Atoi(f.Arg(2))
			if err1 != nil || err2 != nil {
				return historyDiffRequest{}, invalid("from and to versions must be integers")
			}
			req.RecordID, req.FromVersion, req.ToVersion = f.Arg(0), v1, v2
		}
		if err := ensureEmptyStdinWhenArgsProvided(input); err != nil {
			return historyDiffRequest{}, err
		}
		return validateHistoryDiffRequest(req)
	}
	limit := localapi.RequestBodyLimit("history")
	body, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil {
		return historyDiffRequest{}, err
	}
	if int64(len(body)) > limit {
		return historyDiffRequest{}, invalid("request exceeds byte limit")
	}
	var req historyDiffRequest
	if err := localapi.DecodeRequest(body, &req); err != nil {
		return historyDiffRequest{}, err
	}
	return validateHistoryDiffRequest(req)
}

func ensureEmptyStdinWhenArgsProvided(input io.Reader) error {
	if input == nil {
		return nil
	}
	// A terminal has no EOF until the user supplies one. Redirected input
	// still needs validation even when it starts with whitespace.
	if file, ok := input.(*os.File); ok {
		if _, err := unix.IoctlGetTermios(int(file.Fd()), unix.TCGETS); err == nil {
			return nil
		}
	}
	limit := localapi.RequestBodyLimit("history")
	extra, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil {
		return err
	}
	if int64(len(extra)) > limit {
		return invalid("request exceeds byte limit")
	}
	if len(strings.TrimSpace(string(extra))) > 0 {
		return invalid("cannot combine CLI flags with JSON stdin input")
	}
	return nil
}

func validateHistoryDiffRequest(req historyDiffRequest) (historyDiffRequest, error) {
	parsed, err := uuid.Parse(req.RecordID)
	if err != nil || parsed.String() != strings.ToLower(req.RecordID) {
		return historyDiffRequest{}, invalid("record_id must be a canonical UUID")
	}
	req.RecordID = parsed.String()
	if req.FromVersion < 1 || req.ToVersion < 1 || req.FromVersion >= math.MaxInt32 || req.ToVersion >= math.MaxInt32 {
		return historyDiffRequest{}, invalid("from_version and to_version must be integers between 1 and 2147483646")
	}
	if req.FromVersion == req.ToVersion {
		return historyDiffRequest{}, invalid("from_version and to_version must refer to two distinct versions")
	}
	if req.MaxBytes == 0 {
		req.MaxBytes = historyDiffDefaultMaxBytes
	} else if req.MaxBytes < historyDiffMinBytesFloor || req.MaxBytes > historyDiffMaxBytesCeiling {
		return historyDiffRequest{}, invalid("max_bytes must be between 512 and 262144")
	}
	if len(req.Repo) > 256 || (req.Repo != "" && strings.TrimSpace(req.Repo) == "") {
		return historyDiffRequest{}, invalid("invalid repo")
	}
	return req, nil
}

func collapseHistoryError(err error) error {
	if err == nil {
		return nil
	}
	code := core.Code(err)
	if code == "AUTHORITY_DENIED" && strings.Contains(err.Error(), "authentication required") {
		return err
	}
	switch code {
	case "NOT_FOUND", "PAYLOAD_UNAVAILABLE", "AUTHORITY_DENIED":
		return historyDiffUnavailable()
	default:
		return err
	}
}

func validateHistorySnapshot(res core.RecordHistory, recordID string, version int, expectedRepo string, requireBody bool) (core.HistoricalVersion, error) {
	if !res.Historical || res.RecordID != recordID || res.CurrentLifecycle == "tombstoned" || len(res.Versions) != 1 {
		return core.HistoricalVersion{}, historyDiffUnavailable()
	}
	v := res.Versions[0]
	if v.Version != version || !v.PayloadAvailable || v.Scope.Repo == "" || isCoordinationEnvelopeTask(v.Scope.TaskID) {
		return core.HistoricalVersion{}, historyDiffUnavailable()
	}
	if expectedRepo != "" && v.Scope.Repo != expectedRepo {
		return core.HistoricalVersion{}, historyDiffUnavailable()
	}
	if requireBody {
		if v.Body == nil || len(*v.Body) != v.BodyBytes || v.BodySHA256 == "" || bodySHA256Hex(*v.Body) != v.BodySHA256 {
			return core.HistoricalVersion{}, historyDiffUnavailable()
		}
	} else if v.Body != nil {
		return core.HistoricalVersion{}, historyDiffUnavailable()
	}
	return v, nil
}

func fetchExactHistoryVersion(ctx context.Context, client *localapi.Client, recordID, repo string, version int) (core.RecordHistory, core.HistoricalVersion, error) {
	var res core.RecordHistory
	req := core.RecordHistoryRequest{RecordID: recordID, Repo: repo, Version: version}
	if err := client.Call(ctx, "history", req, &res); err != nil {
		return core.RecordHistory{}, core.HistoricalVersion{}, collapseHistoryError(err)
	}
	v, err := validateHistorySnapshot(res, recordID, version, repo, true)
	return res, v, err
}

func recheckHistoryVersion(ctx context.Context, client *localapi.Client, recordID, repo string, prior core.HistoricalVersion) (core.RecordHistory, error) {
	var res core.RecordHistory
	req := core.RecordHistoryRequest{RecordID: recordID, Repo: repo, BeforeVersion: prior.Version + 1, Limit: 1}
	if err := client.Call(ctx, "history", req, &res); err != nil {
		return core.RecordHistory{}, collapseHistoryError(err)
	}
	v, err := validateHistorySnapshot(res, recordID, prior.Version, prior.Scope.Repo, false)
	if err != nil {
		return core.RecordHistory{}, err
	}
	if v.BodySHA256 != prior.BodySHA256 || v.BodyBytes != prior.BodyBytes || v.WrittenAt != prior.WrittenAt || v.ObservedWriter != prior.ObservedWriter ||
		v.Witness != prior.Witness || v.Class != prior.Class || v.Kind != prior.Kind {
		return core.RecordHistory{}, historyDiffUnavailable()
	}
	return res, nil
}

func historyDiffSideFrom(v core.HistoricalVersion) historyDiffSide {
	return historyDiffSide{
		Version:        v.Version,
		Class:          v.Class,
		Kind:           v.Kind,
		WrittenAt:      v.WrittenAt,
		ObservedWriter: v.ObservedWriter,
		Witness:        v.Witness,
		BodySHA256:     v.BodySHA256,
		BodyBytes:      v.BodyBytes,
	}
}

func agentHistoryDiff(ctx context.Context, client *localapi.Client, args []string, input io.Reader) (any, error) {
	req, err := parseHistoryDiffRequest(args, input)
	if err != nil {
		return nil, err
	}
	_, verA, err := fetchExactHistoryVersion(ctx, client, req.RecordID, req.Repo, req.FromVersion)
	if err != nil {
		return nil, err
	}
	_, verB, err := fetchExactHistoryVersion(ctx, client, req.RecordID, req.Repo, req.ToVersion)
	if err != nil {
		return nil, err
	}
	if verA.Scope.Repo != verB.Scope.Repo {
		return nil, historyDiffUnavailable()
	}
	if _, err := recheckHistoryVersion(ctx, client, req.RecordID, req.Repo, verA); err != nil {
		return nil, err
	}
	recheckB, err := recheckHistoryVersion(ctx, client, req.RecordID, req.Repo, verB)
	if err != nil {
		return nil, err
	}
	result := historyDiffResult{
		Schema:            historyDiffSchema,
		Historical:        true,
		SeparateSnapshots: true,
		RecordID:          req.RecordID,
		CurrentVersion:    recheckB.CurrentVersion,
		CurrentClass:      recheckB.CurrentClass,
		CurrentLifecycle:  recheckB.CurrentLifecycle,
		From:              historyDiffSideFrom(verA),
		To:                historyDiffSideFrom(verB),
		Hunks:             []historyDiffHunk{},
	}
	hunks, err := buildBoundedLineDiff(*verA.Body, *verB.Body)
	if err != nil {
		return nil, err
	}
	if *verA.Body == *verB.Body {
		result.Note = "no text change"
	} else {
		result.TextChanged = true
		result.Hunks = hunks
	}
	envelope, _ := commandEnvelope(result, nil)
	encoded, err := json.Marshal(envelope)
	if err != nil {
		return nil, err
	}
	if len(encoded)+1 > req.MaxBytes {
		return nil, historyDiffBudgetRefused("history-diff output exceeds byte budget")
	}
	return result, nil
}

func splitDiffLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func boundedMyersOps(a, b []string) ([]historyDiffLine, error) {
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	midA := a[prefix : len(a)-suffix]
	midB := b[prefix : len(b)-suffix]
	n, m := len(midA), len(midB)
	maxD := n + m
	if maxD > historyDiffMaxEditDistance {
		maxD = historyDiffMaxEditDistance
	}
	offset := maxD
	v := make([]int, 2*maxD+1)
	trace := make([][]int, 0, maxD+1)
	foundD := -1
	for d := 0; d <= maxD; d++ {
		snap := make([]int, len(v))
		copy(snap, v)
		trace = append(trace, snap)
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
				x = v[offset+k+1]
			} else {
				x = v[offset+k-1] + 1
			}
			y := x - k
			for x < n && y < m && midA[x] == midB[y] {
				x++
				y++
			}
			v[offset+k] = x
			if x >= n && y >= m {
				foundD = d
				break
			}
		}
		if foundD >= 0 {
			break
		}
	}
	if foundD < 0 {
		return nil, historyDiffBudgetRefused("history-diff exceeds edit distance budget")
	}
	rev := make([]historyDiffLine, 0, n+m)
	x, y := n, m
	for d := foundD; d > 0; d-- {
		prev := trace[d]
		k := x - y
		var prevK int
		if k == -d || (k != d && prev[offset+k-1] < prev[offset+k+1]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := prev[offset+prevK]
		prevY := prevX - prevK
		for x > prevX && y > prevY {
			x--
			y--
			rev = append(rev, historyDiffLine{Op: "context", Text: midA[x]})
		}
		if x == prevX {
			y--
			rev = append(rev, historyDiffLine{Op: "added", Text: midB[y]})
		} else {
			x--
			rev = append(rev, historyDiffLine{Op: "removed", Text: midA[x]})
		}
	}
	for x > 0 && y > 0 {
		x--
		y--
		rev = append(rev, historyDiffLine{Op: "context", Text: midA[x]})
	}
	ops := make([]historyDiffLine, 0, len(a)+len(b))
	for i := 0; i < prefix; i++ {
		ops = append(ops, historyDiffLine{Op: "context", Text: a[i]})
	}
	for i := len(rev) - 1; i >= 0; i-- {
		ops = append(ops, rev[i])
	}
	for i := len(a) - suffix; i < len(a); i++ {
		ops = append(ops, historyDiffLine{Op: "context", Text: a[i]})
	}
	return ops, nil
}

func buildBoundedLineDiff(fromBody, toBody string) ([]historyDiffHunk, error) {
	// A trailing newline creates a final empty line in splitDiffLines.
	// Check before allocating the slices, including for equal versions.
	if strings.Count(fromBody, "\n") >= historyDiffMaxLinesPerSide || strings.Count(toBody, "\n") >= historyDiffMaxLinesPerSide {
		return nil, historyDiffBudgetRefused("history-diff exceeds per-version line limit")
	}
	if fromBody == toBody {
		return nil, nil
	}
	ops, err := boundedMyersOps(splitDiffLines(fromBody), splitDiffLines(toBody))
	if err != nil {
		return nil, err
	}
	type indexedOp struct {
		historyDiffLine
		fromLine int
		toLine   int
	}
	indexed := make([]indexedOp, len(ops))
	fLine, tLine := 1, 1
	for i, op := range ops {
		indexed[i] = indexedOp{historyDiffLine: op, fromLine: fLine, toLine: tLine}
		switch op.Op {
		case "context":
			fLine++
			tLine++
		case "removed":
			fLine++
		case "added":
			tLine++
		}
	}
	var hunks []historyDiffHunk
	i := 0
	for i < len(indexed) {
		if indexed[i].Op == "context" {
			i++
			continue
		}
		start := i - historyDiffContextLineCount
		if start < 0 {
			start = 0
		}
		end := i
		for end < len(indexed) {
			if indexed[end].Op != "context" {
				end++
				continue
			}
			gap := 0
			for end+gap < len(indexed) && indexed[end+gap].Op == "context" && gap <= 2*historyDiffContextLineCount {
				gap++
			}
			if end+gap < len(indexed) && indexed[end+gap].Op != "context" {
				end += gap
				continue
			}
			tail := end + historyDiffContextLineCount
			if tail > len(indexed) {
				tail = len(indexed)
			}
			end = tail
			break
		}
		h := historyDiffHunk{
			FromStart: indexed[start].fromLine,
			ToStart:   indexed[start].toLine,
			Lines:     make([]historyDiffLine, 0, end-start),
		}
		for j := start; j < end; j++ {
			h.Lines = append(h.Lines, indexed[j].historyDiffLine)
			switch indexed[j].Op {
			case "context":
				h.FromLines++
				h.ToLines++
			case "removed":
				h.FromLines++
			case "added":
				h.ToLines++
			}
		}
		hunks = append(hunks, h)
		i = end
	}
	return hunks, nil
}
