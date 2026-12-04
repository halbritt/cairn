package main

import (
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/halbritt/cairn/core"
)

func swarmIssueMutation(ctx context.Context, store *core.Store, args []string, input io.Reader) (any, error) {
	if len(args) != 1 {
		return nil, invalid("issue association reads one JSON object from stdin")
	}
	if args[0] == "issue-revision" {
		var req struct {
			Repo       string `json:"repo"`
			DeliveryID string `json:"delivery_id"`
		}
		if err := decodeBounded(input, &req, 8192); err != nil {
			return nil, invalid("invalid issue selector")
		}
		return store.IssueAssociationRevision(ctx, req.Repo, req.DeliveryID)
	}
	if args[0] == "issue-bind" {
		var req core.BindIssueRequest
		if err := decodeBounded(input, &req, 8192); err != nil {
			return nil, invalid("invalid issue binding")
		}
		return store.BindIssue(ctx, req)
	}
	var req core.LinkIssueRequest
	if err := decodeBounded(input, &req, 8192); err != nil {
		return nil, invalid("invalid issue link")
	}
	return store.LinkIssue(ctx, req)
}

func (s *swarmServer) issueEvidenceHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		swarmMethod(w, http.MethodGet)
		return
	}
	if s.store == nil {
		swarmRefuse(w, 503, "UNAVAILABLE", "Store not readable.")
		return
	}
	ctx := r.Context()
	safe := func(v string) bool { return s.needSafeBody(ctx, v) }
	q := r.URL.Query()
	source := r.URL.Path == "/api/swarm/issue-evidence/source"
	if !source && !q.Has("key") {
		issues, err := s.store.IssueInventory(ctx, s.collection, safe)
		if err != nil {
			writeNeedError(w, err)
			return
		}
		writeSwarmJSON(w, 200, map[string]any{"issues": issues})
		return
	}
	id, ok := strings.CutPrefix(q.Get("key"), "sent:")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if source {
		body, err := s.store.IssueSource(ctx, s.collection, id, q.Get("event"), safe)
		if core.Code(err) == "NOT_FOUND" {
			writeSwarmJSON(w, 200, map[string]bool{"withheld": true})
			return
		}
		if err != nil {
			writeNeedError(w, err)
			return
		}
		s.writeMessageBody(ctx, w, body, nil)
		return
	}
	issue, err := s.store.ReadIssueEvidence(ctx, s.collection, id, safe)
	if err != nil {
		writeNeedError(w, err)
		return
	}
	writeSwarmJSON(w, 200, issue)
}
