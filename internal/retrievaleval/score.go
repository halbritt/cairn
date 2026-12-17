package retrievaleval

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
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
	Name     string                         `json:"name"`
	Channel  string                         `json:"channel"`
	Setup    string                         `json:"setup,omitempty"`
	Metrics  map[string]Interval            `json:"metrics"`
	ByGroup  map[string]map[string]Interval `json:"by_group"`
	Identity map[string]string              `json:"identity,omitempty"`
}

type PoolBias struct {
	Source        string  `json:"pool_source"`
	System        string  `json:"system"`
	UniqueAnswers int     `json:"relevant_notes_only_this_source_found"`
	NDCGWith      float64 `json:"ndcg@10_with_its_labels"`
	NDCGWithout   float64 `json:"ndcg@10_without_them"`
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
	PoolBias    []PoolBias     `json:"pool_bias,omitempty"`
	Method      map[string]any `json:"method"`
}

type system struct {
	name, channel, setup string
	view                 *VectorSet
	identity             map[string]string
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
	if err := fs.Parse(rest); err != nil {
		return err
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
	labels, err := ResolveLabels(qrels)
	if err != nil {
		return err
	}
	scored, counts := scoredQuestions(questions, labels)
	if len(scored) == 0 {
		return errors.New("no labelled questions to score")
	}
	systems := []system{{name: "keyword", channel: "keyword"}}
	want := map[string]bool{}
	for _, c := range strings.Split(*channels, ",") {
		want[strings.TrimSpace(c)] = true
	}
	for _, spec := range setups {
		s, err := loadSetup(ctx, *data, spec, questions, *worker)
		if err != nil {
			return err
		}
		if cov := s.Vectors.Coverage(corpus); cov < len(corpus.Notes) {
			fmt.Fprintf(stderr, "warning: setup %s covers %d of %d notes; missing notes are absent from its dense channel\n", s.Name(), cov, len(corpus.Notes))
		}
		identity := map[string]string{}
		for k, v := range s.Vectors.Identity {
			if k != "endpoint" {
				identity[k] = v
			}
		}
		identity["dimensions_scored"] = strconv.Itoa(max(s.Dimensions, 0))
		if s.Dimensions <= 0 {
			identity["dimensions_scored"] = strconv.Itoa(s.Vectors.Dimensions)
		}
		view := s.view()
		for _, ch := range []string{"dense", "hybrid"} {
			if want[ch] {
				systems = append(systems, system{name: s.Name() + "/" + ch, channel: ch, setup: s.Name(), view: view, identity: identity})
			}
		}
	}
	records, err := offlineIndex(corpus)
	if err != nil {
		return err
	}
	rankings, err := rankAll(ctx, corpus, records, systems, scored, *parallel, stderr)
	if err != nil {
		return err
	}
	sameBody := func(a, b string) bool {
		na, nb := corpus.ByID[a], corpus.ByID[b]
		return na != nil && nb != nil && na.BodySHA256 == nb.BodySHA256
	}
	perSystem := func(l *Labels) map[string][]QuestionScores {
		m := map[string][]QuestionScores{}
		for _, sys := range systems {
			for i, q := range scored {
				m[sys.name] = append(m[sys.name], ScoreRanking(rankings[sys.name][i], l, q, sameBody))
			}
		}
		return m
	}
	scores := perSystem(labels)
	res := Results{Schema: ResultsSchema, CreatedAt: time.Now().UTC(), SnapshotID: corpus.Meta.ID, Notes: len(corpus.Notes), Questions: counts, Labels: labelCounts(qrels, labels),
		Method: map[string]any{"depth": 10, "answer_grade": 2, "ndcg_gain": "2^grade-1", "interval": "95% percentile bootstrap over questions", "test": "paired sign-flip randomization, two-sided",
			"resamples": *resamples, "seed": *seed, "mde": "2.8 x sd(paired differences) / sqrt(n): 80% power, alpha 0.05", "unjudged": "counted as not relevant; see judged@10"}}
	for si, sys := range systems {
		r := SystemResult{Name: sys.name, Channel: sys.channel, Setup: sys.setup, Metrics: map[string]Interval{}, ByGroup: map[string]map[string]Interval{}, Identity: sys.identity}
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
	for _, pair := range comparisonPairs(systems) {
		for mi, m := range []string{MetricNDCG, MetricSuccess, MetricMRR, MetricTarget} {
			res.Comparisons = append(res.Comparisons, Compare(pair[0], pair[1], m, column(scores[pair[0]], m), column(scores[pair[1]], m), *resamples, *seed+uint64(mi), *margin))
		}
	}
	res.PoolBias, err = poolBias(*data, systems, scored, qrels, perSystem)
	if err != nil {
		return err
	}
	if err := writeRankings(*data, systems, scored, rankings); err != nil {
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

func loadSetup(ctx context.Context, data, spec string, questions []Question, workerConfig string) (Setup, error) {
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
			embedder = workerQueries{w}
		case "endpoint":
			var p Preset
			if err := jsonUnmarshalString(v.Identity["preset"], &p); err != nil {
				return Setup{}, err
			}
			embedder = endpointQueries{&Endpoint{Base: v.Identity["endpoint"], Model: v.Identity["model_requested"], Client: defaultHTTPClient(), Retries: 3}, p}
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

// comparisonPairs compares setups within each channel, and each setup's
// hybrid search with keyword search.
func comparisonPairs(systems []system) [][2]string {
	pairs := [][2]string{}
	for i, a := range systems {
		for _, b := range systems[i+1:] {
			if a.channel == b.channel && a.channel != "keyword" {
				pairs = append(pairs, [2]string{b.name, a.name})
			}
		}
	}
	for _, s := range systems {
		if s.channel == "dense" || s.channel == "hybrid" {
			pairs = append(pairs, [2]string{s.name, "keyword"})
		}
	}
	return pairs
}

// poolBias is the leave-one-source-out check: for each pool source family
// (keyword search, one embedding setup's dense and hybrid rankings, BM25,
// ...), drop the relevant labels that only that family found and rescore.
// A large drop for the matching system means the labels favour the system
// that found them.
func poolBias(data string, systems []system, questions []Question, qrels []Qrel, rescore func(*Labels) map[string][]QuestionScores) ([]PoolBias, error) {
	pool, err := LoadPool(data)
	if err != nil || pool == nil {
		return nil, err
	}
	familiesOf := map[[2]string]map[string]bool{}
	all := map[string]bool{}
	for _, p := range pool {
		for _, c := range p.Candidates {
			key := [2]string{p.QuestionID, c.RecordID}
			familiesOf[key] = map[string]bool{}
			for _, s := range c.Sources {
				f := poolFamily(s)
				familiesOf[key][f] = true
				all[f] = true
			}
		}
	}
	full, err := ResolveLabels(qrels)
	if err != nil {
		return nil, err
	}
	base := rescore(full)
	names := []string{}
	for f := range all {
		names = append(names, f)
	}
	sort.Strings(names)
	out := []PoolBias{}
	for _, family := range names {
		matching := []string{}
		for _, sys := range systems {
			if poolFamilySystem(family, sys) {
				matching = append(matching, sys.name)
			}
		}
		if len(matching) == 0 {
			continue
		}
		kept := []Qrel{}
		removed := map[[2]string]bool{}
		for _, q := range qrels {
			key := [2]string{q.QuestionID, q.RecordID}
			fam := familiesOf[key]
			if g, _ := full.Grade(q.QuestionID, q.RecordID); g >= 1 && len(fam) == 1 && fam[family] {
				removed[key] = true
				continue
			}
			kept = append(kept, q)
		}
		reduced, err := ResolveLabels(kept)
		if err != nil {
			return nil, err
		}
		after := rescore(reduced)
		for _, name := range matching {
			out = append(out, PoolBias{Source: family, System: name, UniqueAnswers: len(removed),
				NDCGWith: mean(column(base[name], MetricNDCG)), NDCGWithout: mean(column(after[name], MetricNDCG))})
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

func poolFamilySystem(family string, sys system) bool {
	if family == "keyword" {
		return sys.channel == "keyword" || sys.channel == "hybrid"
	}
	if label, ok := strings.CutPrefix(family, "setup:"); ok {
		return sys.setup == label
	}
	return false
}

func writeRankings(data string, systems []system, questions []Question, rankings map[string][][]string) error {
	dir := filepath.Join(data, "runs")
	if err := ensurePrivateDir(dir); err != nil {
		return err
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
	return writeJSONL(filepath.Join(dir, "latest-rankings.jsonl"), rows)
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
	fmt.Fprintln(w, "Paired comparisons, A minus B. MDE: smallest true difference this set detects with 80% power.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "| A | B | metric | difference [95% CI] | p | MDE | questions differing (A better) | verdict |\n|---|---|---|---|---|---|---|---|")
	for _, c := range r.Comparisons {
		fmt.Fprintf(w, "| %s | %s | %s | %+.3f [%+.3f, %+.3f] | %.4f | %.3f | %d (%d) | %s |\n", c.A, c.B, c.Metric, c.Difference.Mean, c.Difference.Low, c.Difference.High, c.PValue, c.MDE, c.Changed, c.Improved, c.Verdict)
	}
	if len(r.PoolBias) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Pool bias check: relevant notes that only one pool source found are removed and the system rescored.")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "| pool source | system | relevant notes only it found | nDCG@10 with | without |\n|---|---|---|---|---|")
		for _, b := range r.PoolBias {
			fmt.Fprintf(w, "| %s | %s | %d | %.3f | %.3f |\n", b.Source, b.System, b.UniqueAnswers, b.NDCGWith, b.NDCGWithout)
		}
	}
}

func fmtInterval(i Interval) string {
	if i.N == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.3f [%.3f, %.3f]", i.Mean, i.Low, i.High)
}

func defaultHTTPClient() *http.Client { return &http.Client{Timeout: 10 * time.Minute} }

func jsonUnmarshalString(s string, v any) error { return json.Unmarshal([]byte(s), v) }
