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
	var latest DocumentarianFailure
	err = tx.QueryRow(ctx, `WITH deliveries AS (
	SELECT d.delivery_id,d.state,d.code,d.completed_at FROM cairn.agent_event e JOIN cairn.agent_delivery d USING(event_id)
	WHERE e.repo=$1 AND e.routing_info->>'role_address'=$2 AND (e.sensitivity='shareable' OR $3))
	SELECT code,at FROM (
	SELECT CASE WHEN code IN ('source_unavailable','unsupported_kind','processing_failed','admission_expired','task_deadline','notice_expired') THEN code ELSE 'delivery_failed' END AS code,completed_at AS at,0 AS priority
	FROM deliveries WHERE state='failed' OR (state='ignored' AND code IN ('admission_expired','task_deadline','notice_expired'))
	UNION ALL SELECT 'provider_'|| (w.provider_failure->>'kind'), w.provider_failure_at,1 FROM deliveries d JOIN cairn.agent_wake_attempt w USING(delivery_id)
	WHERE w.provider_failure->>'kind' IN ('quota','rate_limit','billing')
	UNION ALL SELECT 'provider_'||f.kind,f.observed_at,2 FROM cairn.documentarian_provider_failure f
	WHERE f.repo=$1 AND f.campaign=$4 AND (f.sensitivity='shareable' OR $3)
	) failures WHERE at IS NOT NULL ORDER BY at DESC,priority DESC LIMIT 1`, repo, "role/"+req.Campaign+"/documentarian", dest.AllowLocal, req.Campaign).Scan(&latest.Code, &latest.At)
	if err == nil {
		result.LatestFailure = &latest
	} else if !errors.Is(err, pgx.ErrNoRows) {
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
	if result.Active && s.session != nil {
		// Cumulative bytes are enforced on formatted delivery by the lifecycle
		// adapter. Do not hide a short norm behind a much larger one.
		rows, err := tx.Query(ctx, `SELECT d.record_id::text,d.version,d.doc_key,d.body,d.evidence FROM cairn.documentarian_visible_document d
 JOIN cairn.agent_team_member m ON m.repo=d.repo AND m.campaign=$2 AND m.member=$5 AND m.active
 JOIN cairn.agent_session x ON 'agent/'||x.agent_id::text=m.member AND x.execution_id=$6 AND x.repo=d.repo
 WHERE d.repo=$1 AND d.doc_key<>$3 AND d.sensitivity=$4 AND octet_length(d.body)<=3000
 AND (d.campaign=$2 OR (d.campaign IS NULL AND d.hydrate IS NOT NULL AND split_part(d.doc_key,'/',2)=x.metadata->>'project'))
 AND NOT coalesce((d.hydrate->>'disabled')::boolean,false)
 AND (d.hydrate->'projects' IS NULL OR (d.hydrate->'projects') ? (x.metadata->>'project'))
 AND (d.hydrate->'roles' IS NULL OR (d.hydrate->'roles') ? m.role OR (d.hydrate->'roles') ? coalesce(m.role_label,''))
 AND (d.hydrate->'harnesses' IS NULL OR (d.hydrate->'harnesses') ? (x.metadata->>'harness'))
 ORDER BY d.as_of DESC,d.doc_key LIMIT 8`, repo, req.Campaign, prefix+"brief", a.sensitivity, s.channel.Principal, s.session.Ref.ExecutionID)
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
