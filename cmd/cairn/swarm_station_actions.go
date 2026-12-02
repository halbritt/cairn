package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/halbritt/cairn/core"
)

// Hold the selected projection and stream lease through commit admission.
// Both are immutable to the caller after the initial read.
func (s *swarmServer) lockStation(session, label, stream, cursor string, reading bool) (*stationScope, func(), bool) {
	v, release, ok := s.lockDetail(session, "station:"+label, "station:"+label, stream, cursor, reading)
	if !ok {
		return nil, nil, false
	}
	if v.station == nil {
		release()
		return nil, nil, false
	}
	return v.station, release, true
}

// The subscription key and the stream's public scope must both match.
func (s *swarmServer) lockDetail(session, key, scope, stream, cursor string, reading bool) (plantObservation, func(), bool) {
	s.linesMu.Lock()
	h := s.lines[key]
	if h != nil {
		h.mu.Lock()
	}
	s.linesMu.Unlock()
	if h == nil {
		return plantObservation{}, nil, false
	}
	s.plant.mu.Lock()
	release := func() { s.plant.mu.Unlock(); h.mu.Unlock() }
	l, ok := s.plant.leases[stream]
	v := h.current
	now := s.now()
	sameCursor := l.window != "" && l.window == h.window && l.revision == v.revision && cursor == h.window+"/"+strconv.FormatUint(v.revision, 10)
	census := s.plant.current
	healthy := v.store == "live" && census.store == "live" && census.projection != nil && (reading || census.projection.Invalid == "") && h.generation == s.plant.generation
	fresh := !v.db.IsZero() && !v.db.Before(l.started) && !now.Before(v.db) && now.Sub(v.db) <= 10*time.Second && now.Sub(l.seen) < 30*time.Second
	if !ok || !sameCursor || !healthy || !fresh || l.scope != scope || l.session != session || l.partial {
		release()
		return plantObservation{}, nil, false
	}
	return v, release, true
}

func (s *swarmServer) waitGuard(i core.StationIdentity, wait string) string {
	mac := hmac.New(sha256.New, s.tokenHash[:])
	fmt.Fprintf(mac, "%s/%s/%d/%s/%s", i.ID, i.Execution, i.Generation, i.Campaign, wait)
	return hex.EncodeToString(mac.Sum(nil))
}

func stationPreview(p core.SwarmCancelPreview, sc *stationScope) map[string]any {
	return cancelPreviewView(p, sc.identity.Label, sc.labels)
}

// cancelPreviewView is the preview of one delivery's cancellation as the page
// shows it: the recipient by its label, never a principal.
func cancelPreviewView(p core.SwarmCancelPreview, recipient string, labels map[string]string) map[string]any {
	label := func(principal string) string {
		if n := labels[principal]; n != "" {
			return n
		}
		return "Unknown recipient"
	}
	var siblings []string
	for _, d := range p.Siblings {
		siblings = append(siblings, label(d.Consumer)+" · "+d.Display+" · "+d.DeliveryID)
	}
	waits := func(w core.SwarmWaitLookup) string {
		if w.Status == "unavailable" {
			return "not known"
		}
		return strconv.Itoa(len(w.Waits))
	}
	out := map[string]any{"recipient": recipient, "target": p.Delivery.DeliveryID, "state": p.Delivery.Display, "siblings": siblings, "preview_token": p.PreviewToken, "available": p.Cancellable, "direct_waits": waits(p.DirectReplyWaits)}
	if p.Delivery.Held || p.Delivery.Display == "leased" || p.Delivery.Display == "held" {
		out["available"] = false
		out["refusal"] = "Held by " + recipient
	}
	if p.Refusal != nil {
		out["refusal"] = p.Refusal.Message
	}
	if g := p.Group; g != nil {
		out["group"] = g.State
		out["counted"] = g.RecipientReplyCounts
		out["responded"] = g.Responded
		out["expected"] = g.Expected
		out["closure_waits"] = waits(g.ClosureWaits)
	}
	return out
}

func (s *swarmServer) stationHTTPAction(w http.ResponseWriter, r *http.Request, session string) {
	q := r.URL.Query()
	label := q.Get("id")
	op := strings.TrimPrefix(r.URL.Path, "/api/swarm/station/action/")
	read := r.URL.Path == "/api/swarm/station/message"
	preview := op == "cancel-preview" || op == "cancel-request-preview"
	method := "POST"
	if read || preview {
		method = "GET"
	}
	if r.Method != method {
		swarmMethod(w, method)
		return
	}
	stream, cursor := r.Header.Get("X-Station-Stream"), r.Header.Get("X-Station-Cursor")
	sc, release, ok := s.lockStation(session, label, stream, cursor, read)
	stale := func() { swarmRefuse(w, 409, "VERSION_CONFLICT", "Read a fresh Station snapshot.") }
	if !ok {
		stale()
		return
	}
	release()
	// A Station in no campaign acts on its one session (owner decision 3);
	// the store checks that scope again under the collection lock. The
	// record of a session that left the census permits reading a visible
	// message and cancelling a pending request addressed to that session.
	i := sc.identity
	target := q.Get("target")
	if !read && sc.record != (op == "cancel-request" || op == "cancel-request-preview") {
		http.NotFound(w, r)
		return
	}
	if op == "cancel-request-preview" {
		consumer := sc.requests[target]
		if consumer == "" {
			http.NotFound(w, r)
			return
		}
		p, err := s.previewRequestCancel(r.Context(), s.collection, target, consumer)
		if err != nil {
			writeNeedError(w, err)
			return
		}
		writeSwarmJSON(w, 200, stationPreview(p, sc))
		return
	}
	if read {
		if !sc.messages[target] {
			http.NotFound(w, r)
			return
		}
		readMessage := s.store.ReadStationMessage
		if sc.record {
			readMessage = s.store.ReadHistoricalStationMessage
		}
		body, err := readMessage(r.Context(), s.collection, i, target)
		if err != nil {
			writeNeedError(w, err)
			return
		}
		current, unlock, valid := s.lockStation(session, label, stream, cursor, read)
		if !valid {
			stale()
			return
		}
		valid = current.record == sc.record && current.messages[target] && current.identity == i
		unlock()
		if !valid {
			stale()
			return
		}
		s.writeMessageBody(r.Context(), w, body, nil)
		return
	}
	if preview {
		if !sc.deliveries[target] {
			http.NotFound(w, r)
			return
		}
		p, err := s.store.GetSwarmCancelPreview(core.WithStationAction(r.Context(), i), core.SwarmCancelPreviewRequest{Repo: s.collection, Campaign: i.Campaign, DeliveryID: target})
		if err != nil {
			writeNeedError(w, err)
			return
		}
		if p.Delivery.Consumer != i.Principal() {
			http.NotFound(w, r)
			return
		}
		writeSwarmJSON(w, 200, stationPreview(p, sc))
		return
	}
	var req struct {
		RequestID string `json:"request_id"`
		Target    string `json:"target"`
		Owner     string `json:"owner"`
		Guard     string `json:"guard"`
		Kind      string `json:"kind"`
		Action    string `json:"action"`
		Summary   string `json:"summary"`
		Body      string `json:"body"`
		Token     string `json:"preview_token"`
		Reason    string `json:"reason"`
	}
	if !decodeSwarmBody(w, r, &req) {
		return
	}
	base := core.SwarmActionRequest{Campaign: i.Campaign, Repo: s.collection, RequestID: req.RequestID}
	ctx := core.WithStationAction(r.Context(), i)
	ctx = core.WithCommitGate(ctx, func() (func(), error) {
		cur, unlock, ok := s.lockStation(session, label, stream, cursor, read)
		if !ok {
			return nil, &core.Error{Code: "VERSION_CONFLICT", Message: "Station changed"}
		}
		if cur.identity != i {
			unlock()
			return nil, &core.Error{Code: "VERSION_CONFLICT", Message: "Station changed"}
		}
		return unlock, nil
	})
	var outcome string
	var err error
	switch op {
	case "send", "replace":
		send := core.SwarmSendRequest{SwarmActionRequest: base, To: i.Principal(), Kind: req.Kind, Action: req.Action, Summary: req.Summary, Body: req.Body}
		if op == "replace" {
			if req.Kind != "notice" {
				swarmRefuse(w, 400, "INVALID_REQUEST", "Only a notice can replace a notice.")
				return
			}
			send.StationReplacement = req.Target
			send.Supersedes, err = s.store.ReadStationNoticeKey(ctx, s.collection, i, req.Target)
			if err != nil {
				writeNeedError(w, err)
				return
			}
		} else if req.Kind == "notice" {
			send.Supersedes = "station/" + req.RequestID
		}
		_, err = s.store.SendSwarmEvent(ctx, send)
		outcome = "sent"
	case "cancel-delivery":
		var result core.SwarmCancelDeliveryResult
		result, err = s.store.CancelSwarmDelivery(ctx, core.SwarmCancelDeliveryRequest{SwarmDeliveryActionRequest: core.SwarmDeliveryActionRequest{SwarmActionRequest: base, DeliveryID: req.Target}, Reason: req.Reason, PreviewToken: req.Token})
		outcome = result.Outcome
		var conflict *core.SwarmPreviewConflict
		if errors.As(err, &conflict) && conflict.Preview.Delivery.Consumer == i.Principal() {
			writeSwarmJSON(w, 409, map[string]any{"error": "The delivery changed. Review the new preview.", "preview": stationPreview(conflict.Preview, sc)})
			return
		}
	case "cancel-wait":
		if req.Owner != i.Label || !hmac.Equal([]byte(req.Guard), []byte(s.waitGuard(i, req.Target))) {
			http.NotFound(w, r)
			return
		}
		var result core.SwarmCancelWaitResult
		result, err = s.store.CancelSwarmWait(ctx, core.SwarmCancelWaitRequest{SwarmActionRequest: base, WaitID: req.Target, ExpectedOwner: i.Principal()})
		outcome = result.Outcome
		var c *core.SwarmWaitOwnerConflict
		if errors.As(err, &c) {
			owner := sc.labels[c.Wait.Owner]
			if owner == "" {
				owner = "Unknown agent"
			}
			writeSwarmJSON(w, 409, map[string]string{"error": "The wait changed. Its owner is " + owner + " and its state is " + c.Wait.State + "."})
			return
		}
	case "cancel-request":
		consumer := sc.requests[req.Target]
		if consumer == "" {
			http.NotFound(w, r)
			return
		}
		var result core.SwarmCancelDeliveryResult
		result, err = s.cancelRequest(ctx, core.SwarmRequestCancelRequest{SwarmActionRequest: base, DeliveryID: req.Target, Reason: req.Reason, PreviewToken: req.Token, Consumer: consumer})
		outcome = result.Outcome
		var conflict *core.SwarmPreviewConflict
		if errors.As(err, &conflict) {
			writeSwarmJSON(w, 409, map[string]any{"error": "The delivery changed. Review the new preview.", "preview": stationPreview(conflict.Preview, sc)})
			return
		}
	case "reply":
		if !sc.replies[req.Target] {
			http.NotFound(w, r)
			return
		}
		_, err = s.store.ReplySwarmRequest(ctx, core.SwarmReplyRequest{SwarmActionRequest: base, DeliveryID: req.Target, Summary: req.Summary, Body: req.Body, Sender: i.Principal(), Generation: i.Generation})
		outcome = "replied"
		if writeReplyRefusal(w, err) {
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		switch core.Code(err) {
		case "VERSION_CONFLICT":
			swarmRefuse(w, 409, "VERSION_CONFLICT", "The Station or target changed. Check its current state.")
		case "AUTHORITY_DENIED", "NOT_FOUND":
			swarmRefuse(w, 403, "AUTHORITY_DENIED", "This agent or target is no longer eligible for this action. Check its current state.")
		default:
			writeNeedError(w, err)
		}
		return
	}
	s.plant.mu.Lock()
	select {
	case s.plant.refresh <- struct{}{}:
	default:
	}
	s.plant.mu.Unlock()
	writeSwarmJSON(w, 200, map[string]string{"outcome": outcome})
}

// writeReplyRefusal answers the refusals of a reply that the page shows in
// words: the request closed, or it already has the owner's reply.
func writeReplyRefusal(w http.ResponseWriter, err error) bool {
	var e *core.Error
	if !errors.As(err, &e) || e.Code != "VERSION_CONFLICT" {
		return false
	}
	switch e.Message {
	case core.SwarmReplyClosed:
		swarmRefuse(w, 409, "VERSION_CONFLICT", "Already ended: the request has closed.")
	case core.SwarmReplyRepeat:
		swarmRefuse(w, 409, "VERSION_CONFLICT", "Already replied: this request has your reply.")
	default:
		return false
	}
	return true
}
