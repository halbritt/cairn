package core

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
)

// LandingProducer is the one principal whose landing notices are recorded
// (CAIRN-918, owner decision 2): the landing tool's own event profile
// "git-land". A reply that says "landed" stays a reply; no other caller can
// make an entry of type landed.
const LandingProducer = "agent/git-land"

// LandingNoticeRequest is what the landing tool reports after a push to trunk
// that succeeded: the project (the repository's name), the commit that trunk
// now holds, its first line, and the session that ran the tool, when known.
type LandingNoticeRequest struct {
	Campaign        string `json:"campaign,omitempty"`
	RequestID       string `json:"request_id"`
	Repo            string `json:"repo,omitempty"`
	Project         string `json:"project"`
	Commit          string `json:"commit"`
	Subject         string `json:"subject"`
	Harness         string `json:"harness,omitempty"`
	NativeSessionID string `json:"native_session_id,omitempty"`
}

// LandingNotice reports the stored notice. Recorded is false when the project
// and commit already had a notice: a repeated push adds nothing.
type LandingNotice struct {
	Attribution string    `json:"attribution,omitempty"`
	Project     string    `json:"project"`
	Commit      string    `json:"commit"`
	LandedAt    time.Time `json:"landed_at"`
	Recorded    bool      `json:"recorded"`
}

var (
	landingProject = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	landingCommit  = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	landingHarness = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
)

func (r LandingNoticeRequest) validate() error {
	bad := func(message string) error { return failure("INVALID_REQUEST", message) }
	if err := validID(r.RequestID); err != nil {
		return bad("request_id must be a UUID")
	}
	if r.Campaign != "" && !workstreamNamePattern.MatchString(r.Campaign) {
		return bad("invalid landing campaign")
	}
	if !landingProject.MatchString(r.Project) {
		return bad("project must be a repository name")
	}
	if !landingCommit.MatchString(r.Commit) {
		return bad("commit must be a full lowercase hexadecimal object name")
	}
	if len(r.Subject) > 512 {
		return bad("subject must be at most 512 bytes")
	}
	for _, c := range r.Subject {
		if c < 32 || c == 127 {
			return bad("subject must be one line without control characters")
		}
	}
	if (r.Harness == "") != (r.NativeSessionID == "") {
		return bad("harness and native_session_id go together")
	}
	if r.Harness != "" && (!landingHarness.MatchString(r.Harness) || !validTelemetryString(r.NativeSessionID, 256)) {
		return bad("harness or native_session_id is not valid")
	}
	for _, c := range r.NativeSessionID {
		if c == ' ' || c == '\t' {
			return bad("native_session_id must not contain spaces")
		}
	}
	return nil
}

// RecordLandingNotice stores one project landing. A verified campaign association
// adds a digest entry for the enrolled editor in the same transaction.
func (s *Store) RecordLandingNotice(ctx context.Context, req LandingNoticeRequest) (LandingNotice, error) {
	if req.Repo == "" {
		req.Repo = s.channel.Repo
	}
	if err := req.validate(); err != nil {
		return LandingNotice{}, err
	}
	if err := s.checkRepo(req.Repo); err != nil {
		return LandingNotice{}, err
	}
	if s.channel.Principal != LandingProducer {
		return LandingNotice{}, failure("AUTHORITY_DENIED", "only the landing tool's profile records landing notices")
	}
	return mutate(ctx, s, "landing-notice", req.RequestID, req, func(tx pgx.Tx) (LandingNotice, error) {
		out := LandingNotice{Project: req.Project, Commit: req.Commit}
		if req.Campaign != "" {
			// Enrollment seeds existing landings under the collection lock. Order
			// this insert against that snapshot and membership changes so the
			// landing appears once whichever transaction commits first.
			if err := lock(ctx, tx, "agent-events:"+req.Repo); err != nil {
				return out, err
			}
		}
		err := tx.QueryRow(ctx, `INSERT INTO cairn.landing_notice(repo,project,commit_sha,subject,harness,native_session_id,publisher,request_id)
			VALUES($1,$2,$3,$4,NULLIF($5,''),NULLIF($6,''),$7,$8)
			ON CONFLICT (repo,project,commit_sha) DO NOTHING RETURNING landed_at`,
			req.Repo, req.Project, req.Commit, req.Subject, req.Harness, req.NativeSessionID, s.channel.Principal, req.RequestID).Scan(&out.LandedAt)
		if err == nil {
			out.Recorded = true
			if req.Campaign != "" {
				out.Attribution, err = attributeDocumentarianLandingTx(ctx, tx, req)
			}
			return out, err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return out, err
		}
		err = tx.QueryRow(ctx, `SELECT n.landed_at,CASE WHEN $4='' THEN '' WHEN l.campaign IS NULL THEN 'unattributed' WHEN l.campaign=$4 THEN 'attributed' ELSE 'other_campaign' END
 FROM cairn.landing_notice n LEFT JOIN cairn.documentarian_landing l USING(repo,project,commit_sha)
 WHERE n.repo=$1 AND n.project=$2 AND n.commit_sha=$3`, req.Repo, req.Project, req.Commit, req.Campaign).Scan(&out.LandedAt, &out.Attribution)
		return out, err
	})
}
