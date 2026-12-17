package core

import (
	"context"
	"math"
	"slices"

	"github.com/jackc/pgx/v5"
)

// MaxScopedCandidates bounds every count derived from the records one compile
// evaluates: the IDF cohort, the indexed passage search input, a receipt's
// retained candidates and their ranks, and inspection skips. Releases before
// CAIRN-1114 bounded them at 10,000, so every receipt they sealed stays within
// these bounds and replays unchanged. A later release can raise ScopedScanLimit
// up to this bound and this release still inspects and replays its receipts.
const MaxScopedCandidates = 100_000

// ScopedScanLimit is how many records one compile evaluates. A scope within it
// is evaluated whole. Search time grows with the records evaluated, so the
// limit keeps a search inside its callers' deadlines (docs/index-and-pull.md
// gives the measurements); a larger scope degrades as scopedCandidateIDs
// describes instead of refusing.
const ScopedScanLimit = 15_000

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
		return min(s.scanLimit, MaxScopedCandidates)
	}
	return ScopedScanLimit
}

// scopedCandidateIDs returns the active in-scope record IDs one compile
// evaluates, in record ID order, and how many visible ordinary records it left
// unevaluated. Within the bound every scoped record is evaluated, as before.
//
// Beyond it, search degrades instead of refusing: every privileged (B or C)
// record is still evaluated, so required instructions and authority checks
// are unchanged. The rest of the bound goes to the ordinary (A) records the
// destination may see, most specific scope first, then most recently written.
// Records a destination may not see never become retained candidates, so they
// take no room and are not counted: a hosted window and its count disclose no
// local record. Exact references (at most 32) are evaluated as well, so a
// pull by record ID still reaches an older note. Only privileged records
// beyond the bound still refuse.
func (s *Store) scopedCandidateIDs(ctx context.Context, tx pgx.Tx, scope Scope, dest Destination, exact []RecordVersionRef) ([]string, int, error) {
	limit := s.scopedScanLimit()
	rows, err := tx.Query(ctx, `SELECT m.record_id::text`+scopedRecords+` ORDER BY m.record_id LIMIT $4`, scope.Repo, scope.TaskID, scope.RunID, limit+1)
	if err != nil {
		return nil, 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) <= limit {
		return ids, 0, err
	}
	rows, err = tx.Query(ctx, `SELECT m.record_id::text,$5 OR m.sensitivity='shareable'`+scopedRecords+` AND m.class<>'A' ORDER BY m.record_id LIMIT $4`, scope.Repo, scope.TaskID, scope.RunID, limit+1, dest.AllowLocal)
	if err != nil {
		return nil, 0, err
	}
	privileged := []string{}
	room := limit
	for rows.Next() {
		var id string
		var disclosed bool
		if err = rows.Scan(&id, &disclosed); err != nil {
			rows.Close()
			return nil, 0, err
		}
		privileged = append(privileged, id)
		// Only records this destination may see become retained candidates.
		if disclosed {
			room--
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(privileged) > limit {
		return nil, 0, failure("BUDGET_REFUSED", "privileged records in scope exceed the bounded scan; narrow task scope")
	}
	visible := 0
	window := []string{}
	if room == 0 {
		err = tx.QueryRow(ctx, `SELECT count(*)`+scopedRecords+` AND m.class='A' AND ($4 OR m.sensitivity='shareable')`, scope.Repo, scope.TaskID, scope.RunID, dest.AllowLocal).Scan(&visible)
		if err != nil {
			return nil, 0, err
		}
	} else {
		rows, err = tx.Query(ctx, `SELECT m.record_id::text,count(*) OVER ()`+scopedRecords+` AND m.class='A' AND ($5 OR m.sensitivity='shareable')
 ORDER BY (v.task_id<>'*')::int+(v.run_id<>'*')::int DESC,v.written_at DESC,m.record_id LIMIT $4`, scope.Repo, scope.TaskID, scope.RunID, room, dest.AllowLocal)
		if err != nil {
			return nil, 0, err
		}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id, &visible); err != nil {
				rows.Close()
				return nil, 0, err
			}
			window = append(window, id)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return nil, 0, err
		}
	}
	unscanned := visible - len(window)
	ids = append(privileged, window...)
	if len(exact) > 0 {
		refs := make([]string, len(exact))
		for i, ref := range exact {
			refs[i] = ref.RecordID
		}
		rows, err = tx.Query(ctx, `SELECT m.record_id::text,m.class='A' AND ($5 OR m.sensitivity='shareable')`+scopedRecords+` AND m.record_id::text=ANY($4)`, scope.Repo, scope.TaskID, scope.RunID, refs, dest.AllowLocal)
		if err != nil {
			return nil, 0, err
		}
		for rows.Next() {
			var id string
			var visibleOrdinary bool
			if err = rows.Scan(&id, &visibleOrdinary); err != nil {
				rows.Close()
				return nil, 0, err
			}
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
				if visibleOrdinary {
					unscanned--
				}
			}
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return nil, 0, err
		}
	}
	slices.Sort(ids)
	return ids, unscanned, nil
}
