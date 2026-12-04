package core

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
)

// IssueScope is selected by the operator for one exact request. A change of
// target or postcondition needs a separate decision, even for the same artifact.
type IssueScope struct {
	Objective            string   `json:"objective"`
	Artifact             string   `json:"artifact"`
	ArtifactRevision     string   `json:"artifact_revision"`
	Operation            string   `json:"operation"`
	Condition            string   `json:"condition"`
	Verifier             string   `json:"verifier"`
	AdditionalConditions []string `json:"additional_conditions,omitempty"`
}

type BindIssueRequest struct {
	Repo       string `json:"repo"`
	RequestID  string `json:"request_id"`
	DeliveryID string `json:"delivery_id"`
	IssueScope
}

type LinkIssueRequest struct {
	Repo             string `json:"repo"`
	RequestID        string `json:"request_id"`
	DeliveryID       string `json:"delivery_id"`
	ExpectedRevision int64  `json:"expected_revision"`
	EventID          string `json:"event_id"`
	Reason           string `json:"reason"`
	Unlink           bool   `json:"unlink,omitempty"`
}

type IssueReference struct {
	IssueID  string `json:"issue_id"`
	Revision int64  `json:"revision"`
}

func issueText(s string) bool {
	return len(s) > 0 && len(s) <= 256 && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}

// A mutable branch, tag, path or free-form label cannot identify a checked
// object. A manifest in the immutable request payload may instead be named
// by that exact store-owned record version.
var issueObjectDigest = regexp.MustCompile(`^(git:([0-9a-f]{40}|[0-9a-f]{64})|sha256:[0-9a-f]{64})$`)

// Only explicit direct, shareable events enter this projection. Topic/board
// deliveries and private source records have different inspection contracts.
const issueSourceJoins = ` JOIN cairn.record_version v ON (v.record_id,v.version,v.repo)=(e.record_id,e.version,e.repo)
 JOIN cairn.memory_record m ON m.record_id=v.record_id
 JOIN cairn.record_version latest ON latest.record_id=m.record_id AND latest.version=m.current_version `
const issueSourceAvailable = `m.lifecycle='active' AND m.sensitivity='shareable' AND v.payload_deleted_by IS NULL AND e.sensitivity='shareable'
 AND latest.repo=e.repo
 AND NOT EXISTS (SELECT 1 FROM cairn.documentarian_unavailable_revision withheld WHERE (withheld.record_id,withheld.version)=(v.record_id,v.version))`
const issueAnchor = ` FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) ` + issueSourceJoins +
	` WHERE d.delivery_id=$1 AND e.repo=$2 AND d.consumer=$3 AND e.destination_type='agent' AND e.destination_name=d.consumer AND e.kind='request' AND ` + issueSourceAvailable

func (s *Store) BindIssue(ctx context.Context, req BindIssueRequest) (IssueReference, error) {
	var zero IssueReference
	base := SwarmActionRequest{Repo: req.Repo, RequestID: req.RequestID}
	if err := s.normalizeSwarmAction(&base); err != nil {
		return zero, err
	}
	req.Repo = base.Repo
	if validID(req.DeliveryID) != nil || !issueText(req.Objective) || !issueText(req.Artifact) || !issueText(req.ArtifactRevision) || !issueText(req.Condition) || !issueText(req.Operation) || !issueText(req.Verifier) {
		return zero, failure("INVALID_REQUEST", "issue needs an exact request, objective, versioned artifact, operation, postcondition and independent verifier")
	}
	if len(req.AdditionalConditions) > 7 {
		return zero, failure("INVALID_REQUEST", "at most eight postconditions are supported")
	}
	conditions := map[string]bool{req.Condition: true}
	for _, c := range req.AdditionalConditions {
		if !issueText(c) || conditions[c] {
			return zero, failure("INVALID_REQUEST", "postconditions must be distinct and nonempty")
		}
		conditions[c] = true
	}
	return mutate(ctx, s, "issue-evidence-bind", req.RequestID, req, func(tx pgx.Tx) (IssueReference, error) {
		var executor string
		var manifest RecordVersionRef
		openAnchor := "SELECT e.publisher,e.record_id::text,e.version" + issueAnchor +
			` AND m.current_version=e.version AND NOT ` + fmt.Sprintf(swarmRequestClosedSQL, "clock_timestamp()") +
			` AND NOT EXISTS(SELECT 1 FROM cairn.agent_event reply WHERE reply.causation_id=e.event_id AND reply.repo=e.repo AND reply.publisher=d.consumer AND reply.kind IN ('response','failure')) FOR UPDATE OF d`
		err := tx.QueryRow(ctx, openAnchor, req.DeliveryID, req.Repo, s.channel.Principal).Scan(&executor, &manifest.RecordID, &manifest.Version)
		if errors.Is(err, pgx.ErrNoRows) {
			return zero, swarmDeliveryNotFound()
		}
		if err != nil {
			return zero, err
		}
		if !issueObjectDigest.MatchString(req.ArtifactRevision) && req.ArtifactRevision != fmt.Sprintf("record:%s@%d", manifest.RecordID, manifest.Version) {
			return zero, failure("INVALID_REQUEST", "artifact_revision must identify a content digest or the exact request manifest record version")
		}
		if req.Verifier == executor || req.Verifier == s.channel.Principal {
			return zero, failure("INVALID_REQUEST", "verifier must be independent of executor and decision owner")
		}
		// Verify the declared verifier has a registered session or an attributable
		// publication in this collection. Input text never authenticates a report.
		var known bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cairn.agent_session WHERE repo=$1 AND 'agent/'||agent_id::text=$2)
 OR EXISTS(SELECT 1 FROM cairn.agent_event WHERE repo=$1 AND publisher=$2)`, req.Repo, req.Verifier).Scan(&known)
		if err != nil {
			return zero, err
		}
		if !known {
			return zero, failure("INVALID_REQUEST", "unknown verifier in this collection")
		}
		res, err := tx.Exec(ctx, `INSERT INTO cairn.issue_evidence(issue_id,delivery_id,repo,objective,artifact,artifact_revision,operation,postcondition,verifier,additional_conditions)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,coalesce($10::text[],'{}')) ON CONFLICT(delivery_id) DO NOTHING`, req.RequestID, req.DeliveryID, req.Repo, req.Objective, req.Artifact, req.ArtifactRevision, req.Operation, req.Condition, req.Verifier, req.AdditionalConditions)
		if err != nil {
			return zero, err
		}
		if res.RowsAffected() != 1 {
			return zero, failure("VERSION_CONFLICT", "request already has an issue")
		}
		return IssueReference{req.RequestID, 1}, nil
	})
}

func (s *Store) LinkIssue(ctx context.Context, req LinkIssueRequest) (IssueReference, error) {
	var zero IssueReference
	base := SwarmActionRequest{Repo: req.Repo, RequestID: req.RequestID}
	if err := s.normalizeSwarmAction(&base); err != nil {
		return zero, err
	}
	req.Repo = base.Repo
	if validID(req.EventID) != nil || validID(req.DeliveryID) != nil || !issueText(req.Reason) || req.ExpectedRevision < 1 {
		return zero, failure("INVALID_REQUEST", "link requires a source event, reason and current association revision")
	}
	return mutate(ctx, s, "issue-evidence-link", req.RequestID, req, func(tx pgx.Tx) (IssueReference, error) {
		var id, anchor string
		err := tx.QueryRow(ctx, `SELECT i.issue_id::text,e.event_id::text FROM cairn.issue_evidence i JOIN cairn.agent_delivery d USING(delivery_id) JOIN cairn.agent_event e USING(event_id)
 WHERE i.delivery_id=$1 AND i.repo=$2 AND i.owner=$3 AND d.consumer=i.owner FOR UPDATE OF i`, req.DeliveryID, req.Repo, s.channel.Principal).Scan(&id, &anchor)
		if errors.Is(err, pgx.ErrNoRows) {
			return zero, swarmDeliveryNotFound()
		}
		if err != nil {
			return zero, err
		}
		if anchor == req.EventID {
			return zero, failure("INVALID_REQUEST", "request is already the issue anchor")
		}
		var rev int64
		var linked bool
		err = tx.QueryRow(ctx, `SELECT coalesce(max(revision),1),coalesce((SELECT linked FROM cairn.issue_evidence_link WHERE issue_id=$1 AND event_id=$2 ORDER BY revision DESC LIMIT 1),false)
 FROM cairn.issue_evidence_link WHERE issue_id=$1`, id, req.EventID).Scan(&rev, &linked)
		if err != nil {
			return zero, err
		}
		if req.ExpectedRevision != rev || linked != req.Unlink {
			return zero, failure("VERSION_CONFLICT", "read the current issue association")
		}
		if !req.Unlink {
			var duplicate, visible bool
			err = tx.QueryRow(ctx, `WITH links AS (SELECT DISTINCT ON (event_id) event_id,linked FROM cairn.issue_evidence_link WHERE issue_id=$4 ORDER BY event_id,revision DESC)
 SELECT EXISTS(SELECT 1 FROM links l JOIN cairn.agent_event p USING(event_id) JOIN cairn.agent_event n ON (n.record_id,n.version)=(p.record_id,p.version) WHERE l.linked AND n.event_id=$1),EXISTS(SELECT 1 FROM cairn.agent_event e `+issueSourceJoins+`
 WHERE e.event_id=$1 AND e.repo=$2 AND e.destination_type='agent' AND e.destination_name=$3 AND e.kind='notice'
 AND EXISTS(SELECT 1 FROM cairn.agent_delivery d WHERE d.event_id=e.event_id AND d.consumer=$3) AND `+issueSourceAvailable+`)`, req.EventID, req.Repo, s.channel.Principal, id).Scan(&duplicate, &visible)
			if err != nil {
				return zero, err
			}
			if !visible {
				return zero, swarmDeliveryNotFound()
			}
			if duplicate {
				return zero, failure("VERSION_CONFLICT", "this exact source version is already linked")
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO cairn.issue_evidence_link(issue_id,revision,event_id,linked,reason) VALUES($1,$2,$3,$4,$5)`, id, rev+1, req.EventID, !req.Unlink, req.Reason)
		return IssueReference{id, rev + 1}, err
	})
}

type IssueMember struct {
	EventID         string           `json:"event_id"`
	Record          RecordVersionRef `json:"record"`
	Producer        string           `json:"producer"`
	RecordedAt      time.Time        `json:"recorded_at"`
	SourceWrittenAt time.Time        `json:"source_written_at"`
	SupersededAt    *time.Time       `json:"superseded_at,omitempty"`
	Reason          string           `json:"reason"`
	Current         bool             `json:"current"`
	Qualification   string           `json:"qualification"`
	IssueReport
}

type IssueReport struct {
	Schema           string     `json:"schema,omitempty"`
	Kind             string     `json:"kind"`
	Artifact         string     `json:"artifact,omitempty"`
	ArtifactRevision string     `json:"artifact_revision,omitempty"`
	Condition        string     `json:"condition,omitempty"`
	Operation        string     `json:"operation,omitempty"`
	ObservedAt       *time.Time `json:"observed_at,omitempty"`
	Method           string     `json:"method,omitempty"`
	Result           string     `json:"result,omitempty"`
	After            string     `json:"after,omitempty"`
}

type IssueCustody struct {
	DeliveryID string `json:"delivery_id"`
	Recipient  string `json:"recipient"`
	State      string `json:"state"`
}
type IssueConflict struct {
	ClaimEvent string `json:"claim_event_id"`
	CheckEvent string `json:"check_event_id"`
}

type IssueEvidence struct {
	Coverage string         `json:"coverage"`
	Conflict *IssueConflict `json:"conflict,omitempty"`

	IssueReference
	IssueScope
	Key         string        `json:"key"`
	Executor    string        `json:"executor"`
	State       string        `json:"state"`
	Generation  int64         `json:"generation"`
	ReadAt      time.Time     `json:"read_at"`
	Request     IssueMember   `json:"request"`
	Instruction *IssueMember  `json:"instruction,omitempty"`
	Custody     *IssueCustody `json:"custody,omitempty"`
	Members     []IssueMember `json:"members"`
}

// IssueSelection ties the existing scoped reply to the reviewed operation.
// A reply without selection remains ordinary correspondence.
type IssueSelection struct {
	IssueID  string `json:"issue_id"`
	Revision int64  `json:"revision"`
}

func (s *Store) bindIssueInstruction(ctx context.Context, tx pgx.Tx, req SwarmReplyRequest, eventID string) error {
	if req.Issue == nil {
		return nil
	}
	if validID(req.Issue.IssueID) != nil || req.Issue.Revision < 1 {
		return failure("INVALID_REQUEST", "invalid issue selection")
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT issue_id::text FROM cairn.issue_evidence WHERE issue_id=$1 AND delivery_id=$2 AND owner=$3 AND repo=$4 FOR UPDATE`, req.Issue.IssueID, req.DeliveryID, s.channel.Principal, req.Repo).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return swarmDeliveryNotFound()
	}
	if err != nil {
		return err
	}
	var rev int64
	err = tx.QueryRow(ctx, `SELECT coalesce(max(revision),1) FROM cairn.issue_evidence_link WHERE issue_id=$1`, id).Scan(&rev)
	if err != nil {
		return err
	}
	if rev != req.Issue.Revision {
		return failure("VERSION_CONFLICT", "issue evidence changed; review the current issue")
	}
	// Lock the records used by the preview through commit. A retracted or
	// superseded premise must be reviewed before attaching an instruction.
	rows, err := tx.Query(ctx, `WITH links AS (SELECT DISTINCT ON (event_id) event_id,linked FROM cairn.issue_evidence_link WHERE issue_id=$1 ORDER BY event_id,revision DESC)
 SELECT `+issueSourceAvailable+` AND m.current_version=e.version AND d.superseded_by IS NULL FROM cairn.agent_event e `+issueSourceJoins+`
 JOIN cairn.agent_delivery d ON d.event_id=e.event_id AND d.consumer=$3
 WHERE e.event_id IN (SELECT event_id FROM links WHERE linked UNION ALL SELECT event_id FROM cairn.agent_delivery WHERE delivery_id=$2)
 ORDER BY m.record_id FOR SHARE OF m,v,d`, id, req.DeliveryID, s.channel.Principal)
	if err != nil {
		return err
	}
	valid := true
	for rows.Next() {
		var ok bool
		if err = rows.Scan(&ok); err != nil {
			rows.Close()
			return err
		}
		valid = valid && ok
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if !valid {
		return failure("VERSION_CONFLICT", "a selected source is superseded or unavailable")
	}
	_, err = tx.Exec(ctx, "INSERT INTO cairn.issue_evidence_instruction(issue_id,source_revision,event_id) VALUES($1,$2,$3)", id, rev, eventID)
	return err
}

// IssueAssociationRevision returns only the journal head to the local
// operator. A masked browser page deliberately omits this position.
func (s *Store) IssueAssociationRevision(ctx context.Context, repo, delivery string) (IssueReference, error) {
	var ref IssueReference
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return ref, err
	}
	if validID(delivery) != nil {
		return ref, swarmDeliveryNotFound()
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return ref, err
	}
	defer tx.Rollback(context.Background())
	err = tx.QueryRow(ctx, `SELECT i.issue_id::text,coalesce((SELECT max(l.revision) FROM cairn.issue_evidence_link l WHERE l.issue_id=i.issue_id),1)
 FROM cairn.issue_evidence i WHERE i.delivery_id=$1 AND i.repo=$2 AND i.owner=$3 AND EXISTS(SELECT 1`+issueAnchor+`)`, delivery, repo, s.channel.Principal).Scan(&ref.IssueID, &ref.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return IssueReference{}, swarmDeliveryNotFound()
	}
	if err != nil {
		return IssueReference{}, err
	}
	return ref, tx.Commit(ctx)
}
