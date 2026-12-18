package semantic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/embeddings"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Server indexing and search. Each observed model and text preparation has its
// own generation. The newest ready generation that matches the server answers;
// otherwise the Rust index, when configured, then keyword search. Every
// fallback carries one warning.

// Tests shorten the check and idle intervals.
var (
	checkEvery = 2 * time.Minute
	idleWait   = 2 * time.Second
)

const (
	searchLimit        = 2 * time.Second
	downWait           = 15 * time.Second
	indexBatchNotes    = 8
	exclusionLock      = 728190145 // cairn.lock_semantic_exclusion
	retryCacheLifetime = 5 * time.Minute
	serverAlgorithm    = "server-passage-cosine/1"
)

type generation struct {
	ID       int64
	Identity string
	Model    embeddings.Model
	Prep     embeddings.Preparation
	Ready    bool
}

type serverState struct{ state, warning, model string }

type serverIndex struct {
	pool     *pgxpool.Pool
	settings EmbeddingSettings
	rust     core.SemanticRetriever
	ctx      context.Context

	mu        sync.Mutex
	client    *embedderPair
	rerankers []*rerankSlot
	serving   *generation
	prep      embeddings.Preparation // the selected generation's, for notes not indexed yet
	building  bool
	down      time.Time
	states    map[string]serverState
	recheck   chan struct{}
	selected  serverState
	queries   retryCache[queryVector]
	reranks   retryCache[rerankOutcome]
	dirty     chan struct{}
	pending   map[string]serverState
}

type rerankOutcome struct {
	result  core.RerankResult
	server  string // the reranker that produced the scores
	warning string
}

// rerankSlot is one listed reranker. A search uses the one with the fewest
// of this process's requests in flight, ties to list order.
type rerankSlot struct {
	name     string // its state name: "reranker 1", "reranker 2", ...
	server   EmbeddingServer
	reranker *embeddings.Reranker // nil until opened
	inFlight int
	down     time.Time // tried last until then
}

// StartServerIndex keeps server availability off the API's startup path. rust
// is an optional fallback retriever. The returned close stops indexing and
// waits for it.
func StartServerIndex(owner context.Context, dsn string, settings EmbeddingSettings, rust core.SemanticRetriever) (core.SemanticRetriever, func(), error) {
	if err := settings.Validate(); err != nil {
		return nil, nil, err
	}
	pool, err := pgxpool.New(owner, dsn)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(owner)
	x := &serverIndex{pool: pool, settings: settings, rust: rust, ctx: ctx, states: map[string]serverState{}, recheck: make(chan struct{}, 1)}
	x.dirty = make(chan struct{}, 1)
	x.pending = map[string]serverState{}
	x.client = &embedderPair{settings: settings, report: x.setState, changed: func() {
		x.mu.Lock()
		building := x.building
		x.mu.Unlock()
		if !building {
			x.requestRecheck()
		}
	}}
	for i, server := range settings.Rerankers {
		x.rerankers = append(x.rerankers, &rerankSlot{name: fmt.Sprintf("reranker %d", i+1), server: server})
	}
	saved := make(chan struct{})
	go func() { defer close(saved); x.saveStates(ctx) }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		x.run(ctx)
	}()
	var once sync.Once
	return x.retrieve, func() {
		once.Do(func() {
			cancel()
			<-done
			<-saved
			x.mu.Lock()
			if x.client != nil {
				x.client.Close()
			}
			for _, slot := range x.rerankers {
				if slot.reranker != nil {
					slot.reranker.Close()
				}
			}
			x.mu.Unlock()
			pool.Close()
		})
	}, nil
}

// ---- background indexing ----

func (x *serverIndex) run(ctx context.Context) {
	names := []string{}
	if len(x.settings.Embedders) > 1 {
		names = append(names, "embedder 1", "embedder 2")
	}
	for _, slot := range x.rerankers {
		names = append(names, slot.name)
	}
	// Forget states of servers no longer listed.
	if _, err := x.pool.Exec(ctx, `DELETE FROM cairn.embedding_state WHERE server<>'embedder' AND server<>ALL($1)`, names); err != nil && ctx.Err() == nil {
		slog.Warn("semantic search state was not saved", "error", err)
	}
	wait := 5 * time.Second
	for ctx.Err() == nil {
		progressed, err := x.cycle(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			x.failed(embeddings.Embedder, err)
		}
		if progressed {
			wait = 5 * time.Second
		}
		if !sleep(ctx, wait) {
			return
		}
		wait = min(2*wait, time.Minute)
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// cycle selects the generation that matches the server and keeps it current
// until a check fails or the server changes. It reports whether any check
// succeeded, so the caller can reset its backoff.
func (x *serverIndex) cycle(ctx context.Context) (bool, error) {
	for _, slot := range x.rerankers {
		x.openReranker(ctx, slot)
	}
	client := x.client
	lastGood, err := x.now(ctx)
	if err != nil {
		return false, err
	}
	observed, err := client.Check(ctx, nil)
	if err != nil {
		return false, err
	}
	generations, err := x.generations(ctx)
	if err != nil {
		return true, err
	}
	check := observed
	for _, g := range generations {
		if g.Model.Matches(observed.Model) {
			// Keep the text form of a verified rename.
			if check, err = client.Check(ctx, &g.Model); err != nil {
				return true, err
			}
			break
		}
	}
	model := check.Model
	prep := check.prep
	var target, serving *generation
	for _, g := range generations {
		if target == nil && g.Model.Matches(model) && g.Prep == prep {
			target = g
		}
	}
	if target == nil && check.backup && len(generations) > 0 {
		// A standby cannot replace the primary's model while it is offline.
		return true, &embeddings.Warning{Server: embeddings.Embedder, Reason: embeddings.Unavailable}
	}
	if target == nil {
		if target, err = x.createGeneration(ctx, model, prep); err != nil {
			return true, err
		}
	}
	if target.Ready {
		serving = target
	} else {
		for _, g := range generations {
			if g.Ready && g.Model.Matches(model) && g.Prep.QueryTemplate == prep.QueryTemplate {
				serving = g
				break
			}
		}
	}
	if serving == nil && len(x.settings.Embedders) == 2 {
		// Every query verifies the saved probes before using either server.
		// A compatible standby can still serve while the primary rebuilds.
		for _, g := range generations {
			if g.Ready {
				serving = g
				break
			}
		}
	}
	x.publishSelection(serving, target, check.Warnings)
	cursor := ""
	var skip []string
	failures := map[string]int{}
	var retryAt time.Time
	lastCheck, lastSweep := time.Now(), time.Time{}
	for ctx.Err() == nil {
		if !retryAt.IsZero() && !time.Now().Before(retryAt) {
			skip = nil
			clear(failures)
			retryAt = time.Time{}
			x.requestRecheck()
		}
		worked, failedNotes, err := x.indexBatch(ctx, client, target, &cursor, skip)
		if err != nil {
			if modelChanged(err) {
				return true, x.discardSince(ctx, target, lastGood, err)
			}
			return true, err
		}
		for _, id := range failedNotes {
			if failures[id]++; failures[id] == 3 {
				skip = append(skip, id)
				if retryAt.IsZero() {
					retryAt = time.Now().Add(5 * time.Second)
				}
				x.setState("embedder", "retrying", "Some notes could not be embedded. Retrying shortly.", target.Model.Name)
			}
		}
		if time.Since(lastSweep) > 30*time.Second {
			if err = x.sweepRecent(ctx, target); err != nil {
				return true, err
			}
			lastSweep = time.Now()
		}
		idle := !worked
		if idle && len(skip) == 0 && len(failures) > 0 {
			clear(failures)
			x.requestRecheck()
		}
		recheck := x.takeRecheck()
		if recheck || time.Since(lastCheck) >= checkEvery || idle && !target.Ready && len(skip) == 0 {
			before, err := x.now(ctx)
			if err != nil {
				return true, err
			}
			result, err := client.Check(ctx, &target.Model)
			if err != nil {
				return true, err
			}
			if changed := hasWarning(result.Warnings, embeddings.ModelChanged); changed != nil {
				return true, x.discardSince(ctx, target, lastGood, changed)
			}
			lastGood, lastCheck = before, time.Now()
			if idle && !target.Ready && len(skip) == 0 {
				if err = x.markReady(ctx, target); err != nil {
					return true, err
				}
				serving = target
			}
			if len(skip) == 0 {
				x.publishSelection(serving, target, result.Warnings)
			}
		}
		if idle && !x.wait(ctx, idleWait) {
			return true, nil
		}
	}
	return true, nil
}

// takeRecheck reports whether a search saw signs of a changed model.
func (x *serverIndex) takeRecheck() bool {
	select {
	case <-x.recheck:
		return true
	default:
		return false
	}
}

// wait sleeps, waking early when a search asks for a model check.
func (x *serverIndex) wait(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
	case <-x.recheck:
		x.requestRecheck()
	}
	return true
}

func (x *serverIndex) requestRecheck() {
	select {
	case x.recheck <- struct{}{}:
	default:
	}
}

func hasWarning(warnings []*embeddings.Warning, reason embeddings.Reason) *embeddings.Warning {
	for _, w := range warnings {
		if w.Reason == reason {
			return w
		}
	}
	return nil
}

func modelChanged(err error) bool {
	var w *embeddings.Warning
	return errors.As(err, &w) && w.Reason == embeddings.ModelChanged
}

func (x *serverIndex) now(ctx context.Context) (time.Time, error) {
	var t time.Time
	err := x.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&t)
	return t, err
}

func (x *serverIndex) generations(ctx context.Context) ([]*generation, error) {
	rows, err := x.pool.Query(ctx, `SELECT generation_id,identity_sha256,model,preparation,ready_at IS NOT NULL FROM cairn.embedding_generation ORDER BY ready_at IS NULL,generation_id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*generation{}
	for rows.Next() {
		g := &generation{}
		var model, prep []byte
		if err = rows.Scan(&g.ID, &g.Identity, &model, &prep, &g.Ready); err != nil {
			return nil, err
		}
		if json.Unmarshal(model, &g.Model) != nil || json.Unmarshal(prep, &g.Prep) != nil {
			continue // written by a newer release; leave it alone
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (x *serverIndex) createGeneration(ctx context.Context, model embeddings.Model, prep embeddings.Preparation) (*generation, error) {
	m, err := json.Marshal(model)
	if err != nil {
		return nil, err
	}
	p, err := json.Marshal(prep)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(append(append(m, 0), p...))
	g := &generation{Identity: hex.EncodeToString(sum[:]), Model: model, Prep: prep}
	err = x.pool.QueryRow(ctx, `INSERT INTO cairn.embedding_generation(identity_sha256,model,preparation,dimensions) VALUES($1,$2,$3,$4) RETURNING generation_id`, g.Identity, m, p, model.Dimensions).Scan(&g.ID)
	return g, err
}

// markReady publishes the generation and keeps it plus the newest other
// ready generation, so switching back to that model needs no full rebuild.
func (x *serverIndex) markReady(ctx context.Context, g *generation) error {
	tx, err := x.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `LOCK TABLE cairn.embedding_generation IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE cairn.embedding_generation SET ready_at=clock_timestamp() WHERE generation_id=$1`, g.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("embedding generation was retired")
	}
	_, err = tx.Exec(ctx, `DELETE FROM cairn.embedding_generation WHERE generation_id<>$1 AND generation_id IS DISTINCT FROM
 (SELECT generation_id FROM cairn.embedding_generation WHERE generation_id<>$1 AND ready_at IS NOT NULL ORDER BY ready_at DESC LIMIT 1)`, g.ID)
	if err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	g.Ready = true
	return nil
}

// discardSince removes documents written after the last good model check:
// they may hold vectors from another model with the same name and width.
func (x *serverIndex) discardSince(ctx context.Context, g *generation, lastGood time.Time, cause error) error {
	if _, err := x.pool.Exec(ctx, `DELETE FROM cairn.embedding_document WHERE generation_id=$1 AND indexed_at>$2`, g.ID, lastGood); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// sweepRecent checks recent publications as a precaution. Transactional
// exclusions cover all generations even with the indexer stopped.
func (x *serverIndex) sweepRecent(ctx context.Context, g *generation) error {
	_, err := x.pool.Exec(ctx, `DELETE FROM cairn.embedding_document d WHERE d.generation_id=$1 AND d.indexed_at>clock_timestamp()-interval '15 minutes'
 AND NOT EXISTS(SELECT FROM cairn.semantic_current_source v WHERE (v.record_id,v.version)=(d.record_id,d.version))`, g.ID)
	return err
}

type sourceNote struct {
	id      string
	version int
	body    string
}

// indexBatch embeds the next notes missing from the generation, in record
// order. A cursor of "" after a call means a pass found nothing more.
func (x *serverIndex) indexBatch(ctx context.Context, client *embedderPair, g *generation, cursor *string, skip []string) (bool, []string, error) {
	start := *cursor
	if start == "" {
		start = "00000000-0000-0000-0000-000000000000"
	}
	if skip == nil {
		skip = []string{}
	}
	rows, err := x.pool.Query(ctx, `SELECT v.record_id::text,v.version,v.body FROM cairn.semantic_current_source v
 WHERE v.record_id>$2::uuid AND NOT v.record_id::text=ANY($3)
 AND NOT EXISTS(SELECT FROM cairn.embedding_document d WHERE d.generation_id=$1 AND (d.record_id,d.version)=(v.record_id,v.version))
 ORDER BY v.record_id LIMIT $4`, g.ID, start, skip, indexBatchNotes)
	if err != nil {
		return false, nil, err
	}
	notes := []sourceNote{}
	for rows.Next() {
		var n sourceNote
		if err = rows.Scan(&n.id, &n.version, &n.body); err != nil {
			rows.Close()
			return false, nil, err
		}
		notes = append(notes, n)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return false, nil, err
	}
	if len(notes) == 0 {
		worked := *cursor != ""
		*cursor = ""
		return worked, nil, nil
	}
	*cursor = notes[len(notes)-1].id
	bodies := make([]string, len(notes))
	for i, n := range notes {
		bodies[i] = n.body
	}
	passages, err := client.Index(ctx, g.Model, bodies)
	var failed []string
	if err != nil {
		if !noteLevel(err) {
			return false, nil, err
		}
		// One note's refusal must not hold back the others.
		passages = make([][]embeddings.Passage, len(notes))
		kept := notes[:0]
		for i, n := range notes {
			one, err := client.Index(ctx, g.Model, []string{n.body})
			if err != nil {
				if !noteLevel(err) {
					return false, nil, err
				}
				failed = append(failed, n.id)
				continue
			}
			passages[len(kept)] = one[0]
			kept = append(kept, notes[i])
		}
		notes, passages = kept, passages[:len(kept)]
	}
	return true, failed, x.publish(ctx, g, notes, passages)
}

func noteLevel(err error) bool {
	var w *embeddings.Warning
	return !errors.As(err, &w) || w.Reason == embeddings.InputTooLong
}

// publish stores embedded notes that are still current, all or none. The
// exclusive exclusion lock, taken before the final check, means no deletion
// or exclusion can commit between that check and this commit.
func (x *serverIndex) publish(ctx context.Context, g *generation, notes []sourceNote, passages [][]embeddings.Passage) error {
	if len(notes) == 0 {
		return nil
	}
	ids := make([]string, len(notes))
	for i, n := range notes {
		ids[i] = n.id
	}
	type passageRow struct {
		ordinal, offset, length []int
		ids, vectors            []string
	}
	var rowsIn passageRow
	for i, n := range notes {
		for k, p := range passages[i] {
			if p.Offset < 0 || p.Length <= 0 || p.Offset+p.Length > len(n.body) {
				return fmt.Errorf("invalid passage span")
			}
			v, err := vectorTextWidth(p.Vector, g.Model.Dimensions)
			if err != nil {
				return err
			}
			rowsIn.ids = append(rowsIn.ids, n.id)
			rowsIn.ordinal = append(rowsIn.ordinal, k)
			rowsIn.offset = append(rowsIn.offset, p.Offset)
			rowsIn.length = append(rowsIn.length, p.Length)
			rowsIn.vectors = append(rowsIn.vectors, v)
		}
	}
	for attempt := 0; ctx.Err() == nil; attempt++ {
		published, err := x.publishOnce(ctx, g, notes, ids, rowsIn.ids, rowsIn.ordinal, rowsIn.offset, rowsIn.length, rowsIn.vectors)
		if err != nil || published || attempt == 50 {
			return err
		}
		if !sleep(ctx, 100*time.Millisecond) {
			break
		}
	}
	return ctx.Err()
}

func (x *serverIndex) publishOnce(ctx context.Context, g *generation, notes []sourceNote, ids, pids []string, ordinals, offsets, lengths []int, vectors []string) (bool, error) {
	tx, err := x.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(context.Background())
	// Never wait behind a writer: a writer may be waiting for this lock.
	if _, err = tx.Exec(ctx, `SET LOCAL lock_timeout='200ms'`); err != nil {
		return false, err
	}
	var locked bool
	if err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, exclusionLock).Scan(&locked); err != nil || !locked {
		return false, err
	}
	rows, err := tx.Query(ctx, `SELECT v.record_id::text,v.version,v.body FROM cairn.semantic_current_source v
 WHERE v.record_id::text=ANY($1)`, ids)
	if err != nil {
		return false, err
	}
	current := map[string]sourceNote{}
	for rows.Next() {
		var n sourceNote
		if err = rows.Scan(&n.id, &n.version, &n.body); err != nil {
			rows.Close()
			return false, err
		}
		current[n.id] = n
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return false, err
	}
	keep := map[string]bool{}
	var docIDs, hashes []string
	var versions []int
	for _, n := range notes {
		if c, ok := current[n.id]; ok && c.version == n.version && c.body == n.body {
			keep[n.id] = true
			sum := sha256.Sum256([]byte(n.body))
			docIDs = append(docIDs, n.id)
			versions = append(versions, n.version)
			hashes = append(hashes, hex.EncodeToString(sum[:]))
		}
	}
	if len(docIDs) > 0 {
		if _, err = tx.Exec(ctx, `UPDATE cairn.embedding_publication SET singleton=true`); err != nil {
			return false, err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM cairn.embedding_document WHERE generation_id=$1 AND record_id::text=ANY($2)`, g.ID, docIDs); err != nil {
			return false, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO cairn.embedding_document(generation_id,record_id,version,body_sha256)
 SELECT $1,r,v,h FROM unnest($2::uuid[],$3::int[],$4::text[]) AS t(r,v,h)`, g.ID, docIDs, versions, hashes); err != nil {
			return false, err
		}
		var kp []string
		var ko, koff, klen []int
		var kv []string
		for i, id := range pids {
			if keep[id] {
				kp, ko, koff, klen, kv = append(kp, id), append(ko, ordinals[i]), append(koff, offsets[i]), append(klen, lengths[i]), append(kv, vectors[i])
			}
		}
		if len(kp) > 0 {
			if _, err = tx.Exec(ctx, `INSERT INTO cairn.embedding_passage(generation_id,record_id,ordinal,byte_offset,byte_length,embedding)
 SELECT $1,r,o,f,l,e::public.vector FROM unnest($2::uuid[],$3::int[],$4::int[],$5::int[],$6::text[]) AS t(r,o,f,l,e)`, g.ID, kp, ko, koff, klen, kv); err != nil {
				return false, err
			}
		}
	}
	return true, tx.Commit(ctx)
}

// ---- state, warnings and logs ----

func (x *serverIndex) publishSelection(serving, target *generation, warnings []*embeddings.Warning) {
	x.mu.Lock()
	x.serving = serving
	x.prep = target.Prep
	x.building = !target.Ready
	x.down = time.Time{}
	x.mu.Unlock()
	state, text := "ready", ""
	switch {
	case !target.Ready && serving != nil:
		state, text = "building", "A new embedding index is building; searching the previous one."
	case !target.Ready:
		state, text = "building", "The embedding index is still building."
	}
	if w := hasWarning(warnings, embeddings.Truncation); w != nil {
		text = strings.TrimSpace(text + " The embedding server may be cutting passages short.")
	}
	x.mu.Lock()
	x.selected = serverState{state, text, target.Model.Name}
	x.mu.Unlock()
	x.setState(string(embeddings.Embedder), state, text, target.Model.Name)
}

// recovered restores the selection's state after a successful search.
func (x *serverIndex) recovered() serverState {
	x.mu.Lock()
	selected, current := x.selected, x.states[string(embeddings.Embedder)]
	x.mu.Unlock()
	if current.state == "retrying" {
		return current
	}
	if current != selected {
		x.setState(string(embeddings.Embedder), selected.state, selected.warning, selected.model)
	}
	return selected
}

// failed records a server failure. Searches skip a server that is down for
// a short time instead of waiting for it on every call.
func (x *serverIndex) failed(server embeddings.Server, err error) string {
	reason, text := describe("The embedding server", err)
	if reason == string(embeddings.Down) && server == embeddings.Embedder {
		x.mu.Lock()
		x.down = time.Now().Add(downWait)
		x.mu.Unlock()
	}
	if reason == string(embeddings.ModelChanged) && server == embeddings.Embedder {
		x.mu.Lock()
		if len(x.settings.Embedders) == 1 {
			x.serving = nil
		}
		x.mu.Unlock()
		x.requestRecheck()
	}
	x.setState(string(server), reason, text, "")
	return text
}

func describe(name string, err error) (string, string) {
	var w *embeddings.Warning
	if !errors.As(err, &w) {
		return "failed", name + " could not be used."
	}
	switch w.Reason {
	case embeddings.Down:
		return string(w.Reason), name + " could not be reached."
	case embeddings.Slow:
		return string(w.Reason), name + " did not answer in time."
	case embeddings.Unavailable:
		return string(w.Reason), name + " is unavailable."
	case embeddings.ModelChanged:
		return string(w.Reason), name + "'s model changed; the index is rebuilding."
	case embeddings.Unauthorized:
		return string(w.Reason), name + "'s address is not allowed; run cairn embeddings use again."
	case embeddings.InputTooLong:
		return string(w.Reason), name + " refused a long input."
	case embeddings.Truncation:
		return string(w.Reason), name + " may be cutting passages short."
	}
	return "failed", name + " failed."
}

func (x *serverIndex) setState(server, state, warning, model string) {
	x.mu.Lock()
	old := x.states[server]
	next := serverState{state, warning, model}
	if model == "" {
		next.model = old.model
	}
	changed := old != next
	x.states[server] = next
	if changed {
		x.pending[server] = next
	}
	x.mu.Unlock()
	if !changed {
		return
	}
	select {
	case x.dirty <- struct{}{}:
	default:
	}
	if warning != "" {
		slog.Warn("semantic search fallback", "server", server, "state", state, "warning", warning)
	} else {
		slog.Info("semantic search server ready", "server", server, "model", next.model)
	}
}

// Serialize transitions off the search path. There is at most one pending
// state per configured server, even during a prolonged database outage.
func (x *serverIndex) saveStates(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-x.dirty:
		}
		x.mu.Lock()
		batch := x.pending
		x.pending = map[string]serverState{}
		x.mu.Unlock()
		retry := false
		for server, next := range batch {
			call, cancel := context.WithTimeout(ctx, time.Second)
			_, err := x.pool.Exec(call, `INSERT INTO cairn.embedding_state(server,state,warning,model) VALUES($1,$2,$3,$4)
 ON CONFLICT(server) DO UPDATE SET state=EXCLUDED.state,warning=EXCLUDED.warning,model=EXCLUDED.model,changed_at=clock_timestamp()`,
				server, next.state, truncate(next.warning, 512), truncate(next.model, 512))
			cancel()
			if err != nil && ctx.Err() == nil {
				slog.Warn("semantic search state was not saved", "error", err)
				x.mu.Lock()
				x.pending[server] = x.states[server]
				x.mu.Unlock()
				retry = true
			}
		}
		if retry && sleep(ctx, time.Second) {
			select {
			case x.dirty <- struct{}{}:
			default:
			}
		}
	}
}

func truncate(s string, n int) string {
	for len(s) > n {
		s = s[:n]
		for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 {
			s = s[:len(s)-1]
		}
		if len(s) > 0 && s[len(s)-1] >= 0xC0 {
			s = s[:len(s)-1]
		}
	}
	return s
}

// ---- search ----

func (x *serverIndex) retrieve(call context.Context, req core.SemanticRankRequest) (core.SemanticRetrievalResult, error) {
	deadline := time.Now().Add(searchLimit)
	call, cancel := context.WithDeadline(call, deadline)
	defer cancel()
	x.mu.Lock()
	g, client := x.serving, x.client
	reason := x.states[string(embeddings.Embedder)].warning
	down := time.Now().Before(x.down)
	x.mu.Unlock()
	if g != nil && client != nil && !down {
		remote := call
		if x.rust != nil {
			limit, _ := call.Deadline()
			var finish context.CancelFunc
			remote, finish = context.WithTimeout(call, time.Until(limit)*4/5)
			defer finish()
		}
		r, vector, err := x.searchServer(remote, client, g, req)
		switch {
		case err == nil:
			selected := x.recovered()
			if r.Indexed > 0 {
				r.Warning = strings.TrimSpace(selected.warning + " " + r.Warning)
				x.attachRerank(&r, req.Retry, deadline, x.nearest(g, vector))
				return r, nil
			}
			reason = "No notes in scope are in the embedding index yet."
		case call.Err() != nil && !errors.Is(call.Err(), context.DeadlineExceeded):
			return core.SemanticRetrievalResult{}, call.Err()
		default:
			reason = x.failed(embeddings.Embedder, err)
		}
	}
	if reason == "" {
		reason = "The embedding index is not ready."
	}
	if x.rust != nil {
		r, err := x.rust(call, req)
		if err == nil && (r.Indexed > 0 || len(r.Hits) > 0) {
			r.Warning = reason + " Using the built-in index."
			x.attachRerank(&r, req.Retry, deadline, nil)
			return r, nil
		}
	}
	return core.SemanticRetrievalResult{}, &core.SemanticWarning{Text: reason + " Using keyword search."}
}

func (x *serverIndex) searchServer(ctx context.Context, client *embedderPair, g *generation, req core.SemanticRankRequest) (core.SemanticRetrievalResult, string, error) {
	result := core.SemanticRetrievalResult{ModelSHA256: g.Identity, Algorithm: serverAlgorithm, Hits: []core.SemanticPassageHit{}}
	if len(req.Notes) > core.MaxScopedCandidates || strings.TrimSpace(req.Query) == "" || len(req.Query) > 4096 {
		return result, "", fmt.Errorf("indexed search exceeds input bounds")
	}
	r, vector, err := x.searchGeneration(ctx, client, g, req, result)
	return r, vector, err
}

func (x *serverIndex) searchGeneration(ctx context.Context, client *embedderPair, g *generation, req core.SemanticRankRequest, result core.SemanticRetrievalResult) (core.SemanticRetrievalResult, string, error) {
	key := ""
	if req.Retry != "" {
		key = fmt.Sprintf("%s\x00%d\x00%s", req.Retry, g.ID, req.Query)
	}
	v, ok := x.queries.get(key)
	if !ok {
		var err error
		if v, err = client.Query(ctx, g.Model, req.Query); err != nil {
			return result, "", err
		}
		x.queries.put(key, v)
	}
	vector, err := vectorTextWidth(v.vector, g.Model.Dimensions)
	if err != nil {
		return result, "", err
	}
	result.Warning = v.warning
	refs := make([]core.SemanticScore, 0, len(req.Notes))
	for _, n := range req.Notes {
		refs = append(refs, core.SemanticScore{RecordID: n.RecordID, Version: n.Version, BodySHA256: n.BodySHA256})
	}
	rows, err := x.pool.Query(ctx, `WITH eligible AS MATERIALIZED (
 SELECT d.record_id,d.version,d.body_sha256 FROM jsonb_to_recordset($1::jsonb) AS n(record_id uuid,version integer,body_sha256 text)
 JOIN cairn.embedding_document d ON d.generation_id=$2 AND d.record_id=n.record_id AND d.version=n.version AND d.body_sha256=n.body_sha256
 JOIN cairn.semantic_current_source v ON (v.record_id,v.version)=(d.record_id,d.version)
 ), best AS (
 SELECT DISTINCT ON(e.record_id) e.record_id,e.version,e.body_sha256,p.byte_offset,p.byte_length,(p.embedding <=> $3::public.vector) AS distance
 FROM eligible e JOIN cairn.embedding_passage p ON p.generation_id=$2 AND p.record_id=e.record_id
 ORDER BY e.record_id,distance,p.ordinal
 ), hits AS (SELECT * FROM best ORDER BY distance,record_id LIMIT 100)
 SELECT (SELECT count(*) FROM eligible),h.record_id::text,h.version,h.body_sha256,h.byte_offset,h.byte_length,h.distance
 FROM (SELECT 1) anchor LEFT JOIN hits h ON true ORDER BY h.distance,h.record_id`, refs, g.ID, vector)
	if err != nil {
		return result, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var id, hash *string
		var version, offset, length *int
		var distance *float64
		if err = rows.Scan(&result.Indexed, &id, &version, &hash, &offset, &length, &distance); err != nil {
			return result, "", err
		}
		if id == nil {
			continue
		}
		if distance == nil || math.IsNaN(*distance) || math.IsInf(*distance, 0) {
			return result, "", fmt.Errorf("invalid stored similarity")
		}
		score := int(math.Round(max(-1, min(1, 1-*distance)) * 1000000))
		result.Hits = append(result.Hits, core.SemanticPassageHit{SemanticScore: core.SemanticScore{RecordID: *id, Version: *version, BodySHA256: *hash, Score: score}, Span: core.ByteSpanRequest{Offset: *offset, Length: *length}})
	}
	return result, vector, rows.Err()
}

// nearest finds each note's stored passage nearest the question in the
// generation that answered the search.
func (x *serverIndex) nearest(g *generation, vector string) NearestPassage {
	return func(ctx context.Context, notes []core.RerankNote) (map[string][2]int, error) {
		ids := make([]string, len(notes))
		versions := make([]int, len(notes))
		for i, note := range notes {
			ids[i], versions[i] = note.RecordID, note.Version
		}
		rows, err := x.pool.Query(ctx, `SELECT DISTINCT ON(p.record_id) p.record_id::text,p.byte_offset,p.byte_length
 FROM unnest($2::uuid[],$3::int[]) AS n(id,v)
 JOIN cairn.embedding_document d ON d.generation_id=$1 AND (d.record_id,d.version)=(n.id,n.v)
 JOIN cairn.embedding_passage p ON p.generation_id=$1 AND p.record_id=d.record_id
 ORDER BY p.record_id,p.embedding <=> $4::public.vector,p.ordinal`, g.ID, ids, versions, vector)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := map[string][2]int{}
		for rows.Next() {
			var id string
			var span [2]int
			if err = rows.Scan(&id, &span[0], &span[1]); err != nil {
				return nil, err
			}
			out[id] = span
		}
		return out, rows.Err()
	}
}

// attachRerank lets the compiler reorder the leading results within the same
// search deadline. One reranker scores all of a search's documents: the one
// with the fewest requests in flight, ties to list order. When it fails, the
// next one is tried within the same deadline. Only when none answers does the
// search keep its order, with a warning.
func (x *serverIndex) attachRerank(r *core.SemanticRetrievalResult, retry string, deadline time.Time, nearest NearestPassage) {
	if len(x.rerankers) == 0 {
		return
	}
	x.mu.Lock()
	prep := x.prep
	x.mu.Unlock()
	form := RerankFormFor(x.settings)
	r.RerankDepth = form.Notes
	identity := r.ModelSHA256
	score := func(ctx context.Context, query string, notes []core.RerankNote) (core.RerankResult, error) {
		call, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		documents, err := form.Documents(call, nearest, prep.WindowBytes, prep.StrideBytes, notes)
		key := ""
		if retry != "" && err == nil {
			h := sha256.New()
			for i, n := range notes {
				fmt.Fprintf(h, "%s@%d:%d:%s", n.RecordID, n.Version, len(documents[i]), documents[i])
			}
			key = retry + "\x00" + identity + "\x00" + query + "\x00" + hex.EncodeToString(h.Sum(nil))
			if cached, ok := x.reranks.get(key); ok {
				if cached.warning != "" {
					return core.RerankResult{}, &core.SemanticWarning{Text: cached.warning}
				}
				return cached.result, nil
			}
		}
		text := ""
		var lastError error
		if err == nil {
			order := x.rerankOrder()
			for i, slot := range order {
				attempt, finish := attemptContext(call, i+1 < len(order))
				result, err := x.rerankWith(attempt, slot, query, documents)
				finish()
				if err == nil {
					if text != "" {
						result.Warning = text + " Used another reranker."
					}
					x.reranks.put(key, rerankOutcome{result: result, server: slot.name})
					return result, nil
				}
				if ctx.Err() != nil {
					return core.RerankResult{}, ctx.Err()
				}
				lastError = err
				text = x.rerankFailed(slot, err)
				if call.Err() != nil {
					break
				}
			}
		}
		if ctx.Err() != nil {
			return core.RerankResult{}, ctx.Err()
		}
		switch {
		case len(x.rerankers) > 1:
			if errors.Is(lastError, errRerankMismatch) {
				text = "The rerankers reported different models."
			} else {
				text = "No reranker answered."
			}
		case text == "":
			text = "The reranker could not be used."
		}
		text += " Kept the original order."
		x.reranks.put(key, rerankOutcome{warning: text})
		return core.RerankResult{}, &core.SemanticWarning{Text: text}
	}
	// A serialization retry reuses this callback and its original deadline.
	// Reuse the previous result before any deadline-bound passage lookup.
	var memo retryCache[rerankOutcome]
	r.Rerank = func(ctx context.Context, query string, notes []core.RerankNote) (core.RerankResult, error) {
		if ctx.Err() != nil {
			return core.RerankResult{}, ctx.Err()
		}
		h := sha256.New()
		fmt.Fprintf(h, "%d:%s", len(query), query)
		for _, n := range notes {
			fmt.Fprintf(h, "%s@%d:%v:%d:%s", n.RecordID, n.Version, n.Passage, len(n.Body), n.Body)
		}
		key := hex.EncodeToString(h.Sum(nil))
		if cached, ok := memo.get(key); ok {
			if cached.warning != "" {
				return core.RerankResult{}, &core.SemanticWarning{Text: cached.warning}
			}
			return cached.result, nil
		}
		result, err := score(ctx, query, notes)
		var warning *core.SemanticWarning
		if err == nil {
			memo.put(key, rerankOutcome{result: result})
		} else if errors.As(err, &warning) {
			memo.put(key, rerankOutcome{warning: warning.Text})
		}
		return result, err
	}
}

// rerankOrder lists the rerankers to try: those not recently down first,
// then fewest requests in flight, then list order.
func (x *serverIndex) rerankOrder() []*rerankSlot {
	now := time.Now()
	x.mu.Lock()
	defer x.mu.Unlock()
	order := slices.Clone(x.rerankers)
	slices.SortStableFunc(order, func(a, b *rerankSlot) int {
		if da, db := now.Before(a.down), now.Before(b.down); da != db {
			if da {
				return 1
			}
			return -1
		}
		return a.inFlight - b.inFlight
	})
	return order
}

func (x *serverIndex) rerankWith(ctx context.Context, slot *rerankSlot, query string, documents []string) (core.RerankResult, error) {
	reranker, err := x.openReranker(ctx, slot)
	if err != nil {
		return core.RerankResult{}, err
	}
	x.mu.Lock()
	slot.inFlight++
	x.mu.Unlock()
	scores, model, err := reranker.ScoresWithModel(ctx, query, documents)
	if model == "" {
		model = slot.server.Model
	}
	x.mu.Lock()
	slot.inFlight--
	if err == nil && model != "" && slot != x.rerankers[0] {
		if first := x.states[x.rerankers[0].name].model; first != "" && first != model {
			err = errRerankMismatch
		}
	}
	if err == nil {
		slot.down = time.Time{}
	}
	x.mu.Unlock()
	if err == nil {
		x.setState(slot.name, "ready", "", model)
	}
	return core.RerankResult{Scores: scores, Algorithm: rerankAlgorithm(model)}, err
}

// openReranker resolves and authorizes a reranker once; a refusal is that
// reranker's failure.
func (x *serverIndex) openReranker(ctx context.Context, slot *rerankSlot) (*embeddings.Reranker, error) {
	x.mu.Lock()
	reranker := slot.reranker
	x.mu.Unlock()
	if reranker != nil {
		return reranker, nil
	}
	opened, err := slot.server.OpenReranker(ctx)
	if err != nil {
		x.rerankFailed(slot, err)
		return nil, err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if slot.reranker != nil {
		opened.Close()
		return slot.reranker, nil
	}
	slot.reranker = opened
	return opened, nil
}

var errRerankMismatch = errors.New("reranker model differs from the first server")

// rerankFailed records one reranker's failure under its own name. A
// reranker that could not be reached or answered too slowly is tried last
// for a short time.
func (x *serverIndex) rerankFailed(slot *rerankSlot, err error) string {
	name := "The reranker"
	if len(x.rerankers) > 1 {
		name = "R" + slot.name[1:]
	}
	reason, text := describe(name, err)
	if errors.Is(err, errRerankMismatch) {
		reason, text = "model_mismatch", name+" reported a different model."
	}
	if reason == string(embeddings.Down) || reason == string(embeddings.Slow) {
		x.mu.Lock()
		slot.down = time.Now().Add(downWait)
		if reason == string(embeddings.Down) && slot.reranker != nil {
			slot.reranker.CloseIdleConnections()
			slot.reranker = nil
		}
		x.mu.Unlock()
	}
	x.setState(slot.name, reason, text, "")
	return text
}

func rerankAlgorithm(model string) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.':
			return r
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return '-'
	}, model)
	if name == "" || len(name) > 96 {
		return "server-rerank/1"
	}
	return "server-rerank/1/" + name
}

func vectorTextWidth(vector []float32, width int) (string, error) {
	if len(vector) != width || width <= 0 {
		return "", fmt.Errorf("embedding must have %d dimensions", width)
	}
	var b strings.Builder
	b.WriteByte('[')
	norm := float64(0)
	for n, v := range vector {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return "", fmt.Errorf("embedding must be finite")
		}
		norm += float64(v) * float64(v)
		if n > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(v), 'g', -1, 32))
	}
	if norm == 0 {
		return "", fmt.Errorf("embedding must be nonzero")
	}
	b.WriteByte(']')
	return b.String(), nil
}

// retryCache keeps a request's query vector or rerank scores for its exact
// retries, so a retry reproduces its sealed result.
type retryCache[T any] struct {
	mu      sync.Mutex
	entries map[string]retryEntry[T]
}

type retryEntry[T any] struct {
	value   T
	expires time.Time
}

func (c *retryCache[T]) get(key string) (T, bool) {
	var zero T
	if key == "" {
		return zero, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || time.Now().After(e.expires) {
		return zero, false
	}
	return e.value, true
}

func (c *retryCache[T]) put(key string, value T) {
	if key == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.entries == nil {
		c.entries = map[string]retryEntry[T]{}
	}
	if len(c.entries) >= 512 {
		for k, e := range c.entries {
			if now.After(e.expires) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= 512 {
			c.entries = map[string]retryEntry[T]{}
		}
	}
	c.entries[key] = retryEntry[T]{value, now.Add(retryCacheLifetime)}
}
