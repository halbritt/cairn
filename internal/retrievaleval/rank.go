package retrievaleval

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	"github.com/halbritt/cairn/core"
)

// RankDepth is the number of ranked notes kept per question; Cairn's index
// returns at most 100 entries.
const RankDepth = 100

// offlineIndex prepares the snapshot for Cairn's offline ranking; it
// tokenizes each note once and is shared by every question and setup.
func offlineIndex(c *Corpus) (*core.OfflineIndex, error) {
	out := make([]core.OfflineRecord, len(c.Notes))
	for i, n := range c.Notes {
		out[i] = core.OfflineRecord{RecordID: n.RecordID, Version: n.Version, Kind: n.Kind, Body: n.Body, TaskID: n.TaskID, RunID: n.RunID, WrittenAt: n.WrittenAt}
	}
	return core.NewOfflineIndex(out)
}

// KeywordRanking is Cairn's keyword search order for the query.
func KeywordRanking(ctx context.Context, c *Corpus, records *core.OfflineIndex, query string) ([]string, error) {
	r, err := records.Rank(ctx, core.OfflineSearch{Query: query})
	return r.RecordIDs, err
}

// Setup is one embedding setup at a chosen width.
type Setup struct {
	Label      string
	Dimensions int
	Vectors    *VectorSet
}

func (s Setup) Name() string {
	if s.Dimensions > 0 && s.Dimensions != s.Vectors.Dimensions {
		return fmt.Sprintf("%s@%d", s.Label, s.Dimensions)
	}
	return s.Label
}

// view returns the setup's vectors at its width.
func (s Setup) view() *VectorSet {
	if s.Dimensions <= 0 || s.Dimensions >= s.Vectors.Dimensions {
		return s.Vectors
	}
	v := &VectorSet{Schema: s.Vectors.Schema, System: s.Name(), Dimensions: s.Dimensions, Docs: map[string]*VectorDoc{}, Queries: map[string][]float32{}}
	for id, d := range s.Vectors.Docs {
		nd := &VectorDoc{Version: d.Version, BodySHA256: d.BodySHA256, Spans: d.Spans, Vectors: make([][]float32, len(d.Vectors))}
		for i, x := range d.Vectors {
			nd.Vectors[i] = truncate(x, s.Dimensions)
		}
		v.Docs[id] = nd
	}
	for q, x := range s.Vectors.Queries {
		v.Queries[q] = truncate(x, s.Dimensions)
	}
	return v
}

// DenseRanking orders notes by their best passage alone, one note per body,
// up to RankDepth distinct bodies.
func DenseRanking(c *Corpus, v *VectorSet, query string) ([]string, []DenseHit, int, error) {
	return denseRanking(c, v, query, true)
}

// denseRanking with distinct false returns what Cairn's dense channel hands
// to its hybrid ranking: the RankDepth (100) closest records, copies of a
// body included, as semantic/index.go selects them.
func denseRanking(c *Corpus, v *VectorSet, query string, distinct bool) ([]string, []DenseHit, int, error) {
	q, ok := v.Queries[query]
	if !ok {
		return nil, nil, 0, fmt.Errorf("setup %s has no vector for a question; rerun embed", v.System)
	}
	hits, indexed := v.DenseSearch(c, q, RankDepth, distinct)
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.RecordID
	}
	return ids, hits, indexed, nil
}

// HybridRanking is what semantic search returns: Cairn's interleaving of
// the keyword channel with the dense channel's 100 closest records. As in
// production, copies of a body count against those 100; Cairn's ranking
// then shows each body once.
func HybridRanking(ctx context.Context, c *Corpus, records *core.OfflineIndex, v *VectorSet, query string) ([]string, error) {
	_, hits, indexed, err := denseRanking(c, v, query, false)
	if err != nil {
		return nil, err
	}
	dense := func(_ context.Context, req core.SemanticRankRequest) (core.SemanticRetrievalResult, error) {
		result := core.SemanticRetrievalResult{ModelSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(v.System))), Algorithm: "retrieval-eval/1", Indexed: indexed, Hits: []core.SemanticPassageHit{}}
		eligible := map[string]core.SemanticNote{}
		for _, n := range req.Notes {
			eligible[n.RecordID] = n
		}
		for _, h := range hits {
			n, ok := eligible[h.RecordID]
			if !ok {
				continue
			}
			score := int(math.Round(math.Max(-1, math.Min(1, h.Score)) * 1000000))
			result.Hits = append(result.Hits, core.SemanticPassageHit{SemanticScore: core.SemanticScore{RecordID: n.RecordID, Version: n.Version, BodySHA256: n.BodySHA256, Score: score}, Span: core.ByteSpanRequest{Offset: h.Span[0], Length: h.Span[1]}})
		}
		return result, nil
	}
	r, err := records.Rank(ctx, core.OfflineSearch{Query: query, Dense: dense})
	if err != nil {
		return nil, err
	}
	if r.DiscoveryState != "ready" {
		return nil, fmt.Errorf("Cairn refused the dense channel for setup %s (state %s)", v.System, r.DiscoveryState)
	}
	return r.RecordIDs, nil
}

var bm25Token = regexp.MustCompile(`[\pL\pN]+`)

var bm25Stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields("a an and are as at be by for from in is it of on or that the this to was were with what where when why who how do does did i we you not no can should") {
		bm25Stop[w] = true
	}
}

func bm25Terms(text string) []string {
	out := []string{}
	for _, t := range bm25Token.FindAllString(strings.ToLower(text), -1) {
		if !bm25Stop[t] {
			out = append(out, t)
		}
	}
	return out
}

// BM25 is an Okapi BM25 index (k1 1.2, b 0.75) over whole notes. It is an
// independent lexical ranker used only to widen judging pools; it shares no
// code or tokenization with Cairn's keyword search.
type BM25 struct {
	ids    []string
	bodies []string
	tf     []map[string]int
	length []int
	df     map[string]int
	avg    float64
}

func NewBM25(c *Corpus) *BM25 {
	b := &BM25{df: map[string]int{}}
	total := 0
	for _, n := range c.Notes {
		tf := map[string]int{}
		terms := bm25Terms(n.Body)
		for _, t := range terms {
			tf[t]++
		}
		for t := range tf {
			b.df[t]++
		}
		b.ids = append(b.ids, n.RecordID)
		b.bodies = append(b.bodies, n.BodySHA256)
		b.tf = append(b.tf, tf)
		b.length = append(b.length, len(terms))
		total += len(terms)
	}
	b.avg = float64(total) / math.Max(1, float64(len(c.Notes)))
	return b
}

func (b *BM25) Rank(query string, limit int) []string {
	const k1, bb = 1.2, 0.75
	terms := map[string]bool{}
	for _, t := range bm25Terms(query) {
		terms[t] = true
	}
	type scored struct {
		id, body string
		s        float64
	}
	n := float64(len(b.ids))
	out := []scored{}
	for i, tf := range b.tf {
		s := 0.0
		for t := range terms {
			f := float64(tf[t])
			if f == 0 {
				continue
			}
			idf := math.Log(1 + (n-float64(b.df[t])+0.5)/(float64(b.df[t])+0.5))
			s += idf * f * (k1 + 1) / (f + k1*(1-bb+bb*float64(b.length[i])/b.avg))
		}
		if s > 0 {
			out = append(out, scored{b.ids[i], b.bodies[i], s})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].s != out[j].s {
			return out[i].s > out[j].s
		}
		return out[i].id < out[j].id
	})
	// One note per body, before the limit.
	ids := []string{}
	seen := map[string]bool{}
	for _, x := range out {
		if len(ids) == limit {
			break
		}
		if !seen[x.body] {
			seen[x.body] = true
			ids = append(ids, x.id)
		}
	}
	return ids
}
