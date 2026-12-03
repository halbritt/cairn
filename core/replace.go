package core

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// ReplaceRequest corrects one uniquely matching passage. NewText must be
// supplied; an explicit empty string removes the passage from a nonblank note.
type ReplaceRequest struct {
	RequestID       string  `json:"request_id"`
	RecordID        string  `json:"record_id"`
	ExpectedVersion int     `json:"expected_version"`
	Repo            string  `json:"repo"`
	OldText         string  `json:"old_text"`
	NewText         *string `json:"new_text"`
}

func (s *Store) Replace(ctx context.Context, req ReplaceRequest) (Revision, error) {
	routed, err := s.replace(ctx, req, Destination{Name: "local", AllowLocal: true})
	return routed.Revision, err
}

func (s *Store) ReplaceForDestination(ctx context.Context, req ReplaceRequest, dest Destination) (Revision, error) {
	routed, err := s.ReplaceRouted(ctx, req, dest)
	return routed.Revision, err
}

func (s *Store) ReplaceRouted(ctx context.Context, req ReplaceRequest, dest Destination) (RoutedRevision, error) {
	if err := validEventDestination(dest); err != nil {
		return RoutedRevision{}, err
	}
	return s.replace(ctx, req, dest)
}

func (s *Store) replace(ctx context.Context, req ReplaceRequest, dest Destination) (RoutedRevision, error) {
	if err := validID(req.RecordID); err != nil {
		return RoutedRevision{}, err
	}
	if req.ExpectedVersion < 1 || strings.TrimSpace(req.Repo) == "" || req.Repo == "*" || len(req.Repo) > 256 || len(req.OldText) == 0 || len(req.OldText) > 65536 || req.NewText == nil || len(*req.NewText) > 65536 || !utf8.ValidString(req.OldText) || !utf8.ValidString(*req.NewText) {
		return RoutedRevision{}, failure("INVALID_REQUEST", "replace requires a repository, positive expected_version, 1-65536 old_text bytes and explicit new_text of at most 65536 bytes; text must be valid UTF-8")
	}
	if err := s.checkRepo(req.Repo); err != nil {
		return RoutedRevision{}, err
	}
	revision, err := privileged(ctx, s, "replace", req.RequestID, req, func(tx pgx.Tx) (RoutedRevision, error) {
		old, err := readRecord(ctx, tx, req.RecordID)
		if err != nil {
			return RoutedRevision{}, err
		}
		if old.Scope.Repo != req.Repo {
			return RoutedRevision{}, failure("AUTHORITY_DENIED", "record is outside the requested repository")
		}
		if old.Version != req.ExpectedVersion {
			return RoutedRevision{}, failure("VERSION_CONFLICT", "record changed; read the current version and reconcile the replacement")
		}
		if old.Class != "A" || old.Lifecycle != "active" {
			return RoutedRevision{}, failure("AUTHORITY_DENIED", "ordinary edit requires an active A record; use an audited transition")
		}
		start := strings.Index(old.Body, req.OldText)
		// Search from the next byte so overlapping matches are ambiguous too.
		if start < 0 || strings.Contains(old.Body[start+1:], req.OldText) {
			return RoutedRevision{}, failure("INVALID_REQUEST", "old_text must match exactly one passage; read the current note and supply enough surrounding text to identify it")
		}
		draft := old.Draft
		draft.Body = old.Body[:start] + *req.NewText + old.Body[start+len(req.OldText):]
		draft.Sensitivity = old.Sensitivity
		if strings.TrimSpace(draft.Body) == "" || len(draft.Body) > 65536 {
			return RoutedRevision{}, failure("INVALID_REQUEST", "replacement must leave a nonblank body of at most 65536 bytes")
		}
		// The ordinary edit locks and rechecks CAS inside this serializable
		// transaction, preserving metadata and citations if the edit commits.
		routing, err := s.routeEditTx(ctx, tx, req.RequestID, "replace", old, req.ExpectedVersion, old.Kind, draft.Body, dest, func() string {
			if *req.NewText == "" {
				return "Remove this passage:\n\n" + req.OldText
			}
			return "Replace this passage:\n\n" + req.OldText + "\n\nwith:\n\n" + *req.NewText
		})
		if err != nil {
			return RoutedRevision{}, err
		}
		if routing != nil {
			return RoutedRevision{Revision{old.RecordID, old.Version}, routing}, nil
		}
		record, err := s.editVersion(ctx, tx, EditRequest{RequestID: req.RequestID, RecordID: req.RecordID, ExpectedVersion: req.ExpectedVersion, Draft: draft})
		if err != nil {
			return RoutedRevision{}, err
		}
		return RoutedRevision{Revision: Revision{record.RecordID, record.Version}}, nil
	}, func(tx pgx.Tx) error {
		if dest.AllowLocal {
			return nil
		}
		var sensitivity string
		err := tx.QueryRow(ctx, `SELECT sensitivity FROM cairn.memory_record WHERE record_id=$1 FOR SHARE`, req.RecordID).Scan(&sensitivity)
		if err == pgx.ErrNoRows || err == nil && sensitivity == "local" {
			return failure("NOT_FOUND", "record not found")
		}
		return err
	})
	return s.confirmRevision(ctx, req.Repo, revision, err, dest)
}
