package core

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// DocumentarianBinding is the documentarian's campaign role binding. The
// alias keeps its JSON byte-identical: the mandate field is dispatch-only
// and omitted while nil.
type DocumentarianBinding = CampaignRoleBinding

func documentarianSpec() specialRoleSpec {
	spec, _ := specialRole("documentarian")
	return spec
}

func readDocumentarianBindingTx(ctx context.Context, tx pgx.Tx, repo, campaign string, allowLocal bool) (*DocumentarianBinding, error) {
	return readSpecialRoleBindingTx(ctx, tx, repo, campaign, "documentarian", allowLocal)
}

func (s *Store) bindDocumentarianTx(ctx context.Context, tx pgx.Tx, req SetTeamMemberRequest, sensitivity string, dest Destination, caller string) (string, error) {
	return s.bindSpecialRoleTx(ctx, tx, documentarianSpec(), req, sensitivity, dest, caller)
}

func (s *Store) retireDocumentarianTx(ctx context.Context, tx pgx.Tx, repo, campaign, root string, expected int64) error {
	return s.retireSpecialRoleTx(ctx, tx, documentarianSpec(), repo, campaign, root, expected)
}

func touchDocumentarianCampaignTx(ctx context.Context, tx pgx.Tx, repo, campaign string) error {
	return touchSpecialRoleCampaignTx(ctx, tx, repo, campaign)
}

// Ordinary sessions retain the normal publisher contract. The editor can answer
// requests through Cairn's existing exact, single-consumption reply reservation.
func authorizeDocumentarianPublicationTx(ctx context.Context, tx pgx.Tx, repo, caller, exec string, closure *validatedClosure) error {
	var boundExec string
	err := tx.QueryRow(ctx, `SELECT holder_execution_id::text FROM cairn.campaign_role_binding b
        JOIN cairn.agent_team_campaign c USING(repo,campaign)
        WHERE b.repo=$1 AND b.role_name='documentarian' AND b.binding_active AND c.active AND b.holder_principal=$2`, repo, caller).Scan(&boundExec)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if exec != boundExec {
		return failure("STALE_SESSION", "documentarian execution changed; rebind the current session")
	}
	if closure == nil {
		return failure("AUTHORITY_DENIED", "a documentarian may publish only a causal reply to an outstanding request")
	}
	return nil
}
