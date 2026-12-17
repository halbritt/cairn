package retrievaleval

import (
	"context"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	poolFile = "pool.jsonl"
	// poolSupplementFile records which systems put each (question, note)
	// pair in their top results after the pool was built (unjudged writes
	// it), so the pool bias check sees setups judged later.
	poolSupplementFile = "pool-supplement.jsonl"
)

type PoolCandidate struct {
	RecordID string   `json:"record_id"`
	Sources  []string `json:"sources"`
}

type PoolEntry struct {
	QuestionID string          `json:"question_id"`
	Candidates []PoolCandidate `json:"candidates"`
}

// PoolDepth is how many results of each ranker the pool and its
// supplement record.
const PoolDepth = 10

// LoadPool returns the pool and its supplement, or nil when no pool has
// been built.
func LoadPool(data string) ([]PoolEntry, error) {
	path := filepath.Join(data, poolFile)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, nil
	}
	pool, err := readJSONL[PoolEntry](path)
	if err != nil {
		return nil, err
	}
	extra, err := loadPoolSupplement(data)
	return append(pool, extra...), err
}

func loadPoolSupplement(data string) ([]PoolEntry, error) {
	path := filepath.Join(data, poolSupplementFile)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, nil
	}
	return readJSONL[PoolEntry](path)
}

// addPoolSupplement merges sources into the supplement file, holding a
// lock so that concurrent writers do not lose each other's entries.
func addPoolSupplement(data string, add map[[2]string]map[string]bool) error {
	lock, err := lockFile(filepath.Join(data, ".pool.lock"), true)
	if err != nil {
		return err
	}
	defer lock.Close()
	old, err := loadPoolSupplement(data)
	if err != nil {
		return err
	}
	merged := map[[2]string]map[string]bool{}
	for _, e := range old {
		for _, c := range e.Candidates {
			key := [2]string{e.QuestionID, c.RecordID}
			if merged[key] == nil {
				merged[key] = map[string]bool{}
			}
			for _, s := range c.Sources {
				merged[key][s] = true
			}
		}
	}
	for key, sources := range add {
		if merged[key] == nil {
			merged[key] = map[string]bool{}
		}
		for s := range sources {
			merged[key][s] = true
		}
	}
	byQuestion := map[string][]PoolCandidate{}
	for key, sources := range merged {
		c := PoolCandidate{RecordID: key[1]}
		for s := range sources {
			c.Sources = append(c.Sources, s)
		}
		sort.Strings(c.Sources)
		byQuestion[key[0]] = append(byQuestion[key[0]], c)
	}
	entries := []PoolEntry{}
	for q, cands := range byQuestion {
		sort.Slice(cands, func(i, j int) bool { return cands[i].RecordID < cands[j].RecordID })
		entries = append(entries, PoolEntry{QuestionID: q, Candidates: cands})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].QuestionID < entries[j].QuestionID })
	return writeJSONL(filepath.Join(data, poolSupplementFile), entries)
}

var shingleWord = regexp.MustCompile(`\w+`)

func shingles(text string) []uint64 {
	words := shingleWord.FindAllString(strings.ToLower(text), -1)
	set := map[uint64]bool{}
	for i := 0; i+5 <= len(words) || (i == 0 && len(words) > 0); i++ {
		h := fnv.New64a()
		h.Write([]byte(strings.Join(words[i:min(i+5, len(words))], " ")))
		set[h.Sum64()] = true
		if i+5 > len(words) {
			break
		}
	}
	out := make([]uint64, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	return out
}

// nearDuplicates finds notes whose 5-word shingle Jaccard similarity with
// the target is at least threshold. It is independent of every ranker.
type nearDuplicates struct {
	sets    [][]uint64
	ids     []string
	posting map[uint64][]int32
}

func newNearDuplicates(c *Corpus) *nearDuplicates {
	d := &nearDuplicates{posting: map[uint64][]int32{}}
	for i, n := range c.Notes {
		s := shingles(n.Body)
		d.sets = append(d.sets, s)
		d.ids = append(d.ids, n.RecordID)
		for _, h := range s {
			d.posting[h] = append(d.posting[h], int32(i))
		}
	}
	return d
}

func (d *nearDuplicates) of(target string, threshold float64) []string {
	at := -1
	for i, id := range d.ids {
		if id == target {
			at = i
		}
	}
	if at < 0 {
		return nil
	}
	shared := map[int32]int{}
	for _, h := range d.sets[at] {
		for _, j := range d.posting[h] {
			shared[j]++
		}
	}
	out := []string{}
	for j, n := range shared {
		if int(j) == at {
			continue
		}
		union := len(d.sets[at]) + len(d.sets[j]) - n
		if union > 0 && float64(n)/float64(union) >= threshold {
			out = append(out, d.ids[j])
		}
	}
	sort.Strings(out)
	return out
}

// runPool builds the judging pool: for each question, the union of the
// top notes from Cairn keyword search, each named dense and hybrid setup,
// an independent BM25 ranker on the query and on each reformulation, the
// known-item targets and their near-duplicates.
func runPool(ctx context.Context, fs *flag.FlagSet, data *string, rest []string, stdout, stderr io.Writer) error {
	var setups listFlag
	fs.Var(&setups, "setup", "embedding setup whose dense and hybrid rankings join the pool (repeatable)")
	depth := fs.Int("depth", PoolDepth, "notes taken from each ranker")
	altDepth := fs.Int("alt-depth", 5, "notes taken from BM25 for each reformulation")
	threshold := fs.Float64("duplicate-threshold", 0.5, "shingle Jaccard similarity that makes a note a near-duplicate of a target")
	worker := fs.String("worker-config", "", "today's worker, to embed questions a worker setup lacks")
	var allow Destinations
	addAllowHost(fs, &allow)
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
	loaded := []Setup{}
	for _, spec := range setups {
		s, err := loadSetup(ctx, *data, spec, questions, *worker, allow)
		if err != nil {
			return err
		}
		loaded = append(loaded, s)
	}
	records, err := offlineIndex(corpus)
	if err != nil {
		return err
	}
	bm := NewBM25(corpus)
	dups := newNearDuplicates(corpus)
	entries := []PoolEntry{}
	total := 0
	for _, q := range questions {
		if q.Excluded != "" {
			continue
		}
		sources := map[string]map[string]bool{}
		add := func(source string, ids []string, n int) {
			ids = DistinctBodies(ids, corpus.Canonical)
			for _, id := range ids[:min(n, len(ids))] {
				if sources[id] == nil {
					sources[id] = map[string]bool{}
				}
				sources[id][source] = true
			}
		}
		kw, err := KeywordRanking(ctx, corpus, records, q.Query)
		if err != nil {
			return err
		}
		add("keyword", kw, *depth)
		for _, s := range loaded {
			v := s.view()
			dense, _, _, err := DenseRanking(corpus, v, q.Query)
			if err != nil {
				return err
			}
			add("dense:"+s.Name(), dense, *depth)
			hybrid, err := HybridRanking(ctx, corpus, records, v, q.Query)
			if err != nil {
				return err
			}
			add("hybrid:"+s.Name(), hybrid, *depth)
		}
		add("bm25", bm.Rank(q.Query, *depth), *depth)
		for _, alt := range q.Reformulations {
			add("bm25-reformulation", bm.Rank(alt, *altDepth), *altDepth)
		}
		for _, t := range q.Targets {
			add("target", []string{t}, 1)
			add("near-duplicate", dups.of(t, *threshold), 1<<30)
		}
		e := PoolEntry{QuestionID: q.ID}
		for id, src := range sources {
			c := PoolCandidate{RecordID: id}
			for s := range src {
				c.Sources = append(c.Sources, s)
			}
			sort.Strings(c.Sources)
			e.Candidates = append(e.Candidates, c)
		}
		sort.Slice(e.Candidates, func(i, j int) bool { return e.Candidates[i].RecordID < e.Candidates[j].RecordID })
		total += len(e.Candidates)
		entries = append(entries, e)
		if len(entries)%25 == 0 {
			fmt.Fprintf(stderr, "pooled %d questions\n", len(entries))
		}
	}
	if err := writeJSONL(filepath.Join(*data, poolFile), entries); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "pool: %d questions, %d candidate pairs (%.1f per question)\n", len(entries), total, float64(total)/float64(max(1, len(entries))))
	return nil
}
