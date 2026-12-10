package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	maxInventoryEntries  = 256
	maxInventorySpans    = 16
	inventoryPurposeText = "context; specific purpose unspecified"
)

type SourceInventoryEntry struct {
	Ref             RecordVersionRef  `json:"ref"`
	Purpose         string            `json:"purpose"`
	BodySHA256      string            `json:"body_sha256,omitempty"`
	Extent          string            `json:"extent"`
	Spans           []ByteSpanRequest `json:"spans,omitempty"`
	Basis           string            `json:"basis"`
	RequiresRefetch bool              `json:"requires_refetch"`
	UpdatedAt       time.Time         `json:"updated_at"`
}

type RetainSourceRequest struct {
	RequestID string            `json:"request_id"`
	Ref       RecordVersionRef  `json:"ref"`
	Purpose   string            `json:"purpose,omitempty"`
	Spans     []ByteSpanRequest `json:"spans,omitempty"`
}

type DropSourceRequest struct {
	RequestID string           `json:"request_id"`
	Ref       RecordVersionRef `json:"ref"`
}

type ListSourcesRequest struct {
	Limit int   `json:"limit,omitempty"`
	After int64 `json:"after,omitempty"`
}

type SourceInventoryResult struct {
	Available  bool                   `json:"available"`
	Reason     string                 `json:"reason,omitempty"`
	Entries    []SourceInventoryEntry `json:"entries"`
	Retained   bool                   `json:"retained,omitempty"`
	Dropped    bool                   `json:"dropped,omitempty"`
	Evicted    int                    `json:"evicted,omitempty"`
	Suppressed int                    `json:"suppressed,omitempty"`
	More       bool                   `json:"more,omitempty"`
	NextAfter  *int64                 `json:"next_after,omitempty"`
}

func (s *Store) inventorySession() (string, bool) {
	if s == nil || s.session == nil {
		return "", false
	}
	return s.session.Ref.AgentID, true
}

func inventoryUnavailable() SourceInventoryResult {
	return SourceInventoryResult{Available: false, Reason: "inventory_unavailable_no_session", Entries: []SourceInventoryEntry{}}
}

func validateInventoryRef(ref RecordVersionRef, purpose string, spans []ByteSpanRequest) error {
	if err := validID(ref.RecordID); err != nil {
		return err
	}
	if ref.Version < 1 {
		return failure("INVALID_REQUEST", "source reference requires a positive version")
	}
	if len(purpose) > 512 || strings.TrimSpace(purpose) != purpose {
		return failure("INVALID_REQUEST", "purpose must be trimmed text of at most 512 bytes")
	}
	if len(spans) > maxInventorySpans {
		return failure("INVALID_REQUEST", "source reference carries too many spans")
	}
	for _, span := range spans {
		if span.Offset < 0 || span.Offset >= 65536 || span.Length < 1 || span.Length > 65536 {
			return failure("INVALID_REQUEST", "source span requires offset 0-65535 and length 1-65536")
		}
	}
	return nil
}

// inventoryVisible reports whether an exact version is currently readable by
// this destination, together with its full-body digest. Callers must not
// disclose metadata for a source this returns false for.
func inventoryVisible(ctx context.Context, tx pgx.Tx, s *Store, ref RecordVersionRef, dest Destination) (string, bool, error) {
	var repo, sensitivity, lifecycle, digest string
	var deleted bool
	err := tx.QueryRow(ctx, `SELECT v.repo,m.sensitivity,m.lifecycle,v.payload_deleted_by IS NOT NULL,
		CASE WHEN v.payload_deleted_by IS NULL THEN encode(sha256(convert_to(v.body,'UTF8')),'hex') ELSE '' END
		FROM cairn.memory_record m JOIN cairn.record_version v ON v.record_id=m.record_id AND v.version=$2
		WHERE m.record_id=$1`, ref.RecordID, ref.Version).Scan(&repo, &sensitivity, &lifecycle, &deleted, &digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if lifecycle != "active" || deleted || s.checkRepo(repo) != nil || (!dest.AllowLocal && sensitivity != "shareable") {
		return "", false, nil
	}
	return digest, true, nil
}

// upsertInventoryTx records or refreshes one entry inside the caller's
// transaction, evicting oldest entries past the per-session cap.
func upsertInventoryTx(ctx context.Context, tx pgx.Tx, agentID string, ref RecordVersionRef, purpose, digest, basis string, spans []ByteSpanRequest) (int, error) {
	if purpose == "" {
		purpose = inventoryPurposeText
	}
	extent := "whole"
	if len(spans) > 0 {
		extent = "partial"
	}
	encoded, err := json.Marshal(spans)
	if err != nil {
		return 0, err
	}
	if spans == nil {
		encoded = []byte("[]")
	}
	if _, err = tx.Exec(ctx, `INSERT INTO cairn.session_source_inventory(agent_id,record_id,version,purpose,body_sha256,extent,spans,basis)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT(agent_id,record_id,version) DO UPDATE SET purpose=EXCLUDED.purpose,body_sha256=EXCLUDED.body_sha256,extent=EXCLUDED.extent,spans=EXCLUDED.spans,basis=EXCLUDED.basis,updated_at=transaction_timestamp()`,
		agentID, ref.RecordID, ref.Version, purpose, digest, extent, encoded, basis); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM cairn.session_source_inventory WHERE agent_id=$1 AND seq IN
		(SELECT seq FROM cairn.session_source_inventory WHERE agent_id=$1 ORDER BY seq DESC OFFSET $2)`, agentID, maxInventoryEntries)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// captureEmittedSource records a body an expansion actually delivered to this
// session. It runs in the expansion transaction, so a rolled-back pull never
// leaves an inventory entry behind.
func (s *Store) captureEmittedSource(ctx context.Context, tx pgx.Tx, sel Selection, span *ByteSpanRequest) error {
	agentID, ok := s.inventorySession()
	if !ok {
		return nil
	}
	digest := sha256.Sum256([]byte(sel.Record.Body))
	var spans []ByteSpanRequest
	if span != nil {
		spans = []ByteSpanRequest{*span}
	}
	_, err := upsertInventoryTx(ctx, tx, agentID, RecordVersionRef{sel.Record.RecordID, sel.Record.Version}, "", hex.EncodeToString(digest[:]), "emitted", spans)
	return err
}

// RetainSource records an exact source as a dependency of this session. The
// source must be currently visible; nothing is stored but the reference,
// purpose, digest and delivered extent.
func (s *Store) RetainSource(ctx context.Context, req RetainSourceRequest, dest Destination) (SourceInventoryResult, error) {
	if err := validateInventoryRef(req.Ref, req.Purpose, req.Spans); err != nil {
		return SourceInventoryResult{}, err
	}
	if err := validID(req.RequestID); err != nil {
		return SourceInventoryResult{}, err
	}
	agentID, ok := s.inventorySession()
	if !ok {
		return inventoryUnavailable(), nil
	}
	return mutate(ctx, s, "source-retain", req.RequestID, struct {
		Request     RetainSourceRequest
		Destination Destination
	}{req, dest}, func(tx pgx.Tx) (SourceInventoryResult, error) {
		digest, visible, err := inventoryVisible(ctx, tx, s, req.Ref, dest)
		if err != nil {
			return SourceInventoryResult{}, err
		}
		if !visible {
			return SourceInventoryResult{}, failure("NOT_FOUND", "source version is not currently available to this session")
		}
		evicted, err := upsertInventoryTx(ctx, tx, agentID, req.Ref, req.Purpose, digest, "explicit", req.Spans)
		if err != nil {
			return SourceInventoryResult{}, err
		}
		return SourceInventoryResult{Available: true, Retained: true, Evicted: evicted, Entries: []SourceInventoryEntry{}}, nil
	})
}

// DropSource removes one inventory entry from this session only.
func (s *Store) DropSource(ctx context.Context, req DropSourceRequest, dest Destination) (SourceInventoryResult, error) {
	if err := validateInventoryRef(req.Ref, "", nil); err != nil {
		return SourceInventoryResult{}, err
	}
	if err := validID(req.RequestID); err != nil {
		return SourceInventoryResult{}, err
	}
	agentID, ok := s.inventorySession()
	if !ok {
		return inventoryUnavailable(), nil
	}
	return mutate(ctx, s, "source-drop", req.RequestID, struct {
		Request     DropSourceRequest
		Destination Destination
	}{req, dest}, func(tx pgx.Tx) (SourceInventoryResult, error) {
		tag, err := tx.Exec(ctx, `DELETE FROM cairn.session_source_inventory WHERE agent_id=$1 AND record_id=$2 AND version=$3`, agentID, req.Ref.RecordID, req.Ref.Version)
		if err != nil {
			return SourceInventoryResult{}, err
		}
		return SourceInventoryResult{Available: true, Dropped: tag.RowsAffected() > 0, Entries: []SourceInventoryEntry{}}, nil
	})
}

// ListSources returns this session's inventory with requires_refetch on every
// entry. Entries whose source is no longer visible to this destination are
// suppressed entirely (counted, never described); bodies and handles are
// never restored.
func (s *Store) ListSources(ctx context.Context, req ListSourcesRequest, dest Destination) (SourceInventoryResult, error) {
	if req.Limit < 0 || req.Limit > maxInventoryEntries || req.After < 0 {
		return SourceInventoryResult{}, failure("INVALID_REQUEST", "source list requires a limit of 0-256 and a nonnegative cursor")
	}
	agentID, ok := s.inventorySession()
	if !ok {
		return inventoryUnavailable(), nil
	}
	limit := req.Limit
	if limit == 0 {
		limit = 64
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return SourceInventoryResult{}, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT record_id::text,version,purpose,body_sha256,extent,spans,basis,updated_at,seq
		FROM cairn.session_source_inventory WHERE agent_id=$1 AND seq>$2 ORDER BY seq`, agentID, req.After)
	if err != nil {
		return SourceInventoryResult{}, err
	}
	type row struct {
		entry SourceInventoryEntry
		seq   int64
		raw   []byte
	}
	var stored []row
	for rows.Next() {
		var r row
		if err = rows.Scan(&r.entry.Ref.RecordID, &r.entry.Ref.Version, &r.entry.Purpose, &r.entry.BodySHA256, &r.entry.Extent, &r.raw, &r.entry.Basis, &r.entry.UpdatedAt, &r.seq); err != nil {
			rows.Close()
			return SourceInventoryResult{}, err
		}
		stored = append(stored, r)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return SourceInventoryResult{}, err
	}
	rows.Close()
	result := SourceInventoryResult{Available: true, Entries: []SourceInventoryEntry{}}
	for _, r := range stored {
		_, visible, err := inventoryVisible(ctx, tx, s, r.entry.Ref, dest)
		if err != nil {
			return SourceInventoryResult{}, err
		}
		if !visible {
			result.Suppressed++
			continue
		}
		if len(result.Entries) == limit {
			result.More = true
			break
		}
		if err := json.Unmarshal(r.raw, &r.entry.Spans); err != nil {
			return SourceInventoryResult{}, err
		}
		r.entry.RequiresRefetch = true
		result.Entries = append(result.Entries, r.entry)
		next := r.seq
		result.NextAfter = &next
	}
	if !result.More {
		result.NextAfter = nil
	}
	return result, tx.Commit(ctx)
}
