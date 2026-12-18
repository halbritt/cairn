package retrievaleval

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/embeddings"
	"github.com/halbritt/cairn/semantic"
)

// TestScoredSetupOrder runs the product's ranking and rerank step on the
// retrieval evaluation's questions, with the evaluation's stored vectors
// and reranker scores. Each document the product would send must equal the
// one the evaluation scored, and each question's top 10, with a repeated
// body named by its canonical copy as the evaluation names it, must equal
// the scored head+best ranking. It reads a private evaluation data
// directory and writes nothing; it is skipped without one.
//
//	CAIRN_SCORED_DATA=DATA CAIRN_SCORED_RANKINGS=FILE CAIRN_SCORED_SETUP=NAME go test ./internal/retrievaleval -run TestScoredSetupOrder
func TestScoredSetupOrder(t *testing.T) {
	data, rankings := os.Getenv("CAIRN_SCORED_DATA"), os.Getenv("CAIRN_SCORED_RANKINGS")
	if data == "" || rankings == "" {
		t.Skip("needs CAIRN_SCORED_DATA and CAIRN_SCORED_RANKINGS")
	}
	setup := os.Getenv("CAIRN_SCORED_SETUP")
	if !filepath.IsLocal(setup) || filepath.Base(setup) != setup || setup == "." {
		t.Fatal("set CAIRN_SCORED_SETUP to the vector cache name without .gob")
	}
	corpus, err := LoadCorpus(filepath.Join(data, "snapshot"))
	if err != nil {
		t.Fatal(err)
	}
	questions, err := LoadQuestions(data, corpus)
	if err != nil {
		t.Fatal(err)
	}
	vectors, err := LoadVectors(filepath.Join(data, "vectors", setup+".gob"))
	if err != nil {
		t.Fatal(err)
	}
	scores, err := LoadRerankCache(data, "qwen3-rr-headbest")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{}
	f, err := os.Open(rankings)
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(f)
	lines.Buffer(make([]byte, 1<<20), 1<<24)
	for lines.Scan() {
		var line struct {
			QuestionID string   `json:"question_id"`
			System     string   `json:"system"`
			Top        []string `json:"top"`
		}
		if err = json.Unmarshal(lines.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		if line.System == setup+"/hybrid+rerank@20" {
			want[line.QuestionID] = line.Top
		}
	}
	f.Close()
	records := make([]core.OfflineRecord, len(corpus.Notes))
	for i, n := range corpus.Notes {
		records[i] = core.OfflineRecord{RecordID: n.RecordID, Version: n.Version, Kind: n.Kind, Body: n.Body, TaskID: n.TaskID, RunID: n.RunID, WrittenAt: n.WrittenAt}
	}
	index, err := core.NewOfflineIndex(records)
	if err != nil {
		t.Fatal(err)
	}
	// The product's preparation is the scored one.
	if p := (&embeddings.Client{}).Preparation(embeddings.Model{Name: vectors.Identity["model_reported"]}); p.WindowBytes != 1600 || p.StrideBytes != 1200 ||
		p.QueryTemplate != "Instruct: "+embeddings.Qwen3Task+"\nQuery:{query}" || p.DocumentTemplate != "{document}" {
		t.Fatalf("preparation differs from the scored one: %+v", p)
	}
	form := semantic.RerankFormFor(semantic.EmbeddingSettings{Schema: semantic.EmbeddingSettingsSchema})
	if form.Notes != 20 || scores.Config.Passages != "head+best" || scores.Config.HeadBytes != form.HeadBytes || scores.Config.QueryTemplate != "{query}" {
		t.Fatalf("the product's rerank form %+v differs from the scored one %+v", form, scores.Config)
	}
	scored := &passageSelector{setup: setup, v: vectors, head: form.HeadBytes}
	compared, same10, same20, raw10, documents, prior := 0, 0, 0, 0, 0, 0
	for _, q := range questions {
		top, ok := want[q.ID]
		if !ok || q.Excluded != "" {
			continue
		}
		query := vectors.Queries[q.Query]
		hits, indexed := vectors.DenseSearch(corpus, query, 100, false)
		missing := 0
		dense := func(_ context.Context, req core.SemanticRankRequest) (core.SemanticRetrievalResult, error) {
			result := core.SemanticRetrievalResult{ModelSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(vectors.System))), Algorithm: "retrieval-eval/1", Indexed: indexed, Hits: []core.SemanticPassageHit{}}
			eligible := map[string]core.SemanticNote{}
			for _, n := range req.Notes {
				eligible[n.RecordID] = n
			}
			for _, h := range hits {
				if n, ok := eligible[h.RecordID]; ok {
					score := int(math.Round(math.Max(-1, math.Min(1, h.Score)) * 1000000))
					result.Hits = append(result.Hits, core.SemanticPassageHit{SemanticScore: core.SemanticScore{RecordID: n.RecordID, Version: n.Version, BodySHA256: n.BodySHA256, Score: score}, Span: core.ByteSpanRequest{Offset: h.Span[0], Length: h.Span[1]}})
				}
			}
			result.RerankDepth = form.Notes
			result.Rerank = func(ctx context.Context, text string, notes []core.RerankNote) (core.RerankResult, error) {
				nearest := func(_ context.Context, notes []core.RerankNote) (map[string][2]int, error) {
					out := map[string][2]int{}
					for _, n := range notes {
						d := vectors.Docs[n.RecordID]
						best, bestScore := -1, math.Inf(-1)
						for i, v := range d.Vectors {
							if s := dot(query, v); s > bestScore {
								best, bestScore = i, s
							}
						}
						if best >= 0 {
							out[n.RecordID] = d.Spans[best]
						}
					}
					return out, nil
				}
				docs, err := form.Documents(ctx, nearest, 1600, 1200, notes)
				if err != nil {
					return core.RerankResult{}, err
				}
				for i, n := range notes {
					w, err := scored.windows(text, corpus.ByID[n.RecordID])
					if err != nil || len(w) != 1 || w[0].text != docs[i] {
						t.Errorf("%s: the document for %s differs from the scored one", q.ID, n.RecordID)
					}
					documents++
				}
				out := make([]float64, len(notes))
				for i, n := range notes {
					s, ok := scores.Score(text, corpus.ByID[n.RecordID])
					if !ok {
						missing++
						s = math.Inf(-1)
					}
					out[i] = s
				}
				return core.RerankResult{Scores: out, Algorithm: "check/1"}, nil
			}
			return result, nil
		}
		got, err := index.Rank(context.Background(), core.OfflineSearch{Query: q.Query, Dense: dense})
		if err != nil {
			t.Fatal(err)
		}
		compared++
		if missing > 0 {
			t.Errorf("%s: the product reranked %d notes the evaluation did not score", q.ID, missing)
		}
		ranked := DistinctBodies(got.RecordIDs, corpus.Canonical)
		// Older evaluation files sorted across tiers. Count exact historical
		// matches separately and compare the product to the same scores
		// with the documented quoted-text preference restored.
		if n := min(20, len(top)); slices.Equal(ranked[:min(n, len(ranked))], top[:n]) {
			prior++
		}
		preferQuotedHead(corpus, q.Query, top, form.Notes)
		if n := min(10, len(top)); slices.Equal(got.RecordIDs[:min(n, len(got.RecordIDs))], top[:n]) {
			raw10++
		}
		if n := min(10, len(top)); slices.Equal(ranked[:min(n, len(ranked))], top[:n]) {
			same10++
		} else {
			t.Errorf("%s: top 10 differs\n got %v\nwant %v", q.ID, ranked[:min(10, len(ranked))], top[:n])
		}
		if n := min(20, len(top)); slices.Equal(ranked[:min(n, len(ranked))], top[:n]) {
			same20++
		} else {
			t.Errorf("%s: top 20 differs after preserving quoted text", q.ID)
		}
	}
	t.Logf("unchanged historical top 20 for %d of %d", prior, compared)
	t.Logf("%d questions, %d documents compared: same top 10 for %d (%d before naming copies canonically), same top 20 for %d", compared, documents, same10, raw10, same20)
	if compared == 0 {
		t.Fatal("no scored questions")
	}
}
