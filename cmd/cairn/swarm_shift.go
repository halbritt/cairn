package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/halbritt/cairn/core"
)

type shiftRow struct {
	Key     string        `json:"key"`
	Kind    string        `json:"kind"`
	At      time.Time     `json:"at"`
	Agent   string        `json:"agent,omitempty"`
	Line    string        `json:"line,omitempty"`
	Summary string        `json:"summary,omitempty"`
	Issues  []stationLink `json:"issues,omitempty"`
}
type factoryShift struct {
	Totals map[string]int `json:"totals"`
	Rows   []shiftRow     `json:"rows"`
	// Since names the first dated record of completed, decided and landed.
	// A type that is absent has no source yet: the page says "not available".
	Since map[string]time.Time `json:"since"`
}

func shiftSelection(q url.Values) (int, string) {
	hours := 8
	if q.Has("hours") {
		hours, _ = strconv.Atoi(q.Get("hours"))
	}
	return hours, q.Get("type")
}
func shiftScope(hours int, kind string) string { return fmt.Sprintf("shift:%d:%s", hours, kind) }

func (s *swarmServer) projectShift(f core.ShiftFacts, preview bool) factoryShift {
	out := factoryShift{Totals: f.Totals, Rows: []shiftRow{}, Since: map[string]time.Time{}}
	for kind, at := range f.Since {
		out.Since[kind] = at
	}
	for _, e := range f.Entries {
		hash := sha256.Sum256([]byte(e.Kind + "/" + e.ID))
		r := shiftRow{Key: fmt.Sprintf("%s:%x", e.Kind, hash[:12]), Kind: e.Kind, At: e.At, Agent: e.Agent}
		if e.Campaign != "" {
			_, r.Line = s.plantLineName("campaign", e.Campaign)
		} else if e.Project != "" {
			_, r.Line = s.plantLineName("project", e.Project)
		}
		if r.Line == "" && (e.Campaign != "" || e.Project != "") {
			r.Line = "Text withheld"
		}
		// Plant's preview names what happened without the owner's own writes
		// or ledger text; the Shift screen carries the summary.
		if !preview || (e.Kind != "write" && e.Kind != "completed" && e.Kind != "decided") {
			r.Summary = s.lineSummary(e.Summary)
			for _, issue := range core.SwarmPlaneIssues(r.Summary) {
				href := ""
				if s.planeURL != "" {
					href = strings.Replace(s.planeURL, "{id}", issue, 1)
				}
				r.Issues = append(r.Issues, stationLink{Name: issue, URL: href})
			}
		}
		out.Rows = append(out.Rows, r)
	}
	return out
}

// A Shift has no host readers. Its authenticated clients share the same
// bounded result, replay window, and repeatable-read store observation.
func (s *swarmServer) observeShift(ctx context.Context, h *plantHub, hours int, kind string) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	defer s.closeFactoryScope(h, shiftScope(hours, kind))
	for ctx.Err() == nil {
		query, cancel := context.WithTimeout(ctx, 4500*time.Millisecond)
		start := time.Now()
		f, at, generation, err := s.readShift(query, s.collection, hours, kind)
		cancel()
		if ctx.Err() != nil {
			return
		}
		h.mu.Lock()
		v := h.current
		v.changed = false
		if err != nil {
			v.store = "not readable"
		} else {
			if h.window == "" || generation != h.generation {
				h.window = strconv.FormatInt(time.Now().UnixNano(), 36)
				h.history = nil
				h.sequence = 0
				h.generation = generation
				v = plantObservation{}
			}
			data, _ := json.Marshal(s.projectShift(f, false))
			if !bytes.Equal(data, v.census) || v.store != "live" {
				h.record(&v, data, s.now())
			}
			v.window, v.db, v.store = h.window, at, "live"
		}
		v.duration = time.Since(start)
		v.retainDate = true
		h.publish(v)
		h.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
