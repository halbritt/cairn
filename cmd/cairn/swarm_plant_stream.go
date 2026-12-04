package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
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
type windowSource struct {
	Status   string     `json:"status"`
	Observed *time.Time `json:"observed,omitempty"`
	Good     *time.Time `json:"good,omitempty"`
	Failed   *time.Time `json:"failed,omitempty"`
}
type plantObservation struct {
	windowRead swarmWindowView
	windows    windowSource
	quota      hostSource
	tokens     hostSource
	directory  json.RawMessage
	capacity   json.RawMessage
	line       *lineScope
	station    *stationScope
	retainDate bool // A cached Line remains dated when its store read fails.
	facts      *core.PlantFacts
	projection *plantCensus
	duration   time.Duration
	census     json.RawMessage
	needs      json.RawMessage
	attention  *factoryNeeds
	db, panes  time.Time
	paneStatus string
	store      string
	window     string
	revision   uint64
	changed    bool
	// capacityChanged and directoryChanged say that this observation holds
	// new data for that one screen.
	capacityChanged, directoryChanged bool
}
type plantLease struct {
	revision      uint64
	scope, window string
	started       time.Time
	partial       bool
	session       string
	seen          time.Time
}
type plantHub struct {
	window     string
	generation int64
	leases     map[string]plantLease
	mu         sync.Mutex
	clients    map[chan plantObservation]struct{}
	refresh    chan struct{}
	cancel     context.CancelFunc
	stop       *time.Timer
	current    plantObservation
	history    []plantRevision
	sequence   uint64
	read       func(context.Context, string) (core.PlantFacts, error)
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
		h.refresh = make(chan struct{}, 1)
		s.panes.acquire()
		s.windows.wallSubscription(true)
		s.hostReaders(true)
		go s.observePlant(ctx, h.refresh)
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
			var timer *time.Timer
			timer = time.AfterFunc(2*time.Second, func() {
				h.mu.Lock()
				defer h.mu.Unlock()
				if len(h.clients) != 0 || h.stop != timer {
					return
				}
				if h.cancel != nil {
					h.cancel()
					h.cancel = nil
					s.panes.release()
					s.windows.wallSubscription(false)
					s.hostReaders(false)
				}
				h.current = plantObservation{}
				h.stop = nil
			})
			h.stop = timer
		}
	}
}
func (s *swarmServer) observePlant(ctx context.Context, refresh <-chan struct{}) {
	h := &s.plant
	s.panes.current(ctx, s.now, time.Second)
	s.windows.first(ctx, time.Second)
	if s.usage != nil {
		// The quota answer is small. The token answer is not waited for.
		s.usage.current(ctx, s.now, time.Second)
	}
	var lastFacts *core.PlantFacts
	var lastPane swarmPaneView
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
		cancel()
		now := s.now()
		pane := s.paneView(now)
		windows, source := s.factoryWindows(now)
		h.mu.Lock()
		if ctx.Err() != nil {
			h.mu.Unlock()
			return
		}
		v := h.current
		v.windows, v.windowRead = source, windows
		tokens := s.factoryTokens(now)
		v.tokens = tokens.Source
		tokens.Source.Read = nil
		_, v.quota = hostSourceOf(s.usage, now, usageReason)
		v.changed, v.capacityChanged, v.directoryChanged = false, false, false
		var factsChanged bool
		if err != nil {
			v.store = "not readable"
		} else {
			v.store = "live"
			v.db = f.ObservedAt
			if h.window == "" || h.generation != f.Generation {
				// A cursor carries lineage only; it is never authority.
				h.window = strconv.FormatInt(time.Now().UnixNano(), 36)
				h.generation = f.Generation
				h.history = nil
				h.sequence = 0
				v.census = nil
				v.attention = nil
				v.needs = nil
				v.revision = 0
				lastFacts = nil
			}
			v.window = h.window
			f.ObservedAt = time.Time{}
			factsChanged = !reflect.DeepEqual(lastFacts, &f)
			lastFacts = &f
		}
		v.paneStatus = plantPaneStatus(pane, s.now())
		if pane.Status == "ok" {
			v.panes = pane.ObservedAt
		}
		// Only pane statuses can change this read. Titles, focus and workspace
		// metadata do not invalidate the Plant projection.
		view := plantPaneStates(pane, s.now())
		aged := v.attention != nil && !v.attention.transition.IsZero() && !v.attention.transition.After(v.db)
		if lastFacts != nil {
			projection := s.plantCensus(*lastFacts, pane, now)
			var attention factoryNeeds
			if aged || factsChanged || v.attention == nil || !reflect.DeepEqual(lastPane, view) || h.current.store != v.store {
				attention = s.factoryNeeds(*lastFacts, projection, pane, v.db)
				lastPane = view
			} else {
				attention = *v.attention
			}
			if v.store != "live" {
				attention.list.Decisions.Coverage = "partial"
				attention.preview.Decisions.Coverage = "partial"
			}
			if v.attention != nil {
				previous := v.attention.list.Decisions
				current := attention.list.Decisions
				current.ReadAt = previous.ReadAt
				// Tick reports every store read. A newer read of the same
				// decisions does not produce a new Plant or Needs revision.
				if reflect.DeepEqual(previous, current) {
					attention.list.Decisions.ReadAt = previous.ReadAt
					attention.preview.Decisions.ReadAt = previous.ReadAt
				}
			}
			bindings := make(map[string]string, len(lastFacts.Sessions))
			for _, a := range lastFacts.Sessions {
				bindings[a.ID] = a.Binding
			}
			room := s.capacity(&projection, windows, now)
			quota := s.factoryQuota(&projection, bindings, now)
			v.quota = quota.Source
			projection.Quota = quota.plantPreview()
			quota.Source.Read = nil
			room.Quota, room.Tokens = &quota, &tokens
			capacity, _ := json.Marshal(room)
			directory, _ := json.Marshal(s.agentDirectory(lastFacts, projection, pane, now))
			v.directoryChanged = !bytes.Equal(directory, v.directory)
			v.directory = directory
			v.capacityChanged = !bytes.Equal(capacity, v.capacity)
			v.capacity = capacity
			for _, l := range projection.Lines {
				if attention.currentLines[l.ID] {
					l.Idle = false
					l.problem = true
				}
			}
			sortPlantLines(projection.Lines)
			v.facts = lastFacts
			v.projection = &projection
			shift := s.projectShift(lastFacts.Shift, true)
			projection.Shift = &shift
			projection.Needs = &attention.preview
			needs, _ := json.Marshal(attention.list)
			listHash := sha256.Sum256(needs)
			attention.preview.ListVersion = fmt.Sprintf("%x", listHash[:12])
			detailsChanged := v.attention == nil || !reflect.DeepEqual(v.attention.details, attention.details)
			v.attention = &attention
			data, _ := json.Marshal(projection)
			// Quota, tokens and context room change far more often than the
			// census. They do not make a revision: a page of Plant, of a line
			// or of Needs you is sent again only when its own data changed.
			if detailsChanged || !bytes.Equal(needs, v.needs) || !bytes.Equal(data, v.census) || (v.store == "live" && h.current.store != "live") {
				v.needs = needs
				h.record(&v, data, s.now())
			}
		}
		v.duration = time.Since(started)
		h.publish(v)
		h.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-refresh:
		}
	}
}

// nudgePlant asks for one projection now, so that the first reading of a
// host reader does not wait for the next turn of the store read.
func (s *swarmServer) nudgePlant() {
	h := &s.plant
	h.mu.Lock()
	refresh := h.refresh
	h.mu.Unlock()
	select {
	case refresh <- struct{}{}:
	default:
	}
}

// hostReaders starts or stops the readers of quota and tokens with the first
// and the last page. A reader that is not set up reads nothing.
func (s *swarmServer) hostReaders(open bool) {
	if s.usage != nil {
		if open {
			s.usage.onFirstRead(s.nudgePlant)
			s.usage.acquire()
		} else {
			s.usage.release()
		}
	}
	if s.tokens != nil {
		if open {
			s.tokens.onFirstRead(s.nudgePlant)
			s.tokens.acquire()
		} else {
			s.tokens.release()
		}
	}
}

// record runs under the hub lock so the cursor and cached snapshot advance together.
func (h *plantHub) record(v *plantObservation, data json.RawMessage, at time.Time) {
	h.sequence++
	v.revision = h.sequence
	v.census = data
	v.changed = true
	h.history = append(h.history, plantRevision{h.sequence, at})
	if len(h.history) > 300 {
		h.history = h.history[len(h.history)-300:]
	}
}

func plantPaneStates(p swarmPaneView, now time.Time) swarmPaneView {
	out := swarmPaneView{swarmPaneObservation: swarmPaneObservation{Status: p.Status, Helpers: p.Helpers, Panes: map[string]swarmPane{}}}
	out.Stale = p.ObservedAt.IsZero() || now.Sub(p.ObservedAt) > 30*time.Second
	for id, pane := range p.Panes {
		out.Panes[id] = swarmPane{AgentStatus: pane.AgentStatus}
	}
	return out
}

func (h *plantHub) replay(window string, after, last uint64) ([]plantRevision, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if window != h.window || len(h.history) == 0 || after < h.history[0].ID-1 || after > last {
		return nil, false
	}
	var out []plantRevision
	for _, entry := range h.history {
		if entry.ID > after && entry.ID <= last {
			out = append(out, entry)
		}
	}
	return out, true
}

// Keep a rolling sixty-second byte account per connection. Reserve room for
// headers, ticks, keep-alives and counted omissions even under overload.
type plantTransmission struct {
	at   time.Time
	size int
}
type plantTraffic struct {
	sent         []plantTransmission
	omitted      int
	partialUntil time.Time
}

func (b *plantTraffic) allow(now time.Time, size int, changed bool, first bool) bool {
	start := 0
	total := size
	for i, frame := range b.sent {
		if now.Sub(frame.at) >= time.Minute {
			start = i + 1
		} else {
			total += frame.size
		}
	}
	b.sent = b.sent[start:]
	if !first && (total > 190000 || now.Before(b.partialUntil)) {
		if changed {
			b.omitted++
		}
		return false
	}
	if b.omitted > 0 {
		b.partialUntil = now.Add(15 * time.Second)
	}
	b.sent = append(b.sent, plantTransmission{now, size})
	return true
}

type plantTick struct {
	Windows    *windowSource `json:"windows,omitempty"`
	Quota      *hostSource   `json:"quota,omitempty"`
	Tokens     *hostSource   `json:"tokens,omitempty"`
	ServerTime time.Time     `json:"server_time"`
	PaneStatus string        `json:"pane_status"`
	Store      string        `json:"store"`
	Observed   *time.Time    `json:"db_observed_at,omitempty"`
	Panes      *time.Time    `json:"panes_observed_at,omitempty"`
	Partial    bool          `json:"partial,omitempty"`
	Omitted    int           `json:"omitted,omitempty"`
}

func (v plantObservation) tick(now time.Time) plantTick {
	windows := v.windows
	t := plantTick{Windows: &windows, ServerTime: now, Store: v.store, PaneStatus: v.paneStatus}
	if v.quota.Status != "" && v.tokens.Status != "" {
		// The page shows the time of a read to the minute. Sent so, the state
		// of a reader changes on the wire once a minute at most.
		quota, tokens := v.quota.toMinute(), v.tokens.toMinute()
		t.Quota, t.Tokens = &quota, &tokens
	}
	if v.store == "live" || v.retainDate && !v.db.IsZero() {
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
	ch, release, _ := s.subscribeFactory(r)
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
		if r.URL.Path == "/api/swarm/shift" {
			writeSwarmJSON(w, status, map[string]any{"shift": v.census, "tick": v.tick(s.now())})
			return
		}
		if r.URL.Path == "/api/swarm/agents" {
			writeSwarmJSON(w, status, map[string]any{"agents": v.directory, "tick": v.tick(s.now())})
			return
		}
		if r.URL.Path == "/api/swarm/capacity" {
			v.retainDate = true
			writeSwarmJSON(w, status, map[string]any{"capacity": v.capacity, "tick": v.tick(s.now())})
			return
		}
		if r.URL.Path == "/api/swarm/station" {
			writeSwarmJSON(w, status, map[string]any{"station": v.census, "tick": v.tick(s.now())})
			return
		}
		if r.URL.Path == "/api/swarm/line" {
			writeSwarmJSON(w, status, map[string]any{"line": v.census, "tick": v.tick(s.now())})
			return
		}
		if r.URL.Path == "/api/swarm/needs" {
			v.retainDate = true
			writeSwarmJSON(w, status, map[string]any{"needs": v.needs, "tick": v.tick(s.now())})
			return
		}
		v.retainDate = true
		writeSwarmJSON(w, status, map[string]any{"census": v.census, "tick": v.tick(s.now())})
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
	window, order, found := strings.Cut(cursorText, "/")
	cursor, parseErr := strconv.ParseUint(order, 10, 64)
	if !found || parseErr != nil {
		window = ""
	}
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
	scope := "plant"
	if r.URL.Path == "/api/swarm/shift/stream" {
		scope = shiftScope(shiftSelection(r.URL.Query()))
	}
	if r.URL.Path == "/api/swarm/agents/stream" {
		scope = "agents"
	}
	if r.URL.Path == "/api/swarm/capacity/stream" {
		scope = "capacity"
	}
	if r.URL.Path == "/api/swarm/station/stream" {
		scope = "station:" + r.URL.Query().Get("id")
	}
	if r.URL.Path == "/api/swarm/line/stream" {
		scope = "line:" + r.URL.Query().Get("id")
	}
	if r.URL.Path == "/api/swarm/needs/stream" {
		scope = "needs"
	}
	started := s.now()
	h := &s.plant
	h.mu.Lock()
	if h.leases == nil {
		h.leases = map[string]plantLease{}
	}
	// HTTP/1 browsers allow six connections to this origin. Leave one for
	// navigation, asset reads, heartbeat calls and operator actions.
	if r.ProtoMajor == 1 {
		active := 0
		for _, lease := range h.leases {
			if lease.session == id {
				active++
			}
		}
		if active >= 5 {
			h.mu.Unlock()
			send("stream-limit", "", struct{}{})
			return
		}
	}
	h.leases[key] = plantLease{session: id, seen: started, started: started, scope: scope}
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(h.leases, key); h.mu.Unlock() }()
	if !send("hello", "", map[string]any{"scope": scope, "stream": key, "started": started}) {
		return
	}
	ch, release, history := s.subscribeFactory(r)
	defer release()
	ping := time.NewTicker(10 * time.Second)
	defer ping.Stop()
	expiry := time.NewTimer(30 * time.Second)
	defer expiry.Stop()
	first := true
	grantedWindow := ""
	var traffic plantTraffic
	windowChanges := r.URL.Query().Get("windows") == "changes"
	var sentWindows *windowSource
	var sentQuota, sentTokens *hostSource
	for {
		select {
		case <-ctx.Done():
			if r.Context().Err() == nil {
				_ = stream.send("reset", "", map[string]string{"code": "UNAUTHENTICATED"})
			}
			return
		case <-expiry.C:
			h.mu.Lock()
			lastSeen := h.leases[key].seen
			h.mu.Unlock()
			remaining := 30*time.Second - s.now().Sub(lastSeen)
			if remaining <= 0 {
				return
			}
			expiry.Reset(remaining)
		case <-ping.C:
			if !send("alive", "", 0) {
				return
			}
		case v, ok := <-ch:
			if !ok {
				return
			}
			if scope == "capacity" || scope == "plant" || scope == "needs" {
				v.retainDate = true
			}
			t := v.tick(s.now())
			// The factory keeps the latest window source on this connection.
			// Send its first reading and every change, including a reader failure.
			if windowChanges {
				if reflect.DeepEqual(sentWindows, t.Windows) {
					t.Windows = nil
				} else {
					sentWindows = t.Windows
				}
			}
			// The state of the quota and token readers goes out with its
			// first reading and with every change, as the windows source does.
			if reflect.DeepEqual(sentQuota, t.Quota) && reflect.DeepEqual(sentTokens, t.Tokens) {
				t.Quota, t.Tokens = nil, nil
			} else {
				sentQuota, sentTokens = t.Quota, t.Tokens
			}
			if first && cursorText != "" {
				replay, valid := history.replay(window, cursor, v.revision)
				if !valid {
					if !send("window", "", map[string]string{"status": "new window"}) {
						return
					}
				} else if len(replay) > 0 && !send("replay", "", replay) {
					return
				}
			}
			now := s.now()
			data := v.census
			if scope == "agents" {
				data = v.directory
			}
			if scope == "capacity" {
				data = v.capacity
			}
			if scope == "needs" {
				data = v.needs
			}
			freshSnapshot := (scope == "needs" || strings.HasPrefix(scope, "station:") || strings.HasPrefix(scope, "line:")) && v.store == "live" && !v.db.Before(started) && grantedWindow != v.window
			// A change of Capacity or of the directory alone is sent to its
			// own screen. It is no revision of Plant.
			changed := v.changed || scope == "capacity" && v.capacityChanged || scope == "agents" && v.directoryChanged
			if len(data) > 0 && (changed || first || freshSnapshot || traffic.omitted > 0) {
				if !traffic.allow(now, len(data)+64, changed, first) {
					t.Partial = true
					t.Omitted = traffic.omitted
				} else {
					if !send("snapshot", v.window+"/"+strconv.FormatUint(v.revision, 10), data) {
						return
					}
					t.Omitted = traffic.omitted
					traffic.omitted = 0
				}
			}

			h.mu.Lock()
			lease := h.leases[key]
			lease.partial = t.Partial
			if len(data) > 0 && v.store == "live" && !v.db.Before(started) && !t.Partial {
				lease.revision = v.revision
				lease.window = v.window
				grantedWindow = v.window
			}
			h.leases[key] = lease
			h.mu.Unlock()
			first = false
			if !send("tick", "", t) {
				return
			}
		}
	}
}

// publish runs under the hub lock. Slow subscribers reconnect from their cursor.
func (h *plantHub) publish(v plantObservation) {
	h.current = v
	for ch := range h.clients {
		select {
		case ch <- v:
		default:
			close(ch)
			delete(h.clients, ch)
		}
	}
}
