package core

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
)

const maxExactRefs = 32

// NormalizeExactRefs validates, deduplicates and sorts exact record-version
// references so the sealed selector has one canonical form.
func NormalizeExactRefs(refs []RecordVersionRef) ([]RecordVersionRef, error) {
	if len(refs) == 0 || len(refs) > maxExactRefs {
		return nil, failure("INVALID_REQUEST", "exact_refs requires 1 to 32 references")
	}
	out := make([]RecordVersionRef, 0, len(refs))
	for _, ref := range refs {
		if err := validID(ref.RecordID); err != nil {
			return nil, err
		}
		if ref.Version < 1 {
			return nil, failure("INVALID_REQUEST", "exact_refs requires positive versions")
		}
		if !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	slices.SortFunc(out, func(a, b RecordVersionRef) int {
		if a.RecordID != b.RecordID {
			if a.RecordID < b.RecordID {
				return -1
			}
			return 1
		}
		return a.Version - b.Version
	})
	return out, nil
}

type RefStatus struct {
	Ref            RecordVersionRef `json:"ref"`
	Status         string           `json:"status"`
	CurrentVersion int              `json:"current_version,omitempty"`
}

type IndexRefsResult struct {
	Index    IndexResult `json:"index"`
	Statuses []RefStatus `json:"statuses"`
}

// IndexRefs resolves exact record versions into a fresh index receipt without
// lexical discovery. It reuses Compile (eligibility, mandatory bootstrap,
// conflict closure, recall-window charging) and reports every requested ref.
// A newer version is never substituted for the requested one, and a ref that
// is not currently visible to this destination reports only "unavailable".
func (s *Store) IndexRefs(ctx context.Context, req CompileRequest, dest Destination) (IndexRefsResult, error) {
	if len(req.ExactRefs) == 0 {
		return IndexRefsResult{}, failure("INVALID_REQUEST", "index-refs requires exact_refs")
	}
	req.Mode = "index"
	result, err := s.Index(ctx, req, dest)
	if err != nil {
		return IndexRefsResult{}, err
	}
	included := map[RecordVersionRef]bool{}
	for _, entry := range result.Package.Semantic.Index {
		included[RecordVersionRef{entry.RecordID, entry.Version}] = true
	}
	for _, sel := range result.Package.Semantic.Selected {
		included[RecordVersionRef{sel.Record.RecordID, sel.Record.Version}] = true
	}
	statuses := make([]RefStatus, 0, len(req.ExactRefs))
	var missing []int
	for i, ref := range req.ExactRefs {
		st := RefStatus{Ref: ref, Status: "included"}
		if !included[ref] {
			st.Status = "unavailable"
			missing = append(missing, i)
		}
		statuses = append(statuses, st)
	}
	if len(missing) > 0 {
		if err := s.classifyMissingRefs(ctx, req, dest, result.Package.ReceiptID, statuses, missing); err != nil {
			return IndexRefsResult{}, err
		}
	}
	return IndexRefsResult{Index: result, Statuses: statuses}, nil
}

// classifyMissingRefs distinguishes a moved version and an eligible-but-
// unbudgeted ref from an inaccessible one, disclosing nothing beyond the
// caller-supplied ref itself for inaccessible sources.
func (s *Store) classifyMissingRefs(ctx context.Context, req CompileRequest, dest Destination, receiptID string, statuses []RefStatus, missing []int) error {
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, i := range missing {
		ref := statuses[i].Ref
		var current int
		var repo, taskID, runID, sensitivity, lifecycle string
		var payloadDeleted bool
		err := tx.QueryRow(ctx, `SELECT m.current_version,v.repo,v.task_id,v.run_id,m.sensitivity,m.lifecycle,
			EXISTS(SELECT 1 FROM cairn.record_version x WHERE x.record_id=m.record_id AND x.version=$2 AND x.payload_deleted_by IS NOT NULL)
			FROM cairn.memory_record m JOIN cairn.record_version v ON v.record_id=m.record_id AND v.version=m.current_version
			WHERE m.record_id=$1`, ref.RecordID, ref.Version).Scan(&current, &repo, &taskID, &runID, &sensitivity, &lifecycle, &payloadDeleted)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		visible := lifecycle == "active" && !payloadDeleted && repo == req.Scope.Repo &&
			(taskID == "*" || taskID == req.Scope.TaskID) && (runID == "*" || runID == req.Scope.RunID) &&
			(dest.AllowLocal || sensitivity == "shareable") && s.checkRepo(repo) == nil
		if !visible {
			continue
		}
		if current != ref.Version {
			statuses[i].Status = "version_changed"
			statuses[i].CurrentVersion = current
			continue
		}
		var reason string
		if err := tx.QueryRow(ctx, `SELECT reason FROM cairn.retrieval_candidate WHERE receipt_id=$1 AND record_id=$2 AND version=$3`, receiptID, ref.RecordID, ref.Version).Scan(&reason); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			return err
		}
		switch reason {
		case "OPTIONAL_BUDGET", "TOTAL_BUDGET", "WINDOW_BUDGET", "WHOLE_PULL_BUDGET":
			statuses[i].Status = "omitted_budget"
		}
	}
	return tx.Commit(ctx)
}
