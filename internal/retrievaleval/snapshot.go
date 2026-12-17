// Package retrievaleval measures whether one retrieval setup finds the notes
// that answer agents' questions better than another. It works offline on a
// snapshot of shareable notes, a labelled question set and cached vectors;
// none of these belong in the repository. See docs/retrieval-evaluation.md.
package retrievaleval

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	SnapshotSchema = "cairn.retrieval-eval.snapshot/1"
	notesFile      = "notes.jsonl"
	metaFile       = "snapshot.json"
)

// Note is one current, active, shareable, repository-scoped Class A record.
type Note struct {
	RecordID   string    `json:"record_id"`
	Version    int       `json:"version"`
	Kind       string    `json:"kind"`
	TaskID     string    `json:"task_id"`
	RunID      string    `json:"run_id"`
	WrittenAt  time.Time `json:"written_at"`
	BodySHA256 string    `json:"body_sha256"`
	Body       string    `json:"body"`
}

// SnapshotMeta records what the snapshot contains and what it leaves out.
// Counts carry no note content.
type SnapshotMeta struct {
	Schema     string         `json:"schema"`
	CreatedAt  time.Time      `json:"created_at"`
	ID         string         `json:"snapshot_id"`
	Notes      int            `json:"notes"`
	Bytes      int            `json:"bytes"`
	Kinds      map[string]int `json:"kinds"`
	Excluded   map[string]int `json:"excluded"`
	Collection string         `json:"collection"`
	// Today's worker vectors copied with the notes, if any.
	WorkerModelSHA256 string `json:"worker_model_sha256,omitempty"`
	WorkerDocuments   int    `json:"worker_documents,omitempty"`
	WorkerPassages    int    `json:"worker_passages,omitempty"`
}

// Corpus is a loaded snapshot.
type Corpus struct {
	Meta  SnapshotMeta
	Notes []Note
	ByID  map[string]*Note

	canonOnce sync.Once
	canon     map[string]string
}

// Eligible notes match what an agent's repository-scoped search can rank:
// shareable, active, current, Class A, repository scope, and no pins,
// forgotten-evidence dependency, open dispute, scope authorization or
// documentarian recall exclusion. Private (local) records never leave SQL.
const eligibleNotesSQL = `
FROM cairn.memory_record m
JOIN cairn.record_version v ON v.record_id=m.record_id AND v.version=m.current_version
WHERE v.repo=$1 AND m.lifecycle='active' AND m.sensitivity='shareable'`

const excludedChecks = `
 AND m.class='A' AND v.task_id='*' AND v.run_id='*'
 AND NOT EXISTS(SELECT 1 FROM cairn.documentarian_recall_excluded x WHERE (x.record_id,x.version)=(v.record_id,v.version))
 AND NOT EXISTS(SELECT 1 FROM cairn.record_applicability a WHERE a.record_id=v.record_id AND a.version=v.version)
 AND NOT EXISTS(SELECT 1 FROM cairn.deletion_dependency d WHERE d.record_id=v.record_id AND d.version=v.version)
 AND NOT EXISTS(SELECT 1 FROM cairn.scope_authorization s WHERE s.record_id=v.record_id)
 AND NOT EXISTS(SELECT 1 FROM cairn.conflict_member c JOIN cairn.conflict_group g USING(conflict_id) WHERE c.record_id=v.record_id AND g.resolved_event IS NULL)`

// Snapshot copies eligible notes, and optionally today's stored worker
// vectors, from a Cairn database in one read-only repeatable-read
// transaction. It reads in small batches and pauses between them so that a
// live store is not loaded. Private records are filtered in SQL; only their
// count is read.
func Snapshot(ctx context.Context, dsn, collection, dir string, withVectors bool, pause time.Duration) (SnapshotMeta, error) {
	meta := SnapshotMeta{Schema: SnapshotSchema, CreatedAt: time.Now().UTC(), Kinds: map[string]int{}, Excluded: map[string]int{}, Collection: collection}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return meta, err
	}
	config.RuntimeParams["default_transaction_read_only"] = "on"
	config.RuntimeParams["statement_timeout"] = "120000"
	config.RuntimeParams["application_name"] = "cairn-retrieval-eval-snapshot"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return meta, err
	}
	defer conn.Close(context.Background())
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return meta, err
	}
	defer tx.Rollback(context.Background())

	counts := map[string]string{
		"private_records_any_scope":        `SELECT count(*) FROM cairn.memory_record m JOIN cairn.record_version v ON v.record_id=m.record_id AND v.version=m.current_version WHERE v.repo=$1 AND m.lifecycle='active' AND m.sensitivity<>'shareable'`,
		"private_records_repository_scope": `SELECT count(*) FROM cairn.memory_record m JOIN cairn.record_version v ON v.record_id=m.record_id AND v.version=m.current_version WHERE v.repo=$1 AND m.lifecycle='active' AND m.sensitivity<>'shareable' AND v.task_id='*' AND v.run_id='*'`,
		"shareable_task_or_run_scoped":     `SELECT count(*) ` + eligibleNotesSQL + ` AND NOT (v.task_id='*' AND v.run_id='*')`,
		"shareable_repository_scope":       `SELECT count(*) ` + eligibleNotesSQL + ` AND v.task_id='*' AND v.run_id='*'`,
	}
	for name, query := range counts {
		var n int
		if err = tx.QueryRow(ctx, query, collection).Scan(&n); err != nil {
			return meta, fmt.Errorf("count %s: %w", name, err)
		}
		meta.Excluded[name] = n
	}
	rows, err := tx.Query(ctx, `SELECT v.record_id::text,v.version,v.kind,v.task_id,v.run_id,v.written_at,v.body `+eligibleNotesSQL+excludedChecks+` ORDER BY v.record_id`, collection)
	if err != nil {
		return meta, err
	}
	notes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Note, error) {
		var n Note
		err := row.Scan(&n.RecordID, &n.Version, &n.Kind, &n.TaskID, &n.RunID, &n.WrittenAt, &n.Body)
		sum := sha256.Sum256([]byte(n.Body))
		n.BodySHA256 = hex.EncodeToString(sum[:])
		n.WrittenAt = n.WrittenAt.UTC()
		return n, err
	})
	if err != nil {
		return meta, err
	}
	meta.Excluded["repository_scope_not_rankable"] = meta.Excluded["shareable_repository_scope"] - len(notes)
	delete(meta.Excluded, "shareable_repository_scope")
	meta.Notes = len(notes)
	ids := make([]string, len(notes))
	digest := sha256.New()
	for i, n := range notes {
		ids[i] = n.RecordID
		meta.Kinds[n.Kind]++
		meta.Bytes += len(n.Body)
		fmt.Fprintf(digest, "%s\x00%d\x00%s\n", n.RecordID, n.Version, n.BodySHA256)
	}
	meta.ID = hex.EncodeToString(digest.Sum(nil))[:16]
	var vectors *VectorSet
	if withVectors {
		vectors, err = snapshotWorkerVectors(ctx, tx, notes, pause)
		if err != nil {
			return meta, err
		}
		meta.WorkerModelSHA256 = vectors.Identity["model_sha256"]
		meta.WorkerDocuments = len(vectors.Docs)
		for _, d := range vectors.Docs {
			meta.WorkerPassages += len(d.Spans)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return meta, err
	}
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return meta, err
	}
	if err = writeJSONL(filepath.Join(dir, notesFile), notes); err != nil {
		return meta, err
	}
	if vectors != nil {
		vectors.SnapshotID = meta.ID
		if err = vectors.Save(filepath.Join(dir, "vectors", "worker-stored.gob")); err != nil {
			return meta, err
		}
	}
	return meta, writeJSON(filepath.Join(dir, metaFile), meta)
}

// snapshotWorkerVectors copies the passages today's worker stored for these
// exact note versions under the most common current model identity.
func snapshotWorkerVectors(ctx context.Context, tx pgx.Tx, notes []Note, pause time.Duration) (*VectorSet, error) {
	byID := map[string]Note{}
	ids := make([]string, len(notes))
	for i, n := range notes {
		byID[n.RecordID] = n
		ids[i] = n.RecordID
	}
	var model string
	if err := tx.QueryRow(ctx, `SELECT d.model_sha256 FROM cairn.semantic_document d WHERE d.record_id=ANY($1::uuid[]) GROUP BY 1 ORDER BY count(*) DESC LIMIT 1`, ids).Scan(&model); err != nil {
		return nil, fmt.Errorf("worker model identity: %w", err)
	}
	set := &VectorSet{Schema: VectorSchema, System: "worker-stored", Identity: map[string]string{"model_sha256": model, "source": "stored passages of the running store"}, Docs: map[string]*VectorDoc{}}
	const batch = 200
	for start := 0; start < len(ids); start += batch {
		chunk := ids[start:min(start+batch, len(ids))]
		rows, err := tx.Query(ctx, `SELECT p.record_id::text,d.version,d.body_sha256,p.byte_offset,p.byte_length,p.embedding::real[]
 FROM cairn.semantic_document d JOIN cairn.semantic_passage p ON p.record_id=d.record_id
 WHERE d.record_id=ANY($1::uuid[]) AND d.model_sha256=$2 ORDER BY p.record_id,p.ordinal`, chunk, model)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, hash string
			var version, offset, length int
			var vector []float32
			if err := rows.Scan(&id, &version, &hash, &offset, &length, &vector); err != nil {
				rows.Close()
				return nil, err
			}
			n := byID[id]
			if version != n.Version || hash != n.BodySHA256 {
				continue // stale derivation: today's search would not use it either
			}
			doc := set.Docs[id]
			if doc == nil {
				doc = &VectorDoc{Version: version, BodySHA256: hash}
				set.Docs[id] = doc
			}
			if set.Dimensions == 0 {
				set.Dimensions = len(vector)
			}
			if len(vector) != set.Dimensions {
				rows.Close()
				return nil, fmt.Errorf("stored vector dimensions differ")
			}
			doc.Spans = append(doc.Spans, [2]int{offset, length})
			doc.Vectors = append(doc.Vectors, normalized(vector))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if pause > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(pause):
			}
		}
	}
	return set, nil
}

// LoadCorpus reads a snapshot directory and checks its digest.
func LoadCorpus(dir string) (*Corpus, error) {
	c := &Corpus{ByID: map[string]*Note{}}
	if err := readJSON(filepath.Join(dir, metaFile), &c.Meta); err != nil {
		return nil, err
	}
	if c.Meta.Schema != SnapshotSchema {
		return nil, fmt.Errorf("unsupported snapshot schema %q", c.Meta.Schema)
	}
	f, err := os.Open(filepath.Join(dir, notesFile))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 1<<20), 8<<20)
	digest := sha256.New()
	for scanner.Scan() {
		var n Note
		if err := json.Unmarshal(scanner.Bytes(), &n); err != nil {
			return nil, err
		}
		sum := sha256.Sum256([]byte(n.Body))
		if hex.EncodeToString(sum[:]) != n.BodySHA256 {
			return nil, fmt.Errorf("note %s body does not match its digest", n.RecordID)
		}
		fmt.Fprintf(digest, "%s\x00%d\x00%s\n", n.RecordID, n.Version, n.BodySHA256)
		c.Notes = append(c.Notes, n)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if id := hex.EncodeToString(digest.Sum(nil))[:16]; id != c.Meta.ID || len(c.Notes) != c.Meta.Notes {
		return nil, fmt.Errorf("snapshot notes do not match snapshot.json")
	}
	sort.Slice(c.Notes, func(i, j int) bool { return c.Notes[i].RecordID < c.Notes[j].RecordID })
	for i := range c.Notes {
		c.ByID[c.Notes[i].RecordID] = &c.Notes[i]
	}
	return c, nil
}

func writeJSONL[T any](path string, items []T) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, item := range items {
		if err := enc.Encode(item); err != nil {
			f.Close()
			return err
		}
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

func readJSONL[T any](path string) ([]T, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 1<<20), 8<<20)
	var out []T
	line := 0
	for scanner.Scan() {
		line++
		if len(scanner.Bytes()) == 0 {
			continue
		}
		var item T
		if err := json.Unmarshal(scanner.Bytes(), &item); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", filepath.Base(path), line, err)
		}
		out = append(out, item)
	}
	return out, scanner.Err()
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
