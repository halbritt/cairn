package core

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// fixtureDense scores every eligible note from a digest of the query and
// record, so the store and the offline ranking see the same dense channel.
func fixtureDense(_ context.Context, req SemanticRankRequest) (SemanticRetrievalResult, error) {
	hits := []SemanticPassageHit{}
	for _, n := range req.Notes {
		sum := sha256.Sum256([]byte(req.Query + "\x00" + n.RecordID))
		score := int(binary.BigEndian.Uint32(sum[:4])%1999999) - 999999
		hits = append(hits, SemanticPassageHit{SemanticScore: SemanticScore{n.RecordID, n.Version, n.BodySHA256, score}, Span: ByteSpanRequest{Length: len(n.Body)}})
	}
	slices.SortFunc(hits, func(a, b SemanticPassageHit) int {
		if a.Score != b.Score {
			return b.Score - a.Score
		}
		return strings.Compare(a.RecordID, b.RecordID)
	})
	return SemanticRetrievalResult{ModelSHA256: strings.Repeat("c", 64), Algorithm: "offline-fixture/1", Indexed: len(req.Notes), Hits: hits[:min(len(hits), 100)]}, nil
}

func TestRankOfflineMatchesStoreIndexOrder(t *testing.T) {
	ctx := context.Background()
	s, _ := testOperator(t)
	repo := uuid.NewString()
	raw, err := os.ReadFile("testdata/retrieval-quality.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Notes []struct {
			Body string `json:"body"`
		} `json:"notes"`
		Queries []struct {
			Query string `json:"query"`
		} `json:"queries"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	bodies := []string{}
	for _, n := range fixture.Notes {
		bodies = append(bodies, n.Body)
	}
	// Ties on lexical evidence exercise recency and record-ID order; an
	// identical body exercises duplicate suppression; hyphenated and quoted
	// terms exercise adjacent compounds and the literal tier.
	bodies = append(bodies,
		"Restart the storage worker after a migration.",
		"Restart the storage worker after a migration.",
		"Storage worker restart is handled by systemd.",
		"The semantic-index rebuild finishes before the swap.",
		"A semantic index rebuild runs beside the active one.",
		"Use git-land to integrate a worktree branch.",
		"Unrelated note about fruit preferences.",
	)
	kinds := []string{"note", "lesson", "decision", "procedure", "observation", "preference"}
	records := []OfflineRecord{}
	for i, body := range bodies {
		d := projectNote(repo)
		d.Sensitivity = "shareable"
		d.Kind = kinds[i%len(kinds)]
		d.Body = body
		r, err := s.Create(ctx, CreateRequest{uuid.NewString(), d})
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, OfflineRecord{RecordID: r.RecordID, Version: r.Version, Kind: r.Kind, Body: r.Body, TaskID: r.Scope.TaskID, RunID: r.Scope.RunID, WrittenAt: r.WrittenAt})
	}
	queries := []string{"storage worker restart", "semantic-index rebuild", `"git-land" worktree`, "How do I restart the storage worker?", "fruit"}
	for _, q := range fixture.Queries {
		queries = append(queries, q.Query)
	}
	s.semanticRetriever = fixtureDense
	// One index serves every query, as the evaluator uses it; its cached
	// body terms must not change any later ranking.
	shared, err := NewOfflineIndex(records)
	if err != nil {
		t.Fatal(err)
	}
	for _, semantic := range []bool{false, true} {
		for _, query := range queries {
			t.Run(fmt.Sprintf("semantic=%v/%s", semantic, query), func(t *testing.T) {
				req := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: query, Purpose: "context", AvailableTokens: 64000, Semantic: semantic}
				index, err := s.Index(ctx, req, Destination{"hosted", false})
				if err != nil {
					t.Fatal(err)
				}
				// The receipt retains every ranked candidate's position, including
				// those the byte budget left out of this page.
				rows, err := s.pool.Query(ctx, `SELECT c.record_id::text,(c.detail->>'rank')::int,v.body FROM cairn.retrieval_candidate c
 JOIN cairn.record_version v ON v.record_id=c.record_id AND v.version=c.version
 WHERE c.receipt_id=$1 AND (c.detail->>'rank')::int>0 ORDER BY 2`, index.Package.ReceiptID)
				if err != nil {
					t.Fatal(err)
				}
				want := []string{}
				bodies := map[string]bool{}
				for rows.Next() {
					var id, body string
					var rank int
					if err := rows.Scan(&id, &rank, &body); err != nil {
						t.Fatal(err)
					}
					if !bodies[body] && len(want) < 100 {
						want = append(want, id)
					}
					bodies[body] = true
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				page := []string{}
				for _, e := range index.Package.Semantic.Index {
					page = append(page, e.RecordID)
				}
				if (len(page) == 0) != (len(want) == 0) || !isSubsequence(page, want) {
					t.Fatalf("delivered page %v is not in retained rank order %v", page, want)
				}
				search := OfflineSearch{Query: query}
				if semantic {
					search.Dense = fixtureDense
				}
				got, err := RankOffline(ctx, search, records)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got.RecordIDs, want) {
					t.Fatalf("offline order differs from store index order\n got %v\nwant %v", got.RecordIDs, want)
				}
				reused, err := shared.Rank(ctx, search)
				if err != nil || !slices.Equal(reused.RecordIDs, want) {
					t.Fatalf("shared index order differs (%v)\n got %v\nwant %v", err, reused.RecordIDs, want)
				}
				if semantic && got.DiscoveryState != "ready" {
					t.Fatalf("dense channel not used: %+v", got)
				}
			})
		}
	}
}

func isSubsequence(short, long []string) bool {
	at := 0
	for _, id := range long {
		if at < len(short) && short[at] == id {
			at++
		}
	}
	return at == len(short)
}

func TestRankOfflineRefusesEmptyQueryAndRepeatedRecords(t *testing.T) {
	if _, err := RankOffline(context.Background(), OfflineSearch{Query: "  "}, nil); err == nil {
		t.Fatal("empty query accepted")
	}
	r := OfflineRecord{RecordID: uuid.NewString(), Version: 1, Kind: "note", Body: "x", TaskID: "*", RunID: "*"}
	if _, err := RankOffline(context.Background(), OfflineSearch{Query: "x"}, []OfflineRecord{r, r}); err == nil {
		t.Fatal("repeated record accepted")
	}
}
