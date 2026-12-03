package core

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ReviseRequest changes only the body of an active ordinary note. The expected
// version and supplied body define the intent, including across retries.
type ReviseRequest struct {
	RequestID       string `json:"request_id"`
	RecordID        string `json:"record_id"`
	ExpectedVersion int    `json:"expected_version"`
	Repo            string `json:"repo"`
	Body            string `json:"body"`
}

// AppendRequest adds Body verbatim after the current body. Callers supply any
// separating whitespace; the combined note keeps the existing 64 KiB limit.
type AppendRequest ReviseRequest

type Revision struct {
	RecordID string `json:"record_id"`
	Version  int    `json:"version"`
}

func (s *Store) Revise(ctx context.Context, req ReviseRequest) (Revision, error) {
	routed, err := s.revise(ctx, req, false, s.writeDestination())
	return routed.Revision, err
}

func (s *Store) Append(ctx context.Context, req AppendRequest) (Revision, error) {
	routed, err := s.revise(ctx, ReviseRequest(req), true, s.writeDestination())
	return routed.Revision, err
}

// The Routed forms serve the API. Their reply says when a worker's edit was
// saved as a proposal for a campaign documentarian instead of being applied.
func (s *Store) ReviseRouted(ctx context.Context, req ReviseRequest, dest Destination) (RoutedRevision, error) {
	if err := validEventDestination(dest); err != nil {
		return RoutedRevision{}, err
	}
	return s.revise(ctx, req, false, dest)
}

func (s *Store) AppendRouted(ctx context.Context, req AppendRequest, dest Destination) (RoutedRevision, error) {
	if err := validEventDestination(dest); err != nil {
		return RoutedRevision{}, err
	}
	return s.revise(ctx, ReviseRequest(req), true, dest)
}

func (s *Store) revise(ctx context.Context, req ReviseRequest, appendBody bool, dest Destination) (RoutedRevision, error) {
	if err := validID(req.RecordID); err != nil {
		return RoutedRevision{}, err
	}
	if req.ExpectedVersion < 1 || strings.TrimSpace(req.Repo) == "" || req.Repo == "*" || len(req.Repo) > 256 || strings.TrimSpace(req.Body) == "" || len(req.Body) > 65536 {
		return RoutedRevision{}, failure("INVALID_REQUEST", "revision requires a repository, positive expected_version and 1-65536 body bytes")
	}
	if err := s.checkRepo(req.Repo); err != nil {
		return RoutedRevision{}, err
	}
	operation := "revise"
	if appendBody {
		operation = "append"
	}
	revision, err := privileged(ctx, s, operation, req.RequestID, req, func(tx pgx.Tx) (RoutedRevision, error) {
		old, err := readRecord(ctx, tx, req.RecordID)
		if err != nil {
			return RoutedRevision{}, err
		}
		if old.Scope.Repo != req.Repo {
			return RoutedRevision{}, failure("AUTHORITY_DENIED", "record is outside the requested repository")
		}
		draft := old.Draft
		draft.Body, draft.Sensitivity = req.Body, old.Sensitivity
		if appendBody {
			draft.Body = old.Body + req.Body
			if len(draft.Body) > 65536 {
				return RoutedRevision{}, failure("INVALID_REQUEST", "appended body exceeds 65536 bytes")
			}
		}
		// editVersion takes the existing attempt/record locks and checks the CAS.
		// A concurrent metadata edit makes this serializable transaction retry or
		// refuse; it cannot be silently overwritten with the earlier snapshot.
		routing, err := s.routeEditTx(ctx, tx, req.RequestID, operation, old, req.ExpectedVersion, old.Kind, draft.Body, dest, func() string {
			if appendBody {
				return "Text to append:\n\n" + req.Body
			}
			return "New body:\n\n" + req.Body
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
	})
	return s.confirmRevision(ctx, req.Repo, revision, err, dest)
}
