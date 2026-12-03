package core

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5"
)

// CiteRequest replaces the source citations of an ordinary note. An explicit
// empty list clears current citations; earlier versions retain their sources.
type CiteRequest struct {
	RequestID         string                    `json:"request_id"`
	RecordID          string                    `json:"record_id"`
	ExpectedVersion   int                       `json:"expected_version"`
	Repo              string                    `json:"repo"`
	EvidenceCitations []EvidenceCitationRequest `json:"evidence_citations"`
}

func (s *Store) Cite(ctx context.Context, req CiteRequest) (Revision, error) {
	routed, err := s.cite(ctx, req, s.writeDestination())
	return routed.Revision, err
}

func (s *Store) CiteRouted(ctx context.Context, req CiteRequest, dest Destination) (RoutedRevision, error) {
	if err := validEventDestination(dest); err != nil {
		return RoutedRevision{}, err
	}
	return s.cite(ctx, req, dest)
}

func (s *Store) cite(ctx context.Context, req CiteRequest, dest Destination) (RoutedRevision, error) {
	if err := validID(req.RecordID); err != nil {
		return RoutedRevision{}, err
	}
	if req.ExpectedVersion < 1 || strings.TrimSpace(req.Repo) == "" || req.Repo == "*" || len(req.Repo) > 256 || req.EvidenceCitations == nil || len(req.EvidenceCitations) > 32 {
		return RoutedRevision{}, failure("INVALID_REQUEST", "citation update requires a repository, positive expected_version and explicit list of at most 32 citations")
	}
	if err := s.checkRepo(req.Repo); err != nil {
		return RoutedRevision{}, err
	}
	revision, err := privileged(ctx, s, "cite", req.RequestID, req, func(tx pgx.Tx) (RoutedRevision, error) {
		old, err := readRecord(ctx, tx, req.RecordID)
		if err != nil {
			return RoutedRevision{}, err
		}
		if old.Scope.Repo != req.Repo {
			return RoutedRevision{}, failure("AUTHORITY_DENIED", "record is outside the requested repository")
		}
		routing, err := s.routeEditTx(ctx, tx, req.RequestID, "cite", old, req.ExpectedVersion, old.Kind, old.Body, dest, func() string {
			citations, _ := json.Marshal(req.EvidenceCitations)
			return "Evidence citations: " + string(citations)
		})
		if err != nil {
			return RoutedRevision{}, err
		}
		if routing != nil {
			return RoutedRevision{Revision{old.RecordID, old.Version}, routing}, nil
		}
		r, err := s.editVersionWithCitations(ctx, tx, EditRequest{RequestID: req.RequestID, RecordID: req.RecordID, ExpectedVersion: req.ExpectedVersion, Draft: old.Draft}, &req.EvidenceCitations)
		if err != nil {
			return RoutedRevision{}, err
		}
		return RoutedRevision{Revision: Revision{r.RecordID, r.Version}}, nil
	})
	return s.confirmRevision(ctx, req.Repo, revision, err, dest)
}
