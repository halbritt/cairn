package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type DocumentarianProviderFailureRequest struct {
	RequestID string `json:"request_id"`
	Repo      string `json:"repo,omitempty"`
	Campaign  string `json:"campaign"`
	Kind      string `json:"kind"`
}

// ReportDocumentarianProviderFailure changes neither work nor delivery state.
func (s *Store) ReportDocumentarianProviderFailure(ctx context.Context, req DocumentarianProviderFailureRequest, dest Destination) (DocumentarianFailure, error) {
	var empty DocumentarianFailure
	switch req.Kind {
	case "authentication", "quota", "rate_limit", "billing":
	default:
		return empty, failure("INVALID_REQUEST", "unsupported documentarian provider failure")
	}
	if req.Campaign == "" {
		return empty, failure("INVALID_REQUEST", "campaign required")
	}
	repo, err := s.editorialScope(req.Repo, req.Campaign, dest)
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	var a editorialAccess
	guard := func(tx pgx.Tx) error {
		var err error
		a, err = s.editorialAccessTx(ctx, tx, repo, req.Campaign, dest)
		if err != nil {
			return err
		}
		if err = s.requireEditor(a); err != nil {
			return err
		}
		if !a.online {
			return failure("STALE_SESSION", "documentarian execution is offline")
		}
		return nil
	}
	return mutate(ctx, s, "documentarian-provider-failure", req.RequestID, req, func(tx pgx.Tx) (DocumentarianFailure, error) {
		result := DocumentarianFailure{Code: "provider_" + req.Kind}
		err := tx.QueryRow(ctx, `INSERT INTO cairn.documentarian_provider_failure(repo,campaign,sensitivity,binding_revision,execution_id,kind)
			SELECT $1,$2,CASE WHEN a.visibility='local' THEN 'local' ELSE $3 END,$4,$5,$6
			FROM cairn.agent_session a WHERE a.agent_id=$7 AND a.execution_id=$5
			ON CONFLICT(repo,campaign,sensitivity) DO UPDATE SET
			binding_revision=excluded.binding_revision,execution_id=excluded.execution_id,kind=excluded.kind,observed_at=clock_timestamp()
			RETURNING observed_at`, repo, a.campaign, a.sensitivity, a.revision, a.execution, req.Kind, s.session.Ref.AgentID).Scan(&result.At)
		return result, err
	}, guard)
}
