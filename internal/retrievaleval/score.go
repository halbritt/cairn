package retrievaleval

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/halbritt/cairn/core"
)

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

// ResultsSchema identifies the content-free results document.
const ResultsSchema = "cairn.retrieval-eval.results/1"

type SystemResult struct {
	Name    string `json:"name"`
	Channel string `json:"channel"`
	Setup   string `json:"setup,omitempty"`
	Covered int    `json:"notes_covered"`
	// Unjudged counts the notes without a label in the first 10 results,
	// over all scored questions, and the questions they occur in.
	Unjudged          int                            `json:"unjudged_top10"`
	UnjudgedQuestions int                            `json:"unjudged_top10_questions"`
	Metrics           map[string]Interval            `json:"metrics"`
	ByGroup           map[string]map[string]Interval `json:"by_group"`
	Identity          map[string]string              `json:"identity,omitempty"`
}

// PoolHoldout is one leave-one-source-out check: the relevant bodies that
// only this pool source found are removed and every system is rescored.
type PoolHoldout struct {
	Source      string              `json:"pool_source"`
	Removed     int                 `json:"relevant_bodies_only_this_source_found"`
	Systems     []HoldoutSystem     `json:"systems"`
	Comparisons []HoldoutComparison `json:"comparisons"`
}

// HoldoutSystem is one system's nDCG@10 with and without the held-out
// labels; Change is the paired per-question change (without minus with).
type HoldoutSystem struct {
	System      string   `json:"system"`
	NDCGWith    float64  `json:"ndcg@10_with"`
	NDCGWithout float64  `json:"ndcg@10_without"`
	Change      Interval `json:"paired_change"`
}

// HoldoutComparison repeats an nDCG@10 comparison without the held-out
// labels. Changed is set when the sign of the difference or the verdict
// changes.
type HoldoutComparison struct {
	A              string  `json:"a"`
	B              string  `json:"b"`
	With           float64 `json:"difference_with"`
	Without        float64 `json:"difference_without"`
	VerdictWith    string  `json:"verdict_with"`
	VerdictWithout string  `json:"verdict_without"`
	Changed        bool    `json:"sign_or_verdict_changes"`
}

type Results struct {
	Schema      string         `json:"schema"`
	CreatedAt   time.Time      `json:"created_at"`
	SnapshotID  string         `json:"snapshot_id"`
	Notes       int            `json:"notes"`
	Questions   map[string]int `json:"questions"`
	Labels      map[string]int `json:"labels"`
	Systems     []SystemResult `json:"systems"`
	Comparisons []Comparison   `json:"comparisons"`
	PoolBias    []PoolHoldout  `json:"pool_bias,omitempty"`
	Method      map[string]any `json:"method"`
	// Tool is the source revision this binary was built from, so a result
	// can be traced to its code.
	Tool map[string]string `json:"tool"`
}

// Revision can be set at build time with
// -ldflags "-X github.com/halbritt/cairn/internal/retrievaleval.Revision=..."
// where Go cannot stamp the commit itself (it does not in a linked git
// worktree, whose .git is a file).
var Revision string

// toolStamp reads the version-control stamp Go builds into the binary
// (revision, whether the tree had uncommitted changes), or Revision. A
// build without either says so.
func toolStamp() map[string]string {
	out := map[string]string{"revision": "unknown (built without version-control stamp)"}
	if Revision != "" {
		out["revision"] = Revision
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return out
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			out["revision"] = s.Value
		case "vcs.modified":
			out["modified"] = s.Value
		case "vcs.time":
			out["commit_time"] = s.Value
		}
	}
	out["go"] = info.GoVersion
	return out
}

type system struct {
	name, channel, setup string
	view                 *VectorSet
	identity             map[string]string
	// base and rerank are set for a reranked system: base's ranking with
	// its first rerank entries reordered by a reranker.
	base   string
	rerank int
}

func runScore(ctx context.Context, fs *flag.FlagSet, data *string, rest []string, stdout, stderr io.Writer) error {
	var setups listFlag
	fs.Var(&setups, "setup", "embedding setup LABEL or LABEL@DIMS (repeatable); vectors/LABEL.gob from embed")
	worker := fs.String("worker-config", "", "today's worker configuration, to embed questions a worker setup lacks")
	channels := fs.String("channels", "dense,hybrid", "channels to score for each setup: dense, hybrid")
	resamples := fs.Int("resamples", 10000, "bootstrap and randomization resamples")
	margin := fs.Float64("margin", 0.03, "equivalence margin for verdicts")
	seed := fs.Uint64("seed", 1124, "random seed")
	out := fs.String("out", "", "write content-free results JSON here (default DATA/results/TIME.json)")
	parallel := fs.Int("parallel", 2, "questions ranked concurrently")
	var allow Destinations
	addAllowHost(fs, &allow)
	rerankLabel := fs.String("rerank", "", "also score every ranking reranked by this reranker label (scores cached by the rerank command; no server needed)")
	rerankDepths := fs.String("rerank-depth", "20,50", "comma-separated numbers of leading results to rerank")
	var extra listFlag
	fs.Var(&extra, "compare", "also compare system A with system B, given as A,B (repeatable), for example X/hybrid+rerank@20,Y/hybrid")
	rankingsOut := fs.String("rankings", "", "write per-question rankings here (default DATA/runs/latest-rankings.jsonl)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if *resamples < MinResamples {
		return fmt.Errorf("--resamples must be at least %d for a 95%% interval", MinResamples)
	}
	if *margin <= 0 || *margin > MaxMargin {
		return fmt.Errorf("--margin must be above 0 and at most %.2f", MaxMargin)
	}
	corpus, err := LoadCorpus(filepath.Join(*data, "snapshot"))
	if err != nil {
		return err
	}
	questions, err := LoadQuestions(*data, corpus)
	if err != nil {
		return err
	}
	qrels, err := LoadQrels(*data)
	if err != nil {
		return err
	}
	resolved, err := ResolveLabels(qrels)
	if err != nil {
		return err
	}
	canon := corpus.Canonical
	labels := resolved.ByBody(canon)
	scored, counts := scoredQuestions(questions, labels)
	if len(scored) == 0 {
		return errors.New("no labelled questions to score")
	}
	systems := []system{{name: "keyword", channel: "keyword"}}
	want := map[string]bool{}
	for _, c := range strings.Split(*channels, ",") {
		want[strings.TrimSpace(c)] = true
	}
	covered := map[string]int{"keyword": len(corpus.Notes)}
	unpinned := map[string]bool{}
	for _, spec := range setups {
		s, err := loadSetup(ctx, *data, spec, questions, *worker, allow)
		if err != nil {
			return err
		}
		cov := s.Vectors.Coverage(corpus)
		if cov < len(corpus.Notes) {
			fmt.Fprintf(stderr, "warning: setup %s covers %d of %d notes; its comparisons get no verdict until embed finishes\n", s.Name(), cov, len(corpus.Notes))
		}
		identity := map[string]string{}
		for k, v := range s.Vectors.Identity {
			if !privateIdentity[k] {
				identity[k] = v
			}
		}
		identity["dimensions_scored"] = strconv.Itoa(max(s.Dimensions, 0))
		if s.Dimensions <= 0 {
			identity["dimensions_scored"] = strconv.Itoa(s.Vectors.Dimensions)
		}
		if !Pinned(s.Vectors) {
			fmt.Fprintf(stderr, "warning: setup %s has no model pin (embedded before pinning, or not verified); its comparisons get no verdict\n", s.Name())
		}
		view := s.view()
		for _, ch := range []string{"dense", "hybrid"} {
			if want[ch] {
				systems = append(systems, system{name: s.Name() + "/" + ch, channel: ch, setup: s.Name(), view: view, identity: identity})
				covered[s.Name()+"/"+ch] = cov
				unpinned[s.Name()+"/"+ch] = !Pinned(s.Vectors)
			}
		}
	}
	records, err := offlineIndex(corpus)
	if err != nil {
		return err
	}
	raw, err := rankAll(ctx, corpus, records, systems, scored, *parallel, stderr)
	if err != nil {
		return err
	}
	rankings := distinctRankings(raw, canon)
	if *rerankLabel != "" {
		if systems, err = addReranked(*data, *rerankLabel, *rerankDepths, corpus, scored, systems, rankings, covered); err != nil {
			return err
		}
	}
	perSystem := func(l *Labels) map[string][]QuestionScores { return scoreAll(rankings, l, scored, canon) }
	scores := perSystem(labels)
	res := Results{Schema: ResultsSchema, CreatedAt: time.Now().UTC(), SnapshotID: corpus.Meta.ID, Notes: len(corpus.Notes), Questions: counts, Labels: labelCounts(qrels, labels),
		Method: scoreMethod(*resamples, *seed, *margin), Tool: toolStamp()}
	unjudged := unjudgedTop10(rankings, labels, scored)
	for si, sys := range systems {
		r := SystemResult{Name: sys.name, Channel: sys.channel, Setup: sys.setup, Covered: covered[sys.name], Unjudged: unjudged[sys.name][0], UnjudgedQuestions: unjudged[sys.name][1],
			Metrics: map[string]Interval{}, ByGroup: map[string]map[string]Interval{}, Identity: sys.identity}
		for mi, m := range AllMetrics {
			r.Metrics[m] = Bootstrap(column(scores[sys.name], m), *resamples, *seed+uint64(si*31+mi))
			for _, g := range []string{"stratum:known-item", "stratum:real", "style:identifier", "style:wording"} {
				vals := []float64{}
				for i, q := range scored {
					if g == "stratum:"+q.Stratum || g == "style:"+QueryStyle(q.Query) {
						vals = append(vals, scores[sys.name][i][m])
					}
				}
				if r.ByGroup[g] == nil {
					r.ByGroup[g] = map[string]Interval{}
				}
				r.ByGroup[g][m] = Bootstrap(vals, *resamples, *seed+uint64(si*31+mi))
			}
		}
		res.Systems = append(res.Systems, r)
	}
	compare := func(pair [2]string, m string, mi int, sc map[string][]QuestionScores) Comparison {
		c := Compare(pair[0], pair[1], m, column(sc[pair[0]], m), column(sc[pair[1]], m), *resamples, *seed+uint64(mi), *margin)
		// A setup that has not embedded every note, or whose vectors are
		// not pinned to one model, gets no verdict.
		for _, name := range pair {
			if covered[name] < len(corpus.Notes) {
				c.Verdict = fmt.Sprintf("no verdict: %s covers %d of %d notes", name, covered[name], len(corpus.Notes))
			}
			if unpinned[name] {
				c.Verdict = fmt.Sprintf("no verdict: %s has no model pin; embed it again under a new label", name)
			}
		}
		return c
	}
	// Unjudged notes count as not relevant, so a ranking with unjudged
	// notes in its first 10 cannot be compared fairly: no verdict until
	// they are judged. (The pool check below removes labels on purpose and
	// keeps its verdicts.)
	byName := map[string]system{}
	for _, s := range systems {
		byName[s.name] = s
	}
	pairs := comparisonPairs(systems)
	for _, spec := range extra {
		a, b, ok := strings.Cut(spec, ",")
		if _, okA := byName[a]; !ok || !okA {
			return fmt.Errorf("--compare %q: want A,B naming two scored systems", spec)
		}
		if _, okB := byName[b]; !okB || a == b {
			return fmt.Errorf("--compare %q: want A,B naming two scored systems", spec)
		}
		if !slices.Contains(pairs, [2]string{a, b}) {
			pairs = append(pairs, [2]string{a, b})
		}
	}
	for _, pair := range pairs {
		for mi, m := range []string{MetricNDCG, MetricSuccess, MetricMRR, MetricTarget} {
			c := compare(pair, m, mi, scores)
			for _, name := range pair {
				if n := unjudged[name]; n[0] > 0 && !strings.HasPrefix(c.Verdict, "no verdict") {
					c.Verdict = fmt.Sprintf("no verdict: %s has %d unjudged notes in its first 10 on %d questions; judge them with %s, then packets and ingest",
						name, n[0], n[1], unjudgedCommand(byName[name], *rerankLabel))
				}
			}
			res.Comparisons = append(res.Comparisons, c)
		}
	}
	res.PoolBias, err = poolBias(*data, corpus, systems, scored, labels, scores, perSystem, func(pair [2]string, sc map[string][]QuestionScores) Comparison {
		return compare(pair, MetricNDCG, 0, sc)
	}, pairs, *resamples, *seed)
	if err != nil {
		return err
	}
	if err := writeRankings(*data, *rankingsOut, systems, scored, rankings); err != nil {
		return err
	}
	if *out == "" {
		if err := ensurePrivateDir(filepath.Join(*data, "results")); err != nil {
			return err
		}
		*out = filepath.Join(*data, "results", res.CreatedAt.Format("20060102T150405Z")+".json")
	}
	if err := writeJSON(*out, res); err != nil {
		return err
	}
	WriteMarkdown(stdout, res)
	fmt.Fprintf(stdout, "\nResults JSON (content-free): %s\n", *out)
	return nil
}

// distinctRankings maps every ranking to canonical bodies, dropping later
// copies: copies of a body are one result and one answer.
func distinctRankings(raw map[string][][]string, canon func(string) string) map[string][][]string {
	out := map[string][][]string{}
	for name, lists := range raw {
		for _, r := range lists {
			out[name] = append(out[name], DistinctBodies(r, canon))
		}
	}
	return out
}

// scoreAll scores body-keyed rankings against body-keyed labels.
func scoreAll(rankings map[string][][]string, labels *Labels, questions []Question, canon func(string) string) map[string][]QuestionScores {
	m := map[string][]QuestionScores{}
	for name, lists := range rankings {
		for i, q := range questions {
			m[name] = append(m[name], ScoreRanking(lists[i], labels, canonicalQuestion(q, canon)))
		}
	}
	return m
}

// scoreMethod records how the numbers were made, for the results file.
func scoreMethod(resamples int, seed uint64, margin float64) map[string]any {
	return map[string]any{
		"depth": 10, "answer_grade": 2, "ndcg_gain": "2^grade-1",
		"bodies":    "rankings, labels, targets, judged coverage and pool provenance are keyed by canonical body; later copies of a body are dropped from a ranking",
		"ranking":   "Cairn's candidate order before the response budget step (an agent's page can omit entries for size)",
		"dense":     "exact search over every passage; in-memory float32 dot product of unit vectors, where production uses pgvector cosine distance; scores are rounded to 1e-6 and ties broken by record ID in both",
		"interval":  "95% percentile bootstrap over questions",
		"test":      "paired sign-flip randomization, two-sided; assumes independent questions and, with no true difference, differences symmetric about zero",
		"verdict":   "better: p < 0.05; equivalent: both the bootstrap interval and the interval with " + strconv.Itoa(EquivalencePseudoPairs) + " pseudo-question pairs at +1 and -1 lie inside the margin; a setup that does not cover every note gets no verdict",
		"mde":       "normal approximation 2.8 x sd(paired differences) / sqrt(n), 80% power at alpha 0.05; not reported when fewer than " + strconv.Itoa(MinChangedForMDE) + " questions differ",
		"unjudged":  "counted as not relevant in the metrics; see judged@10 (undefined for an empty ranking). A comparison gets no verdict while either ranking has an unjudged note in its first 10",
		"resamples": resamples, "seed": seed, "margin": margin,
	}
}

func column(s []QuestionScores, m string) []float64 {
	out := make([]float64, len(s))
	for i, x := range s {
		out[i] = x[m]
	}
	return out
}

// scoredQuestions keeps questions that are not excluded and have at least
// one judged answer (grade 2).
func scoredQuestions(questions []Question, labels *Labels) ([]Question, map[string]int) {
	counts := map[string]int{"total": len(questions)}
	out := []Question{}
	for _, q := range questions {
		switch {
		case q.Excluded != "":
			counts["excluded"]++
		case labels.Judged(q.ID) == 0:
			counts["unjudged"]++
		case len(labels.Relevant(q.ID, 2)) == 0:
			counts["no_answer_found"]++
		default:
			out = append(out, q)
			counts["scored"]++
			counts["scored_"+q.Stratum]++
			counts["scored_style_"+QueryStyle(q.Query)]++
		}
	}
	return out, counts
}

func labelCounts(qrels []Qrel, labels *Labels) map[string]int {
	out := map[string]int{"judgments": len(qrels)}
	for _, q := range qrels {
		out["judge_"+q.Judge]++
	}
	for _, m := range labels.grades {
		for _, g := range m {
			out["pairs"]++
			out["grade_"+strconv.Itoa(g)]++
		}
	}
	return out
}

func loadSetup(ctx context.Context, data, spec string, questions []Question, workerConfig string, allow Destinations) (Setup, error) {
	label, dims := spec, 0
	if at := strings.LastIndex(spec, "@"); at > 0 {
		n, err := strconv.Atoi(spec[at+1:])
		if err != nil || n <= 0 {
			return Setup{}, fmt.Errorf("bad setup %q: want LABEL or LABEL@DIMS", spec)
		}
		label, dims = spec[:at], n
	}
	path := filepath.Join(data, "vectors", label+".gob")
	v, err := LoadVectors(path)
	if err != nil {
		return Setup{}, fmt.Errorf("setup %s: %w (run embed first)", label, err)
	}
	if dims > v.Dimensions {
		return Setup{}, fmt.Errorf("setup %s has %d dimensions; cannot score at %d", label, v.Dimensions, dims)
	}
	missing := []Question{}
	for _, q := range questions {
		if _, ok := v.Queries[q.Query]; !ok {
			missing = append(missing, q)
		}
	}
	if len(missing) > 0 {
		var embedder QueryEmbedder
		switch v.Identity["kind"] {
		case "worker":
			if workerConfig == "" {
				return Setup{}, fmt.Errorf("setup %s lacks %d question vectors; pass --worker-config", label, len(missing))
			}
			w, err := openWorker(ctx, workerConfig)
			if err != nil {
				return Setup{}, err
			}
			defer w.Close()
			id, err := w.Identity(ctx)
			if err != nil {
				return Setup{}, err
			}
			if id.ModelSHA256 != v.Identity["model_sha256"] || id.Algorithm != v.Identity["algorithm"] || strconv.Itoa(id.Dimensions) != v.Identity["dimensions"] {
				return Setup{}, fmt.Errorf("setup %s was built with worker model %s (%s); the configured worker is %s (%s)", label, v.Identity["model_sha256"], v.Identity["algorithm"], id.ModelSHA256, id.Algorithm)
			}
			embedder = workerQueries{w}
		case "endpoint":
			var p Preset
			if err := jsonUnmarshalString(v.Identity["preset"], &p); err != nil {
				return Setup{}, err
			}
			// The cached address gets the same loopback check as a new one,
			// and the probes prove the same model is still serving.
			e, err := NewEndpoint(v.Identity["endpoint"], v.Identity["model_requested"], 10*time.Minute, allow)
			if err != nil {
				return Setup{}, fmt.Errorf("setup %s: %w", label, err)
			}
			_, queryPin, err := pinEndpoint(ctx, e, p, v)
			if err != nil {
				return Setup{}, fmt.Errorf("setup %s: %w", label, err)
			}
			embedder = endpointQueries{e, p, queryPin}
		default:
			return Setup{}, fmt.Errorf("setup %s lacks question vectors", label)
		}
		if err := embedQueries(ctx, v, embedder, missing); err != nil {
			return Setup{}, fmt.Errorf("setup %s: %w (is its endpoint running?)", label, err)
		}
		if err := v.Save(path); err != nil {
			return Setup{}, err
		}
	}
	return Setup{Label: label, Dimensions: dims, Vectors: v}, nil
}

// rankAll ranks every scored question for every system.
func rankAll(ctx context.Context, c *Corpus, records *core.OfflineIndex, systems []system, questions []Question, parallel int, progress io.Writer) (map[string][][]string, error) {
	out := map[string][][]string{}
	start, done := time.Now(), 0
	for _, s := range systems {
		out[s.name] = make([][]string, len(questions))
	}
	var mu sync.Mutex
	var firstErr error
	next := make(chan int)
	var wg sync.WaitGroup
	for range max(1, min(parallel, runtime.NumCPU())) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				q := questions[i]
				for _, s := range systems {
					var ids []string
					var err error
					switch s.channel {
					case "keyword":
						ids, err = KeywordRanking(ctx, c, records, q.Query)
					case "dense":
						ids, _, _, err = DenseRanking(c, s.view, q.Query)
					case "hybrid":
						ids, err = HybridRanking(ctx, c, records, s.view, q.Query)
					}
					mu.Lock()
					if err != nil && firstErr == nil {
						firstErr = fmt.Errorf("%s on %s: %w", s.name, q.ID, err)
					}
					out[s.name][i] = ids
					mu.Unlock()
				}
				mu.Lock()
				done++
				if done%25 == 0 || done == len(questions) {
					fmt.Fprintf(progress, "ranked %d/%d questions with %d systems (%s)\n", done, len(questions), len(systems), time.Since(start).Round(time.Second))
				}
				mu.Unlock()
			}
		}()
	}
	for i := range questions {
		mu.Lock()
		stop := firstErr != nil
		mu.Unlock()
		if stop || ctx.Err() != nil {
			break
		}
		next <- i
	}
	close(next)
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, ctx.Err()
}

// comparisonPairs compares setups within each channel, each setup's dense
// and hybrid search with keyword search, and each reranked ranking with
// the ranking it reorders.
func comparisonPairs(systems []system) [][2]string {
	pairs := [][2]string{}
	for i, a := range systems {
		for _, b := range systems[i+1:] {
			if a.channel == b.channel && a.channel != "keyword" && a.rerank == 0 && b.rerank == 0 {
				pairs = append(pairs, [2]string{b.name, a.name})
			}
		}
	}
	for _, s := range systems {
		if (s.channel == "dense" || s.channel == "hybrid") && s.rerank == 0 {
			pairs = append(pairs, [2]string{s.name, "keyword"})
		}
	}
	for _, s := range systems {
		if s.rerank > 0 {
			pairs = append(pairs, [2]string{s.name, s.base})
		}
	}
	return pairs
}

// unjudgedTop10 counts, per system, the notes without a label in the first
// 10 results and the questions where they occur.
func unjudgedTop10(rankings map[string][][]string, labels *Labels, questions []Question) map[string][2]int {
	out := map[string][2]int{}
	for name, lists := range rankings {
		n := [2]int{}
		for i, q := range questions {
			miss := 0
			for _, id := range lists[i][:min(10, len(lists[i]))] {
				if _, ok := labels.Grade(q.ID, id); !ok {
					miss++
				}
			}
			n[0] += miss
			if miss > 0 {
				n[1]++
			}
		}
		out[name] = n
	}
	return out
}

// unjudgedCommand is the command that lists a system's unjudged notes.
func unjudgedCommand(s system, rerank string) string {
	cmd := "unjudged"
	if s.setup != "" {
		cmd += " --setup " + s.setup
	}
	if s.rerank > 0 {
		cmd += fmt.Sprintf(" --rerank %s --rerank-depth %d", rerank, s.rerank)
	}
	return cmd
}

// Hybrid search reranks within the existing quoted-text preference tier.
// Preserve the order by score within each tier and leave the tail unchanged.
func preferQuotedHead(c *Corpus, query string, ids []string, k int) {
	if !strings.Contains(query, `"`) {
		return
	}
	match := core.OfflineLiteralMatcher(query)
	sort.SliceStable(ids[:min(len(ids), k)], func(i, j int) bool {
		return match(c.ByID[ids[i]].Body) && !match(c.ByID[ids[j]].Body)
	})
}

// addReranked adds, for every system and depth, the ranking whose first
// depth entries are reordered by the reranker's cached scores.
func addReranked(data, label, depths string, corpus *Corpus, questions []Question, systems []system, rankings map[string][][]string, covered map[string]int) ([]system, error) {
	cache, err := LoadRerankCache(data, label)
	if err != nil {
		return nil, fmt.Errorf("reranker %s: %w (run the rerank command first)", label, err)
	}
	ks, err := parseDepths(depths)
	if err != nil {
		return nil, err
	}
	out := append([]system{}, systems...)
	for _, sys := range systems {
		for _, k := range ks {
			name := fmt.Sprintf("%s+rerank@%d", sys.name, k)
			for i, q := range questions {
				r, err := cache.Rerank(corpus, q.Query, rankings[sys.name][i], k)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", name, err)
				}
				if sys.channel == "hybrid" {
					preferQuotedHead(corpus, q.Query, r, k)
				}
				rankings[name] = append(rankings[name], r)
			}
			identity := map[string]string{"reranker": label, "reranker_model": cache.Config.Model, "rerank_depth": strconv.Itoa(k),
				"rerank_window_bytes": strconv.Itoa(cache.Config.WindowBytes), "rerank_server_models_sha256": cache.Config.ServerModels}
			if sys.channel == "hybrid" {
				identity["rerank_preference"] = "quoted-text/1"
			}
			if p := cache.Config.Passages; p != "" {
				identity["rerank_passages"], identity["rerank_passage_setup"] = p, cache.Config.PassageSetup
				if cache.Config.HeadBytes > 0 {
					identity["rerank_head_bytes"] = strconv.Itoa(cache.Config.HeadBytes)
				}
			}
			for key, v := range sys.identity {
				identity[key] = v
			}
			out = append(out, system{name: name, channel: sys.channel, setup: sys.setup, identity: identity, base: sys.name, rerank: k})
			if covered != nil {
				covered[name] = covered[sys.name]
			}
		}
	}
	return out, nil
}

// poolBias is the leave-one-source-out check: for each pool source family
// (keyword search, one embedding setup's dense and hybrid rankings, BM25,
// ...), drop the relevant bodies that only that family found and rescore
// every system and every nDCG@10 comparison. A system that gains or a
// comparison that changes sign or verdict shows that the labels favour
// whatever found them.
func poolBias(data string, c *Corpus, systems []system, questions []Question, labels *Labels, base map[string][]QuestionScores,
	rescore func(*Labels) map[string][]QuestionScores, compare func([2]string, map[string][]QuestionScores) Comparison, pairs [][2]string, resamples int, seed uint64) ([]PoolHoldout, error) {
	families, err := poolFamilies(data, c)
	if err != nil || families == nil {
		return nil, err
	}
	all := map[string]bool{}
	for _, fam := range families {
		for f := range fam {
			all[f] = true
		}
	}
	names := []string{}
	for f := range all {
		names = append(names, f)
	}
	sort.Strings(names)
	scoredIDs := map[string]bool{}
	for _, q := range questions {
		scoredIDs[q.ID] = true
	}
	before := map[[2]string]Comparison{}
	for _, pair := range pairs {
		before[pair] = compare(pair, base)
	}
	out := []PoolHoldout{}
	for _, family := range names {
		removed := map[[2]string]bool{}
		for q, m := range labels.grades {
			if !scoredIDs[q] {
				continue
			}
			for id, g := range m {
				fam := families[[2]string{q, id}]
				if g >= 1 && len(fam) == 1 && fam[family] {
					removed[[2]string{q, id}] = true
				}
			}
		}
		after := rescore(labels.Without(removed))
		h := PoolHoldout{Source: family, Removed: len(removed)}
		for si, sys := range systems {
			with, without := column(base[sys.name], MetricNDCG), column(after[sys.name], MetricNDCG)
			change := make([]float64, len(with))
			for i := range with {
				change[i] = without[i] - with[i]
			}
			h.Systems = append(h.Systems, HoldoutSystem{System: sys.name, NDCGWith: mean(with), NDCGWithout: mean(without), Change: Bootstrap(change, resamples, seed+uint64(si))})
		}
		for _, pair := range pairs {
			w, wo := before[pair], compare(pair, after)
			h.Comparisons = append(h.Comparisons, HoldoutComparison{A: pair[0], B: pair[1], With: w.Difference.Mean, Without: wo.Difference.Mean,
				VerdictWith: w.Verdict, VerdictWithout: wo.Verdict, Changed: w.Verdict != wo.Verdict || w.Difference.Mean*wo.Difference.Mean < 0})
		}
		out = append(out, h)
	}
	return out, nil
}

// poolFamilies maps each pooled (question, canonical body) pair to the
// source families that put it in the pool, from pool.jsonl and the
// provenance that unjudged adds for setups judged later.
func poolFamilies(data string, c *Corpus) (map[[2]string]map[string]bool, error) {
	pool, err := LoadPool(data)
	if err != nil || pool == nil {
		return nil, err
	}
	out := map[[2]string]map[string]bool{}
	for _, p := range pool {
		for _, cand := range p.Candidates {
			key := [2]string{p.QuestionID, c.Canonical(cand.RecordID)}
			if out[key] == nil {
				out[key] = map[string]bool{}
			}
			for _, src := range cand.Sources {
				out[key][poolFamily(src)] = true
			}
		}
	}
	return out, nil
}

// poolFamily groups pool sources that share a ranker: one embedding
// setup's dense and hybrid rankings form one family.
func poolFamily(source string) string {
	for _, prefix := range []string{"dense:", "hybrid:"} {
		if label, ok := strings.CutPrefix(source, prefix); ok {
			return "setup:" + label
		}
	}
	return source
}

func writeRankings(data, path string, systems []system, questions []Question, rankings map[string][][]string) error {
	if path == "" {
		dir := filepath.Join(data, "runs")
		if err := ensurePrivateDir(dir); err != nil {
			return err
		}
		path = filepath.Join(dir, "latest-rankings.jsonl")
	}
	type row struct {
		Question string   `json:"question_id"`
		System   string   `json:"system"`
		Top      []string `json:"top"`
	}
	rows := []row{}
	for _, s := range systems {
		for i, q := range questions {
			r := rankings[s.name][i]
			rows = append(rows, row{q.ID, s.name, r[:min(len(r), 20)]})
		}
	}
	return writeJSONL(path, rows)
}

// WriteMarkdown prints the results for people.
func WriteMarkdown(w io.Writer, r Results) {
	fmt.Fprintf(w, "Snapshot %s: %d notes. Questions: %d scored (%d known-item, %d real; %d with identifiers, %d plain wording); %d with no answering note found, %d excluded, %d unjudged.\n\n",
		r.SnapshotID, r.Notes, r.Questions["scored"], r.Questions["scored_known-item"], r.Questions["scored_real"], r.Questions["scored_style_identifier"], r.Questions["scored_style_wording"], r.Questions["no_answer_found"], r.Questions["excluded"], r.Questions["unjudged"])
	fmt.Fprintln(w, "Means with 95% bootstrap intervals. target@10 covers known-item questions only. judged@10 is label coverage, not quality.")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "| system | %s |\n|---|%s\n", strings.Join(AllMetrics, " | "), strings.Repeat("---|", len(AllMetrics)))
	for _, s := range r.Systems {
		cells := []string{}
		for _, m := range AllMetrics {
			cells = append(cells, fmtInterval(s.Metrics[m]))
		}
		fmt.Fprintf(w, "| %s | %s |\n", s.Name, strings.Join(cells, " | "))
	}
	fmt.Fprintln(w)
	for _, s := range r.Systems {
		if s.Unjudged > 0 {
			fmt.Fprintf(w, "%s has %d unjudged notes in its first 10 on %d questions; its comparisons get no verdict until they are judged.\n", s.Name, s.Unjudged, s.UnjudgedQuestions)
		}
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "By group (nDCG@10 mean, n):")
	fmt.Fprintln(w)
	groups := []string{"stratum:known-item", "stratum:real", "style:identifier", "style:wording"}
	fmt.Fprintf(w, "| system | %s |\n|---|%s\n", strings.Join(groups, " | "), strings.Repeat("---|", len(groups)))
	for _, s := range r.Systems {
		cells := []string{}
		for _, g := range groups {
			iv := s.ByGroup[g][MetricNDCG]
			if iv.N == 0 {
				cells = append(cells, "n/a")
				continue
			}
			cells = append(cells, fmt.Sprintf("%.3f (%d)", iv.Mean, iv.N))
		}
		fmt.Fprintf(w, "| %s | %s |\n", s.Name, strings.Join(cells, " | "))
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Paired comparisons, A minus B. MDE: approximate smallest true difference this set detects with 80% power (normal approximation; n/a when fewer than 10 questions differ). Decide on nDCG@10.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "| A | B | metric | difference [95% CI] | p | MDE | questions differing (A better) | verdict |\n|---|---|---|---|---|---|---|---|")
	for _, c := range r.Comparisons {
		mde := "n/a"
		if c.MDE != nil {
			mde = fmt.Sprintf("%.3f", *c.MDE)
		}
		fmt.Fprintf(w, "| %s | %s | %s | %+.3f [%+.3f, %+.3f] | %.4f | %s | %d (%d) | %s |\n", c.A, c.B, c.Metric, c.Difference.Mean, c.Difference.Low, c.Difference.High, c.PValue, mde, c.Changed, c.Improved, c.Verdict)
	}
	if len(r.PoolBias) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Pool bias check: for each pool source, the relevant bodies only it found are removed and every system is rescored. Cells: nDCG@10 change, without minus with.")
		fmt.Fprintln(w)
		names := []string{}
		for _, s := range r.PoolBias[0].Systems {
			names = append(names, s.System)
		}
		fmt.Fprintf(w, "| held-out source | bodies removed | %s |\n|---|---|%s\n", strings.Join(names, " | "), strings.Repeat("---|", len(names)))
		changed := []string{}
		for _, b := range r.PoolBias {
			cells := []string{}
			for _, s := range b.Systems {
				cells = append(cells, fmt.Sprintf("%+.3f", s.NDCGWithout-s.NDCGWith))
			}
			fmt.Fprintf(w, "| %s | %d | %s |\n", b.Source, b.Removed, strings.Join(cells, " | "))
			for _, c := range b.Comparisons {
				if c.Changed {
					changed = append(changed, fmt.Sprintf("| %s | %s | %s | %+.3f (%s) | %+.3f (%s) |", b.Source, c.A, c.B, c.With, c.VerdictWith, c.Without, c.VerdictWithout))
				}
			}
		}
		fmt.Fprintln(w)
		if len(changed) == 0 {
			fmt.Fprintln(w, "No nDCG@10 comparison changes sign or verdict when any one source's labels are removed.")
		} else {
			fmt.Fprintln(w, "nDCG@10 comparisons whose sign or verdict changes when a source's labels are removed:")
			fmt.Fprintln(w)
			fmt.Fprintln(w, "| held-out source | A | B | A-B with (verdict) | without (verdict) |\n|---|---|---|---|---|")
			for _, line := range changed {
				fmt.Fprintln(w, line)
			}
		}
	}
}

func fmtInterval(i Interval) string {
	if i.N == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.3f [%.3f, %.3f]", i.Mean, i.Low, i.High)
}

func jsonUnmarshalString(s string, v any) error { return json.Unmarshal([]byte(s), v) }
