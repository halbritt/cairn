package main

import (
	"math/bits"
	"sort"
	"time"
)

// Keep the full observation server-side. Only measured context and census
// labels cross the factory boundary; model, transcript and errors stay here.
type capacityReading struct {
	Agent        string    `json:"agent"`
	Used         int       `json:"used"`
	At           time.Time `json:"at"`
	tokens, size uint64
}
type capacityRisk struct {
	capacityReading
	LineID      string `json:"line_id"`
	Line        string `json:"line"`
	State       string `json:"state"`
	Compactions int    `json:"compactions"`
	Partial     bool   `json:"partial,omitempty"`
}
type capacityPreview struct {
	Highest  *capacityReading `json:"highest,omitempty"`
	Risk     int              `json:"risk"`
	Unknown  int              `json:"unknown"`
	LastGood bool             `json:"last_good,omitempty"`
}
type factoryCapacity struct {
	Total     int              `json:"total"`
	Bands     [4]int           `json:"bands"`
	Historic  int              `json:"historic"`
	Oldest    *time.Time       `json:"oldest,omitempty"`
	Unknown   int              `json:"unknown"`
	LastBands *[4]int          `json:"last_bands,omitempty"`
	Highest   *capacityReading `json:"highest,omitempty"`
	Reasons   map[string]int   `json:"reasons,omitempty"`
	Risks     []capacityRisk   `json:"risks"`
	Previous  []capacityRisk   `json:"previous,omitempty"`
	Invalid   string           `json:"invalid,omitempty"`
}

// Integer division keeps a value just below a threshold in the lower band.
func capacityPercent(w swarmWindow) int {
	if w.UsedTokens > w.WindowTokens {
		return 101
	}
	h, l := bits.Mul64(uint64(w.UsedTokens), 100)
	q, _ := bits.Div64(h, l, uint64(w.WindowTokens))
	return int(q)
}
func windowHealth(w swarmWindowView, now time.Time) string {
	if w.Status == "pending" {
		return "waiting"
	}
	if w.Status != "ok" || w.ObservedAt.IsZero() || w.ObservedAt.After(now) {
		return "not readable"
	}
	if w.Stale {
		return "old"
	}
	return "live"
}
func (s *swarmServer) capacity(c *plantCensus, w swarmWindowView, now time.Time) factoryCapacity {
	out := factoryCapacity{Reasons: map[string]int{}}
	if c.Invalid != "" || c.Total == nil {
		out.Invalid = "Census not valid"
		return out
	}
	out.Total = *c.Total
	healthy := windowHealth(w, now) == "live"
	preview := capacityPreview{}
	measurementCutoff := now
	if !healthy && !w.lastSuccess.IsZero() {
		measurementCutoff = w.lastSuccess
		out.LastBands = new([4]int)
	}
	for _, l := range c.Lines {
		for _, a := range l.Agents {
			m, ok := w.Windows[a.id]
			valid := ok && m.WindowTokens > 0 && m.UsedTokens >= 0 && !m.MeasuredAt.IsZero() && !m.MeasuredAt.After(measurementCutoff)
			historic := valid && measurementCutoff.Sub(m.MeasuredAt) > 24*time.Hour
			switch {
			case !healthy || !valid:
				reason := "Window reader unavailable"
				if healthy {
					reason = s.lineContext(a.id, w, now).Reason
					if ok {
						reason = "Invalid window measurement"
					}
				} else if w.Status == "pending" {
					reason = "Waiting for window reader"
				}
				out.Unknown++
				out.Reasons[reason]++
			case historic:
				out.Historic++
				if out.Oldest == nil || m.MeasuredAt.Before(*out.Oldest) {
					at := m.MeasuredAt
					out.Oldest = &at
				}
			}
			if !valid || historic {
				continue
			}
			r := capacityReading{Agent: a.Label, Used: capacityPercent(m), At: m.MeasuredAt, tokens: uint64(m.UsedTokens), size: uint64(m.WindowTokens)}
			if l.Context == nil || higherContext(r, *l.Context) {
				copy := r
				l.Context = &copy
			}
			if preview.Highest == nil || higherContext(r, *preview.Highest) {
				copy := r
				preview.Highest = &copy
			}
			band := 0
			switch {
			case r.Used >= 90:
				band = 3
			case r.Used >= 75:
				band = 2
			case r.Used >= 50:
				band = 1
			}
			if healthy {
				out.Bands[band]++
				if band == 3 {
					l.Idle = false
				}
			} else {
				if out.LastBands == nil {
					out.LastBands = new([4]int)
				}
				out.LastBands[band]++
			}
			if r.Used >= 90 {
				line := l.Name
				if l.Withheld {
					line = "Text withheld"
				}
				risk := capacityRisk{capacityReading: r, LineID: l.ID, Line: line, State: a.State, Compactions: m.Compactions, Partial: m.CompactionsPartial}
				if healthy {
					out.Risks = append(out.Risks, risk)
				} else {
					out.Previous = append(out.Previous, risk)
				}
			}
		}
	}
	order := func(rows []capacityRisk) {
		sort.Slice(rows, func(i, j int) bool { return higherContext(rows[i].capacityReading, rows[j].capacityReading) })
	}
	order(out.Risks)
	order(out.Previous)
	preview.Unknown = out.Unknown
	preview.Risk = len(out.Risks)
	preview.LastGood = !healthy
	out.Highest = preview.Highest
	c.Capacity = &preview
	return out
}
func higherContext(a, b capacityReading) bool {
	ah, al := bits.Mul64(a.tokens, b.size)
	bh, bl := bits.Mul64(b.tokens, a.size)
	if ah != bh {
		return ah > bh
	}
	if al != bl {
		return al > bl
	}
	return a.Agent < b.Agent
}
