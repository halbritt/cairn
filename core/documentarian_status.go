package core

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"strings"
)

// The authenticated session is checked on entry to every store transaction.
// Membership and binding are checked again here while ordered against transfer.
type editorialAccess struct {
	repo, campaign, sensitivity, root, holder, execution string
	active, member, online                               bool
	revision                                             int64
}

func (s *Store) editorialScope(repo, campaign string, dest Destination) (string, error) {
	if err := validEventDestination(dest); err != nil {
		return "", err
	}
	if s.session != nil && s.session.Destination != dest {
		return "", failure("DESTINATION_PROHIBITED", "session destination differs")
	}
	if campaign != "" && !workstreamNamePattern.MatchString(campaign) {
		return "", failure("INVALID_REQUEST", "invalid campaign")
	}
	return s.eventScope(repo, "")
}

func (s *Store) editorialAccessTx(ctx context.Context, tx pgx.Tx, repo, campaign string, dest Destination) (editorialAccess, error) {
	a := editorialAccess{repo: repo, campaign: campaign}
	err := tx.QueryRow(ctx, `SELECT c.sensitivity,c.root_agent,c.active,EXISTS(SELECT FROM cairn.agent_team_member m WHERE (m.repo,m.campaign)=(c.repo,c.campaign) AND m.member=$3 AND m.active)
 FROM cairn.agent_team_campaign c WHERE c.repo=$1 AND c.campaign=$2 AND (c.sensitivity='shareable' OR $4) FOR SHARE OF c`, repo, campaign, s.channel.Principal, dest.AllowLocal).Scan(&a.sensitivity, &a.root, &a.active, &a.member)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, failure("NOT_FOUND", "campaign not found")
	}
	if err != nil {
		return a, err
	}
	if !s.channel.Operator && (s.session == nil || !a.member && a.root != s.channel.Principal) {
		return a, failure("AUTHORITY_DENIED", "campaign session required")
	}
	err = tx.QueryRow(ctx, `SELECT b.holder_principal,CASE WHEN $3 OR EXISTS(SELECT FROM cairn.agent_session p WHERE p.repo=b.repo AND 'agent/'||p.agent_id::text=b.holder_principal AND p.execution_id=b.holder_execution_id AND p.visibility='hosted') THEN b.holder_execution_id::text ELSE '' END,b.revision,EXISTS(SELECT FROM cairn.agent_session x JOIN cairn.retrieval_generation g ON g.singleton AND g.generation=x.database_generation WHERE 'agent/'||x.agent_id::text=b.holder_principal AND x.execution_id=b.holder_execution_id AND (x.visibility='hosted' OR $3) AND NOT x.stopped AND x.expires_at>clock_timestamp())
 FROM cairn.campaign_role_binding b WHERE b.repo=$1 AND b.campaign=$2 AND b.role_name='documentarian' AND b.binding_active FOR SHARE OF b`, repo, campaign, dest.AllowLocal).Scan(&a.holder, &a.execution, &a.revision, &a.online)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, nil
	}
	return a, err
}

func (s *Store) requireEditor(a editorialAccess) error {
	if !a.active || a.holder == "" || s.session == nil || s.channel.Principal != a.holder || s.session.Ref.ExecutionID != a.execution {
		return failure("AUTHORITY_DENIED", "active documentarian execution required")
	}
	return nil
}

func readDocumentarianBriefTx(ctx context.Context, tx pgx.Tx, repo, campaign string, allowLocal bool) (*DocumentarianBrief, error) {
	var b DocumentarianBrief
	err := tx.QueryRow(ctx, `SELECT record_id::text,version,headline,body,writer,as_of,evidence FROM cairn.documentarian_current_brief WHERE repo=$1 AND campaign=$2 AND (sensitivity='shareable' OR $3)`, repo, campaign, allowLocal).Scan(&b.RecordID, &b.Version, &b.Headline, &b.Body, &b.Writer, &b.AsOf, &b.Evidence)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (s *Store) GetDocumentarianStatus(ctx context.Context, req DocumentarianStatusRequest, dest Destination) (DocumentarianStatus, error) {
	var result DocumentarianStatus
	repo, err := s.editorialScope(req.Repo, req.Campaign, dest)
	if err != nil {
		return result, err
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	if req.Campaign == "" {
		if s.session == nil {
			return result, failure("INVALID_REQUEST", "implicit campaign requires a bound session")
		}
		err = tx.QueryRow(ctx, `SELECT m.campaign FROM cairn.agent_team_member m JOIN cairn.agent_team_campaign c USING(repo,campaign)
 JOIN cairn.campaign_role_binding b USING(repo,campaign)
 WHERE m.repo=$1 AND m.member=$2 AND m.active AND c.active AND (c.sensitivity='shareable' OR $3)
 AND b.role_name='documentarian' AND b.binding_active`, repo, s.channel.Principal, dest.AllowLocal).Scan(&req.Campaign)
		if errors.Is(err, pgx.ErrNoRows) {
			return result, nil
		}
		if err != nil {
			return result, err
		}
	}
	a, err := s.editorialAccessTx(ctx, tx, repo, req.Campaign, dest)
	if err != nil {
		return result, err
	}
	result.Campaign = a.campaign
	result.Active = a.active && a.holder != ""
	result.Holder = a.holder
	result.HolderExecutionID = a.execution
	result.BindingRevision = a.revision
	result.Online = a.online
	result.Brief, err = readDocumentarianBriefTx(ctx, tx, repo, req.Campaign, dest.AllowLocal)
	if err != nil {
		return result, err
	}
	err = tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE reviewed_at IS NULL),min(created_at) FILTER (WHERE reviewed_at IS NULL),max(created_at) FILTER (WHERE reviewed_at IS NULL),max(reviewed_at) FROM cairn.documentarian_change WHERE repo=$1 AND campaign=$2`, repo, req.Campaign).Scan(&result.Pending, &result.OldestPending, &result.LatestPending, &result.LastReviewed)
	if err != nil {
		return result, err
	}
	if len(req.Evidence) > 32 {
		return result, failure("INVALID_REQUEST", "at most 32 exact evidence requests")
	}
	if len(req.Evidence) > 0 {
		rows, err := tx.Query(ctx, documentarianChangesSQL+`AND id=ANY($4) ORDER BY id`, repo, req.Campaign, a.sensitivity == "local", req.Evidence)
		if err != nil {
			return result, err
		}
		result.Evidence, err = pgx.CollectRows(rows, scanEditorialChange)
		if err != nil {
			return result, err
		}
	}
	prefix := "campaigns/" + req.Campaign + "/"
	if req.Topic != "" {
		if !editorialTopicAllowed(req.Topic, req.Campaign) {
			return result, failure("INVALID_REQUEST", "invalid topic key for campaign")
		}
		var topic DocumentarianTopic
		err = tx.QueryRow(ctx, `SELECT record_id::text,version,doc_key,body,evidence FROM cairn.documentarian_visible_document WHERE repo=$1 AND doc_key=$2 AND sensitivity=$3`, repo, req.Topic, a.sensitivity).Scan(&topic.RecordID, &topic.Version, &topic.Key, &topic.Body, &topic.Evidence)
		if err == nil {
			result.Topic = &topic
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return result, err
		}
	}
	if result.Active {
		// Cumulative bytes are enforced on formatted delivery by the lifecycle
		// adapter. Do not hide a short norm behind a much larger one.
		rows, err := tx.Query(ctx, `SELECT record_id::text,version,doc_key,body,evidence FROM cairn.documentarian_visible_document
 WHERE repo=$1 AND campaign=$2 AND doc_key<>$3 AND sensitivity=$4 AND octet_length(body)<=3000 ORDER BY as_of DESC,doc_key LIMIT 8`, repo, req.Campaign, prefix+"brief", a.sensitivity)
		if err != nil {
			return result, err
		}
		result.Norms, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (DocumentarianTopic, error) {
			var t DocumentarianTopic
			err := r.Scan(&t.RecordID, &t.Version, &t.Key, &t.Body, &t.Evidence)
			return t, err
		})
		if err != nil {
			return result, err
		}
	}
	return result, tx.Commit(ctx)
}

func editorialTopicAllowed(key, campaign string) bool {
	if len(key) > 128 || !editorialKey.MatchString(key) || strings.Contains(key, "//") || strings.Contains(key, "..") || strings.HasSuffix(key, "/") {
		return false
	}
	return strings.HasPrefix(key, "projects/") || strings.HasPrefix(key, "campaigns/"+campaign+"/") && key != "campaigns/"+campaign+"/brief"
}
