package main

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/halbritt/cairn/core"
)

type lineScope struct {
	kind, name, role string
	generation       int64
	lead             core.LineMember
	messages         map[string]bool
	evidence         map[string]core.RecordVersionRef
}

func lineEvidenceTarget(ref core.RecordVersionRef) string {
	return ref.RecordID + "@" + strconv.Itoa(ref.Version)
}

func (s *swarmServer) writeMessageBody(ctx context.Context, w http.ResponseWriter, body string, recipients []core.LineRecipient) {
	out := map[string]any{}
	if recipients != nil {
		out["recipients"] = recipients
	}
	if !s.needSafeBody(ctx, body) {
		out["withheld"] = true
	} else {
		b, _, extra := core.TruncateCleanUTF8(body, 16<<10)
		out["body"], out["truncated"] = b, extra > 0
	}
	writeSwarmJSON(w, http.StatusOK, out)
}

func (s *swarmServer) lineHTTPAction(w http.ResponseWriter, r *http.Request, session string) {
	read := r.URL.Path == "/api/swarm/line/message"
	method := http.MethodPost
	if read {
		method = http.MethodGet
	}
	if r.Method != method {
		swarmMethod(w, method)
		return
	}
	id := r.URL.Query().Get("id")
	lock := func() (*lineScope, func(), bool) {
		v, release, ok := s.lockDetail(session, id, "line:"+id, r.Header.Get("X-Line-Stream"), r.Header.Get("X-Line-Cursor"), read)
		if !ok {
			return nil, nil, false
		}
		if v.line == nil {
			release()
			return nil, nil, false
		}
		return v.line, release, true
	}
	stale := func() { swarmRefuse(w, http.StatusConflict, "VERSION_CONFLICT", "Read a fresh Line snapshot.") }
	sc, release, ok := lock()
	if !ok {
		stale()
		return
	}
	release()
	if read {
		target := r.URL.Query().Get("target")
		ref, evidence := sc.evidence[target]
		if !evidence && !sc.messages[target] {
			http.NotFound(w, r)
			return
		}
		var d core.LineMessageDetail
		var err error
		if evidence {
			d.Body, err = s.store.ReadLineDeliverableEvidence(r.Context(), s.collection, sc.name, sc.generation, ref)
		} else {
			d, err = s.store.ReadLineMessage(r.Context(), s.collection, sc.kind, sc.name, sc.generation, target)
		}
		if err != nil {
			writeNeedError(w, err)
			return
		}
		current, unlock, ok := lock()
		if !ok {
			stale()
			return
		}
		stillShown := current.generation == sc.generation && current.messages[target]
		if evidence {
			stillShown = current.generation == sc.generation && current.evidence[target] == ref
		}
		unlock()
		if !stillShown {
			stale()
			return
		}
		s.writeMessageBody(r.Context(), w, d.Body, d.Recipients)
		return
	}
	if sc.kind != "campaign" || sc.role == "" || !sc.lead.Online {
		swarmRefuse(w, http.StatusForbidden, "AUTHORITY_DENIED", "The campaign has no online lead.")
		return
	}
	var req struct {
		RequestID string `json:"request_id"`
		Kind      string `json:"kind"`
		Action    string `json:"action"`
		Summary   string `json:"summary"`
		Body      string `json:"body"`
	}
	if !decodeSwarmBody(w, r, &req) {
		return
	}
	ctx := core.WithCommitGate(r.Context(), func() (func(), error) {
		check, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		err := s.store.CheckLineLead(check, s.collection, sc.name, sc.role, sc.lead.Principal, sc.lead.Execution, sc.generation)
		cancel()
		if err != nil {
			return nil, err
		}
		cur, unlock, ok := lock()
		if !ok {
			return nil, &core.Error{Code: "VERSION_CONFLICT", Message: "Line changed"}
		}
		if sc.generation != cur.generation || sc.role != cur.role || !cur.lead.Online || sc.lead.Principal != cur.lead.Principal || sc.lead.Execution != cur.lead.Execution {
			unlock()
			return nil, &core.Error{Code: "VERSION_CONFLICT", Message: "The lead changed."}
		}
		return unlock, nil
	})
	_, err := s.store.SendSwarmEvent(ctx, core.SwarmSendRequest{SwarmActionRequest: core.SwarmActionRequest{Repo: s.collection, Campaign: sc.name, RequestID: req.RequestID}, To: sc.role, Kind: req.Kind, Action: req.Action, Summary: req.Summary, Body: req.Body})
	if err != nil {
		if core.Code(err) == "VERSION_CONFLICT" {
			stale()
			return
		}
		writeNeedError(w, err)
		return
	}
	writeSwarmJSON(w, http.StatusOK, map[string]string{"outcome": "sent"})
}
