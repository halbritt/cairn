package retrievaleval

// Copies of one body are one result and one answer. Cairn's own search
// shows a body once (later copies are REDUNDANT), so every ranking, label,
// coverage count and pool record is scored by canonical body: the smallest
// record ID among the snapshot notes that share the body's SHA-256.

// Canonical returns the representative record ID of id's body, or id when
// the note is not in the snapshot.
func (c *Corpus) Canonical(id string) string {
	c.canonOnce.Do(func() {
		first := map[string]string{}
		for _, n := range c.Notes {
			if old, ok := first[n.BodySHA256]; !ok || n.RecordID < old {
				first[n.BodySHA256] = n.RecordID
			}
		}
		c.canon = make(map[string]string, len(c.Notes))
		for _, n := range c.Notes {
			c.canon[n.RecordID] = first[n.BodySHA256]
		}
	})
	if r, ok := c.canon[id]; ok {
		return r
	}
	return id
}

// DistinctBodies maps a ranking to canonical IDs and drops later copies of
// a body, the way Cairn's result packing drops redundant bodies.
func DistinctBodies(ranked []string, canon func(string) string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(ranked))
	for _, id := range ranked {
		k := canon(id)
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// ByBody returns labels keyed by canonical body: a body's grade for a
// question is the highest grade any judged copy received.
func (l *Labels) ByBody(canon func(string) string) *Labels {
	out := &Labels{grades: map[string]map[string]int{}}
	for q, m := range l.grades {
		om := map[string]int{}
		for id, g := range m {
			k := canon(id)
			if old, ok := om[k]; !ok || g > old {
				om[k] = g
			}
		}
		out.grades[q] = om
	}
	return out
}

// Without returns a copy of the labels without the given (question, note)
// pairs.
func (l *Labels) Without(drop map[[2]string]bool) *Labels {
	out := &Labels{grades: map[string]map[string]int{}}
	for q, m := range l.grades {
		om := map[string]int{}
		for id, g := range m {
			if !drop[[2]string{q, id}] {
				om[id] = g
			}
		}
		out.grades[q] = om
	}
	return out
}

// canonicalQuestion maps a question's targets to canonical bodies.
func canonicalQuestion(q Question, canon func(string) string) Question {
	if len(q.Targets) == 0 {
		return q
	}
	targets := []string{}
	seen := map[string]bool{}
	for _, t := range q.Targets {
		if k := canon(t); !seen[k] {
			seen[k] = true
			targets = append(targets, k)
		}
	}
	q.Targets = targets
	return q
}
