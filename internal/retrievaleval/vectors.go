package retrievaleval

import (
	"bufio"
	"compress/gzip"
	"encoding/gob"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
)

const VectorSchema = "cairn.retrieval-eval.vectors/1"

// VectorSet holds unit-length passage vectors for snapshot notes from one
// embedding setup. Spans are UTF-8 byte offsets into the note body.
type VectorSet struct {
	Schema     string
	System     string
	SnapshotID string
	Dimensions int
	Identity   map[string]string
	Docs       map[string]*VectorDoc
	// Queries maps question text to its unit vector at full width.
	Queries map[string][]float32
	// Probes are fixed texts embedded when the set was started; every later
	// run must reproduce them (see checkProbes).
	Probes map[string][]float32
}

type VectorDoc struct {
	Version    int
	BodySHA256 string
	Spans      [][2]int
	Vectors    [][]float32
}

func (v *VectorSet) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	z := gzip.NewWriter(w)
	if err := gob.NewEncoder(z).Encode(v); err != nil {
		f.Close()
		return err
	}
	if err := z.Close(); err != nil {
		f.Close()
		return err
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func LoadVectors(path string) (*VectorSet, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(bufio.NewReader(f))
	if err != nil {
		return nil, err
	}
	var v VectorSet
	if err := gob.NewDecoder(z).Decode(&v); err != nil {
		return nil, err
	}
	if v.Schema != VectorSchema {
		return nil, fmt.Errorf("unsupported vector schema %q", v.Schema)
	}
	if v.Docs == nil {
		v.Docs = map[string]*VectorDoc{}
	}
	if v.Queries == nil {
		v.Queries = map[string][]float32{}
	}
	return &v, nil
}

// Coverage counts snapshot notes whose current version has vectors here.
func (v *VectorSet) Coverage(c *Corpus) int {
	n := 0
	for _, note := range c.Notes {
		if d := v.Docs[note.RecordID]; d != nil && d.Version == note.Version && d.BodySHA256 == note.BodySHA256 && len(d.Vectors) > 0 {
			n++
		}
	}
	return n
}

func normalized(v []float32) []float32 {
	sum := 0.0
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	out := make([]float32, len(v))
	if sum == 0 {
		return out
	}
	scale := 1 / math.Sqrt(sum)
	for i, x := range v {
		out[i] = float32(float64(x) * scale)
	}
	return out
}

// truncate keeps the leading dimensions (Matryoshka) and renormalizes.
func truncate(v []float32, dims int) []float32 {
	if dims <= 0 || dims >= len(v) {
		return normalized(v)
	}
	return normalized(v[:dims])
}

func dot(a, b []float32) float64 {
	s := float32(0)
	for i := range a {
		s += a[i] * b[i]
	}
	return float64(s)
}

// DenseHit is one note's best passage for a query.
type DenseHit struct {
	RecordID string
	Score    float64
	Span     [2]int
}

// DenseSearch mirrors the persistent index search: every indexed eligible
// note is scored by its best passage (cosine similarity); notes are ordered
// by score, then record ID, and the first limit are returned. With
// distinct, later copies of a body are dropped before the limit, so copies
// cannot crowd other notes out; without it, copies count against the limit
// as they do in production (semantic/index.go keeps the 100 closest
// records).
func (v *VectorSet) DenseSearch(c *Corpus, query []float32, limit int, distinct bool) (hits []DenseHit, indexed int) {
	hits = make([]DenseHit, 0, len(c.Notes))
	for _, note := range c.Notes {
		d := v.Docs[note.RecordID]
		if d == nil || d.Version != note.Version || d.BodySHA256 != note.BodySHA256 || len(d.Vectors) == 0 {
			continue
		}
		indexed++
		best, at := math.Inf(-1), 0
		for i, p := range d.Vectors {
			if s := dot(query, p); s > best {
				best, at = s, i
			}
		}
		hits = append(hits, DenseHit{RecordID: note.RecordID, Score: best, Span: d.Spans[at]})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].RecordID < hits[j].RecordID
	})
	if distinct {
		seen := map[string]bool{}
		kept := hits[:0]
		for _, h := range hits {
			if body := c.ByID[h.RecordID].BodySHA256; !seen[body] {
				seen[body] = true
				kept = append(kept, h)
			}
		}
		hits = kept
	}
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, indexed
}
