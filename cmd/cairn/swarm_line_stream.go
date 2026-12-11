package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/halbritt/cairn/core"
)

// All clients on one Line share its store read, projection and cursor history.
// Plant owns the shared window reader. Only scoped pages also read prompts.
func (s *swarmServer) subscribeFactory(r *http.Request) (chan plantObservation, func(), *plantHub) {
	station := strings.HasPrefix(r.URL.Path, "/api/swarm/station")
	shift := strings.HasPrefix(r.URL.Path, "/api/swarm/shift")
	hours, kind := shiftSelection(r.URL.Query())
	if !shift && !station && !strings.HasPrefix(r.URL.Path, "/api/swarm/line") {
		ch, done := s.plantSubscribe()
		if strings.HasPrefix(r.URL.Path, "/api/swarm/capacity") {
			s.windows.acquire()
			return ch, func() { s.windows.release(); done() }, &s.plant
		}
		return ch, done, &s.plant
	}
	id := r.URL.Query().Get("id")
	if station {
		id = "station:" + id
	}
	if shift {
		id = shiftScope(hours, kind)
	}
	s.linesMu.Lock()
	defer s.linesMu.Unlock()
	if s.lines == nil {
		s.lines = map[string]*plantHub{}
	}
	h := s.lines[id]
	if h == nil {
		h = &plantHub{clients: map[chan plantObservation]struct{}{}}
		s.lines[id] = h
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := make(chan plantObservation, 4)
	h.clients[ch] = struct{}{}
	if h.cancel == nil {
		ctx, cancel := context.WithCancel(context.Background())
		h.cancel = cancel
		if shift {
			go s.observeShift(ctx, h, hours, kind)
		} else {
			s.prompts.acquire()
			s.windows.acquire()

			if station && s.stationUsers.Add(1) == 1 {
				select {
				case s.panes.refresh <- struct{}{}:
				default:
				}
			}
			go s.observeLine(ctx, h, id)
		}
	} else if h.current.store != "" {
		current := h.current
		current.changed = true
		ch <- current
	}
	return ch, func() {
		s.linesMu.Lock()
		defer s.linesMu.Unlock()
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.clients, ch)
		if len(h.clients) == 0 && s.lines[id] == h {
			delete(s.lines, id)
			h.cancel()
		}
	}, h
}
func (s *swarmServer) observeLine(ctx context.Context, h *plantHub, id string) {
	label, station := strings.CutPrefix(id, "station:")
	if station {
		defer s.stationUsers.Add(-1)
	}

	defer s.prompts.release()
	defer s.windows.release()
	defer s.closeFactoryScope(h, id)
	ch, done := s.plantSubscribe()
	defer done()
	var lastStation core.StationFacts
	var lastLine *core.LineFacts
	var lineGeneration int64

	for {
		select {
		case <-ctx.Done():
			return
		case v, ok := <-ch:
			if !ok {
				return
			}
			var data json.RawMessage
			var grant *stationScope
			var lineGrant *lineScope
			if v.projection != nil {
				var l *plantLine
				for _, line := range v.projection.Lines {
					if line.ID == id {
						l = line
						break
					}
				}
				switch {
				case v.projection.Invalid != "" && !station:
					v.store = "not readable"
				case station:
					query, cancel := context.WithTimeout(ctx, 4500*time.Millisecond)
					var err error
					data, grant, err = s.stationSnapshot(query, label, v, &lastStation)
					cancel()
					if err != nil {
						v.store = "not readable"
					}
				case l == nil:
					data = json.RawMessage(`{"invalid":"Line unavailable"}`)
				default:
					if v.store == "live" {
						query, cancel := context.WithTimeout(ctx, 4500*time.Millisecond)
						fresh, err := s.readLine(query, s.collection, l.Kind, l.raw, v.facts.Generation)
						cancel()
						if err != nil {
							v.store = "not readable"
						} else {
							lastLine, lineGeneration = &fresh, v.facts.Generation
						}
					}
					if lastLine != nil && lineGeneration == v.facts.Generation {
						now := s.now()
						lineGrant = &lineScope{kind: l.Kind, name: l.raw, generation: lineGeneration, role: lastLine.RootRole}
						lineGrant.lead, _ = lineLead(*lastLine)
						lineGrant.messages = make(map[string]bool, len(lastLine.Messages))
						for _, msg := range lastLine.Messages {
							if msg.Readable {
								lineGrant.messages[msg.ID] = true
							}
						}
						projection := s.projectLine(l, v, *lastLine, v.windowRead, s.promptView(now), now)
						lineGrant.evidence = map[string]core.RecordVersionRef{}
						for _, item := range projection.Deliverables {
							for _, ref := range []*core.RecordVersionRef{item.Source, item.Result} {
								if ref != nil {
									lineGrant.evidence[lineEvidenceTarget(*ref)] = *ref
								}
							}
						}
						data, _ = json.Marshal(projection)
					}
				}
			}
			h.mu.Lock()
			current := h.current
			if h.window == "" || (station && v.store == "live" && current.station != nil && (grant == nil || current.station.identity != grant.identity)) || v.facts != nil && h.generation != v.facts.Generation {
				h.window = strconv.FormatInt(time.Now().UnixNano(), 36)
				h.history = nil
				h.sequence = 0
				current = plantObservation{}
			}
			if v.facts != nil {
				h.generation = v.facts.Generation
			}
			if station && v.store == "live" {
				current.station = grant
			}
			current.window = h.window
			current.changed = false
			if len(data) > 0 && (!bytes.Equal(current.census, data) || current.store != v.store) {
				h.record(&current, data, s.now())
			}
			current.line = lineGrant
			current.store = v.store
			if v.store == "live" {
				current.db = v.db
			}
			current.retainDate = true
			current.windows = v.windows
			current.quota, current.tokens = v.quota, v.tokens
			current.panes = v.panes
			current.paneStatus = v.paneStatus
			h.publish(current)
			h.mu.Unlock()
		}
	}
}

func (s *swarmServer) closeFactoryScope(h *plantHub, id string) {

	s.linesMu.Lock()
	defer s.linesMu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	if s.lines[id] == h {
		delete(s.lines, id)
	}
	for ch := range h.clients {
		close(ch)
		delete(h.clients, ch)
	}
}
