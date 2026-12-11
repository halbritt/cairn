package core

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RecallWindow is the additive, unsealed report of the shared per-window
// recall allowance. Window state is an operational ledger, never part of a
// sealed SemanticPackage, so historical packages keep their original bytes.
type RecallWindow struct {
	Schema         string `json:"schema"`
	WindowID       string `json:"window_id"`
	Generation     string `json:"generation"`
	LimitBytes     int    `json:"limit_bytes"`
	ChargedBytes   int64  `json:"charged_bytes"`
	RemainingBytes int64  `json:"remaining_bytes"`
}

const recallWindowSchema = "cairn.recall-window/1"

func recallWindowReport(id, generation string, limit int, charged int64) *RecallWindow {
	remaining := int64(limit) - charged
	if remaining < 0 {
		remaining = 0
	}
	return &RecallWindow{Schema: recallWindowSchema, WindowID: id, Generation: generation, LimitBytes: limit, ChargedBytes: charged, RemainingBytes: remaining}
}

func validateWindowBudgetBytes(window *int) error {
	if window != nil && (*window < 256 || *window > 1000000) {
		return failure("INVALID_REQUEST", "window_budget_bytes requires 256..1000000 bytes")
	}
	return nil
}

type recallWindowState struct {
	id         string
	generation string
	limit      int
	charged    int64
}

func (w *recallWindowState) remaining() int64 {
	r := int64(w.limit) - w.charged
	if r < 0 {
		return 0
	}
	return r
}

func (w *recallWindowState) report() *RecallWindow {
	return recallWindowReport(w.id, w.generation, w.limit, w.charged)
}

// recallWindowCaller keeps one window ledger per host/profile identity even
// when calls alternate between ForAgentSession and ForWriter on one session.
func (s *Store) recallWindowCaller() string {
	if s.session != nil && s.session.Profile != "" {
		return s.session.Profile
	}
	return s.channel.Principal
}

// recallGenerationKey binds a window to registered session state when the
// caller is identifiable as an agent session: a new execution_id (resume or
// relaunch) or an incremented compaction_count starts a fresh allowance
// automatically. Other callers keep one window per exact scope, so a new
// run label is their fresh allowance. No manual reset exists.
func (s *Store) recallGenerationKey(ctx context.Context, tx pgx.Tx, scope Scope, dest Destination) (string, error) {
	if s.session != nil {
		var execution string
		var compactions int
		err := tx.QueryRow(ctx, `SELECT execution_id::text,compaction_count FROM cairn.agent_session WHERE agent_id=$1 AND repo=$2`, s.session.Ref.AgentID, scope.Repo).Scan(&execution, &compactions)
		if err == nil {
			return "agent:" + s.session.Ref.AgentID + ":" + execution + ":" + strconv.Itoa(compactions), nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
		return "agent:" + s.session.Ref.AgentID + ":" + s.session.Ref.ExecutionID + ":session", nil
	}
	if s.writer != nil {
		generation, err := retrievalGeneration(ctx, tx)
		if err != nil {
			return "", err
		}
		if s.writer.AgentID != "" {
			var execution string
			var compactions int
			err := tx.QueryRow(ctx, `SELECT execution_id::text,compaction_count FROM cairn.agent_session
 WHERE agent_id=$1 AND owner=$2 AND repo=$3 AND (visibility='hosted' OR $4) AND execution_id=$5 AND NOT stopped AND database_generation=$6 FOR SHARE`,
				s.writer.AgentID, s.channel.Principal, scope.Repo, dest.AllowLocal, s.writer.ExecutionID, generation).Scan(&execution, &compactions)
			if err == nil {
				return "agent:" + s.writer.AgentID + ":" + execution + ":" + strconv.Itoa(compactions), nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return "", err
			}
			return "scope", nil
		}
		if s.writer.NativeSessionID != "" {
			rows, err := tx.Query(ctx, `SELECT agent_id::text,execution_id::text,compaction_count FROM cairn.agent_session
 WHERE native_session_id=$1 AND owner=$2 AND repo=$3 AND (visibility='hosted' OR $4) AND NOT stopped AND database_generation=$5
 ORDER BY last_seen DESC,agent_id FOR SHARE`,
				s.writer.NativeSessionID, s.channel.Principal, scope.Repo, dest.AllowLocal, generation)
			if err != nil {
				return "", err
			}
			type liveSession struct {
				agentID, execution string
				compactions        int
			}
			found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (liveSession, error) {
				var l liveSession
				err := row.Scan(&l.agentID, &l.execution, &l.compactions)
				return l, err
			})
			if err != nil {
				return "", err
			}
			if len(found) == 1 {
				return "agent:" + found[0].agentID + ":" + found[0].execution + ":" + strconv.Itoa(found[0].compactions), nil
			}
			return "scope", nil
		}
		return "scope", nil
	}
	if suffix, ok := strings.CutPrefix(s.channel.Principal, "agent/"); ok && validID(suffix) == nil {
		var execution string
		var compactions int
		err := tx.QueryRow(ctx, `SELECT execution_id::text,compaction_count FROM cairn.agent_session WHERE agent_id=$1 AND repo=$2`, suffix, scope.Repo).Scan(&execution, &compactions)
		if err == nil {
			return "agent:" + suffix + ":" + execution + ":" + strconv.Itoa(compactions), nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
	}
	return "scope", nil
}

// resolveRecallWindow finds or creates the window row and locks it for the
// rest of the caller's transaction, serializing charges in one window.
func (s *Store) resolveRecallWindow(ctx context.Context, tx pgx.Tx, scope Scope, dest Destination, limit int) (*recallWindowState, error) {
	generation, err := s.recallGenerationKey(ctx, tx, scope, dest)
	if err != nil {
		return nil, err
	}
	caller := s.recallWindowCaller()
	if _, err = tx.Exec(ctx, `INSERT INTO cairn.recall_window(window_id,caller,repo,task_id,run_id,generation_key,limit_bytes) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(caller,repo,task_id,run_id,generation_key) DO NOTHING`, uuid.NewString(), caller, scope.Repo, scope.TaskID, scope.RunID, generation, limit); err != nil {
		return nil, err
	}
	w := &recallWindowState{generation: generation}
	if err = tx.QueryRow(ctx, `SELECT window_id::text,limit_bytes,charged_bytes FROM cairn.recall_window WHERE caller=$1 AND repo=$2 AND task_id=$3 AND run_id=$4 AND generation_key=$5 FOR UPDATE`, caller, scope.Repo, scope.TaskID, scope.RunID, generation).Scan(&w.id, &w.limit, &w.charged); err != nil {
		return nil, err
	}
	if w.limit != limit {
		return nil, failure("INVALID_REQUEST", "window_budget_bytes differs from the limit already established for this context window; use a new execution or run to change it")
	}
	return w, nil
}

// debitRecallWindow charges one delivery inside the transaction that already
// commits its receipt or expansion, so idempotent replays never re-charge.
func debitRecallWindow(ctx context.Context, tx pgx.Tx, w *recallWindowState, receiptID, kind string, cost int) error {
	if _, err := tx.Exec(ctx, `UPDATE cairn.recall_window SET charged_bytes=charged_bytes+$2,updated_at=clock_timestamp() WHERE window_id=$1`, w.id, cost); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO cairn.recall_charge(charge_id,window_id,receipt_id,kind,bytes) VALUES($1,$2,NULLIF($3,'')::uuid,$4,$5)`, uuid.NewString(), w.id, receiptID, kind, cost); err != nil {
		return err
	}
	w.charged += int64(cost)
	return nil
}

// lockRecallWindow locks an existing window by ID (expansion path).
func lockRecallWindow(ctx context.Context, tx pgx.Tx, id string) (*recallWindowState, error) {
	w := &recallWindowState{id: id}
	if err := tx.QueryRow(ctx, `SELECT generation_key,limit_bytes,charged_bytes FROM cairn.recall_window WHERE window_id=$1 FOR UPDATE`, id).Scan(&w.generation, &w.limit, &w.charged); err != nil {
		return nil, err
	}
	return w, nil
}

// recallWindowForReceipt reports the current totals of the window a receipt
// was charged to, or nil when the receipt predates window charging.
func recallWindowForReceipt(ctx context.Context, tx pgx.Tx, receiptID string) (*RecallWindow, error) {
	var id, generation string
	var limit int
	var charged int64
	err := tx.QueryRow(ctx, `SELECT w.window_id::text,w.generation_key,w.limit_bytes,w.charged_bytes FROM cairn.recall_window w
		WHERE w.window_id=(SELECT window_id FROM cairn.index_session WHERE receipt_id=$1)
		   OR w.window_id=(SELECT window_id FROM cairn.recall_charge WHERE receipt_id=$1 ORDER BY created_at LIMIT 1)
		LIMIT 1`, receiptID).Scan(&id, &generation, &limit, &charged)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return recallWindowReport(id, generation, limit, charged), nil
}

// recallWindowReplay returns the retained package for an exact retry of a
// window-charged compile, with its window's current totals and no new charge.
func (s *Store) recallWindowReplay(ctx context.Context, tx pgx.Tx, req CompileRequest, dest Destination) (Package, bool, error) {
	var id, nonce, seal string
	var body, retainedDigest []byte
	err := tx.QueryRow(ctx, `SELECT receipt_id::text,nonce::text,seal,semantic_body,request_digest FROM cairn.retrieval_receipt WHERE caller=$1 AND request_id=$2`, s.channel.Principal, req.RequestID).Scan(&id, &nonce, &seal, &body, &retainedDigest)
	if errors.Is(err, pgx.ErrNoRows) {
		return Package{}, false, nil
	}
	if err != nil {
		return Package{}, false, err
	}
	digest, err := compileIntentDigest(req, dest)
	if err != nil {
		return Package{}, false, err
	}
	if !bytes.Equal(retainedDigest, digest[:]) {
		return Package{}, false, failure("IDEMPOTENCY_CONFLICT", "compile request ID has different intent")
	}
	if err = receiptDeliveryCurrent(ctx, tx, id); err != nil {
		return Package{}, false, err
	}
	if err = receiptPayloadAvailable(ctx, tx, id); err != nil {
		return Package{}, false, err
	}
	var semantic SemanticPackage
	if err = decodeSemanticPackage(body, &semantic); err != nil {
		return Package{}, false, err
	}
	_, recomputed, err := sealPackage(semantic)
	if err != nil {
		return Package{}, false, err
	}
	if recomputed != seal {
		return Package{}, false, failure("INTEGRITY_FAILURE", "retained semantic bytes do not reproduce their seal")
	}
	report, err := recallWindowForReceipt(ctx, tx, id)
	if err != nil {
		return Package{}, false, err
	}
	return Package{ReceiptID: id, Nonce: nonce, Seal: seal, Semantic: semantic, Window: report}, true, nil
}

func recallCost(p SemanticPackage) (int, error) {
	if p.Mode == "index" {
		return indexMemoryCost(p)
	}
	rendered, err := (Package{Semantic: p}).Render()
	return len(rendered), err
}

// applyWindowBudget tightens a packed package to the window allowance that
// remains. Per-call caps have already applied; this only removes optional
// entries. Mandatory selections are never removed: required (class C)
// content may overdraw a spent window and the charge records the overdraw.
func applyWindowBudget(p *SemanticPackage, evaluations map[string]*CandidateEvaluation, remaining int64) error {
	return applyWindowBudgetWithPositions(p, evaluations, nil, remaining)
}

func applyWindowBudgetWithPositions(p *SemanticPackage, evaluations map[string]*CandidateEvaluation, positions map[string]int, remaining int64) error {
	omit := func(id string) {
		if e := evaluations[id]; e != nil {
			e.Reason = "WINDOW_BUDGET"
		}
		p.Omitted["WINDOW_BUDGET"]++
	}
	var page *BrowsePage
	if p.Page != nil {
		page = p.Page
	} else if p.Browse != nil {
		page = p.Browse
	}
	for {
		cost, err := recallCost(*p)
		if err != nil {
			return err
		}
		fits := int64(cost) <= remaining
		if fits && p.Mode == "index" && p.MemoryBudget != nil && p.MemoryBudget.InspectionPolicy != "" && p.MemoryBudget.InspectionStatus == "ready" {
			fits = int64(cost)+int64(p.MemoryBudget.MinPullBytes) <= remaining
		}
		if fits {
			return nil
		}
		if p.Mode == "index" {
			if len(p.Index) == 0 {
				return nil
			}
			key := conflictKey(p.Index[len(p.Index)-1].Conflicts)
			for {
				last := p.Index[len(p.Index)-1]
				if page != nil {
					if pos, ok := positions[last.RecordID]; ok && (page.NextOffset == nil || pos < *page.NextOffset) {
						next := pos
						page.NextOffset = &next
					}
				}
				omit(last.RecordID)
				p.Index = p.Index[:len(p.Index)-1]
				if key == "" || len(p.Index) == 0 || conflictKey(p.Index[len(p.Index)-1].Conflicts) != key {
					break
				}
			}
			if len(p.Index) == 0 {
				// Keep the sealed inspection contract valid after its only
				// protected target was window-trimmed.
				inspection := p.MemoryBudget != nil && p.MemoryBudget.InspectionPolicy != ""
				if inspection && p.MemoryBudget.InspectionStatus == "ready" {
					p.MemoryBudget.MinPullBytes = 0
					p.MemoryBudget.InspectionStatus = "no_whole_fits"
					p.MemoryBudget.SkippedUnits++
				}
				if len(p.Selected) == 0 && (!inspection || p.MemoryBudget.InspectionStatus != "no_whole_fits") {
					p.Status = "SCOPE_EMPTY"
				}
				*p = discoveryStatus(*p)
			}
			continue
		}
		if len(p.Selected) == 0 || p.Selected[len(p.Selected)-1].Mandatory {
			return nil
		}
		key := conflictKey(p.Selected[len(p.Selected)-1].Conflicts)
		for {
			last := p.Selected[len(p.Selected)-1]
			omit(last.Record.RecordID)
			p.Selected = p.Selected[:len(p.Selected)-1]
			if key == "" || len(p.Selected) == 0 || conflictKey(p.Selected[len(p.Selected)-1].Conflicts) != key {
				break
			}
		}
		if len(p.Selected) == 0 {
			p.Status = "SCOPE_EMPTY"
		}
	}
}
