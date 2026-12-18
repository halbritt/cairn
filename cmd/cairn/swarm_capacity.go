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
	// Assumed marks a window size that a stated rule gives (CAIRN-884).
	Assumed bool `json:"assumed,omitempty"`
	// CompactionsUnknown: the store keeps no count, so Compactions means
	// nothing (CAIRN-865).
	CompactionsUnknown bool `json:"compactions_unknown,omitempty"`
}
type capacityPreview struct {
	Highest  *capacityReading `json:"highest,omitempty"`
	Risk     int              `json:"risk"`
	Unknown  int              `json:"unknown"`
	LastGood bool             `json:"last_good,omitempty"`
}

// capacityMember places one agent of the census in exactly one group of the
// screen: a band (0 to 3), historic (4) or not known (5). A member that is
// not known carries the reason, and its last good reading when one exists.
type capacityMember struct {
	Agent  string     `json:"agent"`
	Group  int        `json:"group"`
	Used   *int       `json:"used,omitempty"`
	At     *time.Time `json:"at,omitempty"`
	Reason string     `json:"reason,omitempty"`
	exact  capacityReading
}

const capacityHistoric, capacityUnknown = 4, 5

type factoryCapacity struct {
	Members   []capacityMember `json:"members,omitempty"`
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
	// Quota and tokens are sources of their own. They are set also when the
	// census is not valid.
	Quota  *factoryQuota  `json:"quota,omitempty"`
	Tokens *factoryTokens `json:"tokens,omitempty"`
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
			member := capacityMember{Agent: a.Label}
			if valid {
				used, at := capacityPercent(m), m.MeasuredAt
				member.Used, member.At = &used, &at
				member.exact = capacityReading{Agent: a.Label, tokens: uint64(m.UsedTokens), size: uint64(m.WindowTokens)}
			}
			switch {
			case !healthy || !valid:
				reason := "Window reader unavailable"
				if healthy {
					// The reason of the Line, so that a token count with no
					// window size reads the same on both (CAIRN-866).
					context := s.lineContext(a.id, w, now)
					reason = context.Reason
					if ok && context.Used != nil {
						reason = "Invalid window measurement"
					}
				} else if w.Status == "pending" {
					reason = "Waiting for window reader"
				}
				out.Unknown++
				out.Reasons[reason]++
				member.Group, member.Reason = capacityUnknown, reason
				if historic {
					member.Used, member.At = nil, nil
				}
			case historic:
				member.Group = capacityHistoric
				out.Historic++
				if out.Oldest == nil || m.MeasuredAt.Before(*out.Oldest) {
					at := m.MeasuredAt
					out.Oldest = &at
				}
			}
			if !valid || historic {
				out.Members = append(out.Members, member)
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
				member.Group = band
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
			out.Members = append(out.Members, member)
			if r.Used >= 90 {
				line := l.Name
				if l.Withheld {
					line = "Text withheld"
				}
				risk := capacityRisk{capacityReading: r, LineID: l.ID, Line: line, State: a.State, Compactions: m.Compactions, Partial: m.CompactionsPartial, Assumed: m.WindowSource == swarmWindowSourceAssumed, CompactionsUnknown: m.CompactionsUnknown}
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
	sort.SliceStable(out.Members, func(i, j int) bool {
		a, b := out.Members[i], out.Members[j]
		if a.Group != b.Group {
			return a.Group < b.Group
		}
		if a.Used != nil && b.Used != nil {
			return higherContext(a.exact, b.exact)
		}
		if (a.Used != nil) != (b.Used != nil) {
			return a.Used != nil
		}
		return a.Agent < b.Agent
	})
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
