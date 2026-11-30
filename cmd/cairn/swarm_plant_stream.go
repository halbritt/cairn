package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/halbritt/cairn/core"
)

// A revision describes what changed on Plant. No event envelope is safe to
// replay here. Keep only the revision and time; all clients share the latest
// projected snapshot, including clients returning after a gap.
type plantRevision struct {
	ID uint64    `json:"id"`
	At time.Time `json:"at"`
}
type plantObservation struct {
	duration  time.Duration
	census    json.RawMessage
	db, panes time.Time
	store     string
	revision  uint64
	changed   bool
}
type plantLease struct {
	session string
	seen    time.Time
}
type plantHub struct {
	leases   map[string]plantLease
	mu       sync.Mutex
	clients  map[chan plantObservation]struct{}
	cancel   context.CancelFunc
	stop     *time.Timer
	current  plantObservation
	history  []plantRevision
	sequence uint64
	read     func(context.Context, string) (core.PlantFacts, error)
}

func (s *swarmServer) plantSubscribe() (chan plantObservation, func()) {
	h := &s.plant
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := make(chan plantObservation, 4)
	if h.clients == nil {
		h.clients = map[chan plantObservation]struct{}{}
	}
	h.clients[ch] = struct{}{}
	if h.stop != nil {
		h.stop.Stop()
		h.stop = nil
	}
	if h.cancel == nil {
		ctx, cancel := context.WithCancel(context.Background())
		h.cancel = cancel
		s.panes.acquire()
		go s.observePlant(ctx)
	} else if h.current.store != "" {
		v := h.current
		v.changed = true
		ch <- v
	}
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.clients, ch)
		if len(h.clients) == 0 && h.stop == nil {
			h.stop = time.AfterFunc(2*time.Second, func() {
				h.mu.Lock()
				defer h.mu.Unlock()
				if len(h.clients) != 0 {
					return
				}
				if h.cancel != nil {
					h.cancel()
					h.cancel = nil
					s.panes.release()
				}
				h.current = plantObservation{}
				h.stop = nil
			})
		}
	}
}
func (s *swarmServer) observePlant(ctx context.Context) {
	h := &s.plant
	s.panes.current(ctx, s.now, time.Second)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		read := h.read
		if read == nil {
			read = s.store.ReadSwarmPlant
		}
		query, cancel := context.WithTimeout(ctx, 4500*time.Millisecond)
		started := time.Now()
		f, err := read(query, s.collection)
		elapsed := time.Since(started)
		cancel()
		pane := s.paneView(s.now())
		h.mu.Lock()
		if ctx.Err() != nil {
			h.mu.Unlock()
			return
		}
		v := h.current
		v.duration = elapsed
		v.changed = false
		if err != nil {
			v.store = "not readable"
		} else {
			v.store = "live"
			v.db = f.ObservedAt
			if pane.Status == "ok" {
				v.panes = pane.ObservedAt
			}
			projection := s.plantCensus(f, pane, s.now())
			data, _ := json.Marshal(projection)
			if !bytes.Equal(data, v.census) || h.current.store != "live" {
				h.sequence++
				v.revision = h.sequence
				v.census = data
				v.changed = true
				h.history = append(h.history, plantRevision{h.sequence, v.db})
				if len(h.history) > 300 {
					h.history = append([]plantRevision(nil), h.history[len(h.history)-300:]...)
				}
			}
		}
		h.current = v
		for ch := range h.clients {
			select {
			case ch <- v:
			default:
				close(ch)
				delete(h.clients, ch)
			}
		}
		h.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type plantTick struct {
	Store    string     `json:"store"`
	Observed *time.Time `json:"db_observed_at,omitempty"`
	Panes    *time.Time `json:"panes_observed_at,omitempty"`
	Partial  bool       `json:"partial,omitempty"`
	Omitted  int        `json:"omitted,omitempty"`
}

func (v plantObservation) tick() plantTick {
	t := plantTick{Store: v.store}
	if v.store == "live" {
		t.Observed = &v.db
	}
	if !v.panes.IsZero() {
		t.Panes = &v.panes
	}
	return t
}
func (s *swarmServer) plantHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		swarmMethod(w, http.MethodGet)
		return
	}
	ch, release := s.plantSubscribe()
	defer release()
	select {
	case <-r.Context().Done():
		return
	case v := <-ch:
		status := http.StatusOK
		if v.store != "live" {
			status = http.StatusServiceUnavailable
		}
		w.Header().Set("Server-Timing", "n1;dur="+strconv.FormatFloat(float64(v.duration)/float64(time.Millisecond), 'f', 3, 64))
		writeSwarmJSON(w, status, map[string]any{"census": v.census, "tick": v.tick()})
	}
}

// The server needs evidence that bytes reached the page. A TCP flush into
// the local send buffer can succeed long after the remote browser disappeared.
func (s *swarmServer) plantHeartbeat(w http.ResponseWriter, r *http.Request, session string) {
	if r.Method != http.MethodGet {
		swarmMethod(w, http.MethodGet)
		return
	}
	h := &s.plant
	h.mu.Lock()
	defer h.mu.Unlock()
	key := r.URL.Query().Get("stream")
	lease, ok := h.leases[key]
	if !ok || lease.session != session || s.now().Sub(lease.seen) >= 30*time.Second {
		http.NotFound(w, r)
		return
	}
	lease.seen = s.now()
	h.leases[key] = lease
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (s *swarmServer) plantStream(w http.ResponseWriter, r *http.Request, id string, session swarmBrowserSession) {
	if r.Method != http.MethodGet {
		swarmMethod(w, http.MethodGet)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}
	cursorText := r.Header.Get("Last-Event-ID")
	if cursorText == "" {
		cursorText = r.URL.Query().Get("cursor")
	}
	cursor, _ := strconv.ParseUint(cursorText, 10, 64)
	ctx, stop := s.sessionContext(r.Context(), session)
	defer stop()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	stream := swarmStreamWriter{w, flusher, http.NewResponseController(w)}
	send := func(kind, idText string, data any) bool {
		return ctx.Err() == nil && s.sessionAlive(id) && stream.send(kind, idText, data) == nil
	}
	key, err := swarmRandomHex(16)
	if err != nil {
		return
	}
	started := s.now()
	h := &s.plant
	h.mu.Lock()
	if h.leases == nil {
		h.leases = map[string]plantLease{}
	}
	h.leases[key] = plantLease{id, started}
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(h.leases, key); h.mu.Unlock() }()
	if !send("hello", "", map[string]any{"scope": "plant", "stream": key, "started": started}) {
		return
	}
	ch, release := s.plantSubscribe()
	defer release()
	ping := time.NewTicker(10 * time.Second)
	defer ping.Stop()
	first := true
	var windowStart, lastSent time.Time
	bytesSent, omitted := 0, 0
	for {
		select {
		case <-ctx.Done():
			if r.Context().Err() == nil {
				_ = stream.send("reset", "", map[string]string{"code": "UNAUTHENTICATED"})
			}
			return
		case <-ping.C:
			h.mu.Lock()
			lastSeen := h.leases[key].seen
			h.mu.Unlock()
			if s.now().Sub(lastSeen) >= 30*time.Second {
				return
			}
			if !send("alive", "", 0) {
				return
			}
		case v, ok := <-ch:
			if !ok {
				return
			}
			t := v.tick()
			if first && cursor != 0 {
				s.plant.mu.Lock()
				var replay []plantRevision
				history := s.plant.history
				if len(history) > 0 && cursor >= history[0].ID-1 && cursor <= v.revision {
					for _, rev := range history {
						if rev.ID > cursor && rev.ID <= v.revision {
							replay = append(replay, rev)
						}
					}
				}
				s.plant.mu.Unlock()
				if len(replay) > 0 && !send("replay", "", replay) {
					return
				}
			}
			now := s.now()
			if now.Sub(windowStart) >= time.Minute {
				windowStart = now
				bytesSent = 0
			}
			if len(v.census) > 0 && (v.changed || first || omitted > 0) {
				if !first && bytesSent+len(v.census) > 190000 && (now.Sub(lastSent) < 15*time.Second || bytesSent+len(v.census) > 198000) {
					if v.changed {
						omitted++
					}
					t.Partial = true
					t.Omitted = omitted
				} else {
					if !send("snapshot", strconv.FormatUint(v.revision, 10), v.census) {
						return
					}
					lastSent = now
					bytesSent += len(v.census)
					t.Omitted = omitted
					omitted = 0
				}
			}
			first = false
			if !send("tick", "", t) {
				return
			}
		}
	}
}
