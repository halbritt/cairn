package core

import (
	"context"
	"math"
	"slices"

	"github.com/jackc/pgx/v5"
)

// MaxScopedCandidates bounds every count derived from the records one compile
// evaluates: the retained IDF members, the indexed passage search input, a receipt's
// retained candidates and their ranks, page offsets and inspection skips.
// Releases before CAIRN-1114 bounded them at 10,000, so every receipt they
// sealed stays within these bounds and replays unchanged. A later release can
// raise ScopedScanLimit up to MaxScopedCandidates-scanHeadroom and this release
// still inspects and replays its receipts.
const MaxScopedCandidates = 100_000

// MaxIndexOffset bounds browse and ranked page offsets. A page offset counts
// allocation units among one compile's candidates, so every next_offset a
// search returns is within it.
const MaxIndexOffset = MaxScopedCandidates

// ScopedScanLimit is how many records one compile evaluates. A scope within it
// is evaluated whole. Search time grows with the records evaluated, so the
// limit keeps a search inside its callers' deadlines (docs/index-and-pull.md
// gives the measurements); a larger scope degrades as scopedCandidateIDs
// describes instead of refusing.
const ScopedScanLimit = 15_000

// maxConflictCounterparts bounds the open-conflict counterparts a degraded
// window adds back. Past it a group can be split, and advisory qualification
// then omits the whole group as before.
const maxConflictCounterparts = 1_000

// scanHeadroom is the room MaxScopedCandidates keeps beyond the scan limit for
// the records a degraded window adds back: exact references and conflict
// counterparts.
const scanHeadroom = maxExactRefs + maxConflictCounterparts

// ScanLimitReason counts visible ordinary records a degraded scan did not
// evaluate. It appears only in packages whose scope exceeded the limit.
const ScanLimitReason = "SCAN_LIMIT"

// maxIDFWeight is the largest binary IDF weight: ln(N) micro-nats for one
// matching member of the largest cohort.
var maxIDFWeight = int64(math.Round(1_000_000 * math.Log(MaxScopedCandidates)))

// scopedRecords selects the active current versions in one compile scope.
const scopedRecords = ` FROM cairn.memory_record m JOIN cairn.record_version v ON v.record_id=m.record_id AND v.version=m.current_version
 WHERE v.repo=$1 AND v.task_id IN ('*',$2) AND v.run_id IN ('*',$3) AND m.lifecycle='active' AND NOT EXISTS(SELECT FROM cairn.documentarian_recall_excluded unavailable WHERE (unavailable.record_id,unavailable.version)=(v.record_id,v.version))`

func (s *Store) scopedScanLimit() int {
	if s.scanLimit > 0 {
		return min(s.scanLimit, MaxScopedCandidates-scanHeadroom)
	}
	return ScopedScanLimit
}

// The ordinary and sparse scans must use the same visibility predicate.
// CAIRN-1152 can replace this with `$4::boolean IS NOT NULL` when every
// enrolled destination can read all notes, retaining the positional arguments.
const scanVisible = `($4 OR m.sensitivity='shareable')`

// scopedCandidateIDs returns the active in-scope record IDs one compile
// evaluates, in record ID order, and how many visible ordinary records it left
// unevaluated. Within the bound every scoped record is evaluated, as before.
//
// Beyond it, search degrades instead of refusing. Every privileged (B or C)
// record the destination may see is still evaluated, so required instructions
// and authority checks are unchanged; for a hosted destination, local required
// instructions are evaluated as well, so their policy still refuses. The rest
// of the bound goes to the ordinary (A) records the destination may see, most
// specific scope first, then most recently written. Records a destination may
// not see take no room and are not counted, so neither the window, its count
// nor a refusal discloses a local optional record. The kept records the
// destination may see (exact references and, for rechecks, the delivered
// records) are evaluated as well, so a pull by record ID still reaches an
// older note and an unrelated newer note cannot make a delivered one stale. Last, the visible counterparts of open conflicts
// with visible evaluated records are added, those of kept records first, so a
// window never splits a dispute. Only visible privileged records beyond the
// bound still refuse.
func (s *Store) scopedCandidateIDs(ctx context.Context, tx pgx.Tx, scope Scope, dest Destination, keep []string, scan *lexicalScan) ([]string, int, error) {
	limit := s.scopedScanLimit()
	// A single chunk is cheaper than a separate filtering pass. Only
	// visible notes determine whether to switch the receipt format.
	// Read APIs can open older stores while migration 119 is pending.
	if scan != nil {
		var large bool
		err := tx.QueryRow(ctx, `SELECT current_setting('server_encoding')='UTF8'
 AND EXISTS(SELECT FROM public.cairn_migration WHERE version=119)
 AND EXISTS(SELECT 1`+scopedRecords+` AND `+scanVisible+` OFFSET $5)`, scope.Repo, scope.TaskID, scope.RunID, dest.AllowLocal, candidateReadChunkSize).Scan(&large)
		if err != nil {
			return nil, 0, err
		}
		if !large {
			scan = nil
		}
	}
	collect := func(sql string, args ...any) ([]string, error) {
		rows, err := tx.Query(ctx, `SELECT m.record_id::text`+scopedRecords+sql, append([]any{scope.Repo, scope.TaskID, scope.RunID}, args...)...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if scan == nil {
		ids, err := collect(` ORDER BY m.record_id LIMIT $4`, limit+1)
		if err != nil || len(ids) <= limit {
			return ids, 0, err
		}
	}
	privileged, err := collect(` AND m.class<>'A' AND `+scanVisible+` ORDER BY m.record_id LIMIT $5`, dest.AllowLocal, limit+1)
	if err != nil {
		return nil, 0, err
	}
	if len(privileged) > limit {
		return nil, 0, failure("BUDGET_REFUSED", "privileged records in scope exceed the bounded scan; narrow task scope")
	}
	ids := privileged
	if !dest.AllowLocal {
		// A hosted search cannot satisfy an applicable local required
		// instruction, so collectCandidates must still see each one. They take
		// no window room. More than the bound cannot be evaluated: refuse
		// rather than skip required policy.
		required, err := collect(` AND m.class='C' AND m.sensitivity='local' AND EXISTS(SELECT FROM cairn.record_authority a WHERE (a.record_id,a.version)=(v.record_id,v.version) AND a.mandatory) ORDER BY m.record_id LIMIT $4`, limit+1)
		if err != nil {
			return nil, 0, err
		}
		if len(required) > limit {
			return nil, 0, failure("POLICY_UNENFORCEABLE", "required local instructions exceed the bounded scan; destination cannot satisfy required policy")
		}
		ids = append(ids, required...)
	}
	visible, window := 0, 0
	room := limit - len(privileged)
	if scan != nil {
		// A fresh lexical receipt can compress the omitted tail. Rank
		// possible matches before truncation, up to the replay and paging
		// safety ceiling. Preserve the original window for old retries.
		if scan.wide {
			room = MaxScopedCandidates - scanHeadroom - len(privileged)
		}
		chosen, total, err := scan.ordinary(ctx, tx, scope, dest, keep, room)
		if err != nil {
			return nil, 0, err
		}
		visible, window = total, len(chosen)
		scan.compact = scan.wide && (window > candidateReadChunkSize || window > limit-len(privileged))
		ids = append(ids, chosen...)
	} else if room == 0 {
		err = tx.QueryRow(ctx, `SELECT count(*)`+scopedRecords+` AND m.class='A' AND `+scanVisible, scope.Repo, scope.TaskID, scope.RunID, dest.AllowLocal).Scan(&visible)
		if err != nil {
			return nil, 0, err
		}
	} else {
		rows, err := tx.Query(ctx, `SELECT m.record_id::text,count(*) OVER ()`+scopedRecords+` AND m.class='A' AND `+scanVisible+`
 ORDER BY (v.task_id<>'*')::int+(v.run_id<>'*')::int DESC,v.written_at DESC,m.record_id LIMIT $5`, scope.Repo, scope.TaskID, scope.RunID, dest.AllowLocal, room)
		if err != nil {
			return nil, 0, err
		}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id, &visible); err != nil {
				rows.Close()
				return nil, 0, err
			}
			ids = append(ids, id)
			window++
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return nil, 0, err
		}
	}
	unscanned := visible - window
	evaluated := make(map[string]bool, len(ids))
	for _, id := range ids {
		evaluated[id] = true
	}
	// add returns up to most selected records not yet evaluated and marks them
	// evaluated. Each visible ordinary one leaves the unscanned count.
	add := func(sql string, most int, args ...any) ([]string, error) {
		rows, err := tx.Query(ctx, `SELECT m.record_id::text,m.class='A' AND `+scanVisible+scopedRecords+sql, append([]any{scope.Repo, scope.TaskID, scope.RunID, dest.AllowLocal}, args...)...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		added := []string{}
		for len(added) < most && rows.Next() {
			var id string
			var visibleOrdinary bool
			if err = rows.Scan(&id, &visibleOrdinary); err != nil {
				return nil, err
			}
			if evaluated[id] {
				continue
			}
			evaluated[id] = true
			added = append(added, id)
			if visibleOrdinary {
				unscanned--
			}
		}
		return added, rows.Err()
	}
	// Only records the destination may see seed anything below: a hosted
	// search that names a local record by ID must behave as for an unknown ID.
	disclosed := make(map[string]bool, len(ids))
	for _, id := range privileged {
		disclosed[id] = true
	}
	for _, id := range ids[len(ids)-window:] {
		disclosed[id] = true
	}
	if len(keep) > 0 {
		kept, err := add(` AND `+scanVisible+` AND m.record_id=ANY($5::uuid[]) ORDER BY m.record_id`, len(keep), keep)
		if err != nil {
			return nil, 0, err
		}
		for _, id := range kept {
			disclosed[id] = true
		}
		ids = append(ids, kept...)
	}
	// Advisory qualification omits a group whole unless every position is
	// evaluated, so close the window over open conflicts. A qualifying
	// component has at most 16 members, so 16 rounds connect it. The kept
	// records go first, so unrelated disputes cannot use up the allowance
	// before the counterparts of a requested or delivered record.
	spare := maxConflictCounterparts
	counterparts := func(frontier []string) error {
		for round := 0; round < 16 && len(frontier) > 0 && spare > 0; round++ {
			var err error
			frontier, err = add(` AND `+scanVisible+` AND m.record_id IN (SELECT o.record_id FROM cairn.conflict_member c JOIN cairn.conflict_group g USING(conflict_id) JOIN cairn.conflict_member o USING(conflict_id)
 WHERE g.resolved_event IS NULL AND c.record_id=ANY($5::uuid[])) ORDER BY m.record_id`, spare, frontier)
			if err != nil {
				return err
			}
			spare -= len(frontier)
			ids = append(ids, frontier...)
			for _, id := range frontier {
				disclosed[id] = true
			}
		}
		return nil
	}
	var seeds []string
	for _, id := range keep {
		if disclosed[id] && !slices.Contains(seeds, id) {
			seeds = append(seeds, id)
		}
	}
	if err = counterparts(seeds); err != nil {
		return nil, 0, err
	}
	seeds = seeds[:0]
	for _, id := range ids {
		if disclosed[id] {
			seeds = append(seeds, id)
		}
	}
	if err = counterparts(seeds); err != nil {
		return nil, 0, err
	}
	slices.Sort(ids)
	return ids, unscanned, nil
}
