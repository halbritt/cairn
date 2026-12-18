package core

import (
	"context"
	"testing"
)

// markLocal sets notes to the local label that an older binary stored
// (before migration 119, CAIRN-1152). The API now stores every note
// shareable; read paths still honor a local row, so tests of those paths
// start from such a row.
func markLocal(t testing.TB, s *Store, recordIDs ...string) {
	t.Helper()
	for _, id := range recordIDs {
		if _, err := s.pool.Exec(context.Background(), `UPDATE cairn.memory_record SET sensitivity='local' WHERE record_id=$1`, id); err != nil {
			t.Fatal(err)
		}
	}
}

// markLocalEvidence is markLocal for evidence bodies.
func markLocalEvidence(t testing.TB, s *Store, evidenceIDs ...string) {
	t.Helper()
	for _, id := range evidenceIDs {
		if _, err := s.pool.Exec(context.Background(), `UPDATE cairn.evidence SET sensitivity='local' WHERE evidence_id=$1`, id); err != nil {
			t.Fatal(err)
		}
	}
}

// markLocalEvent sets an event, and its source note, to the local label an
// older binary gave an event published from a local note.
func markLocalEvent(t testing.TB, s *Store, event AgentEvent) {
	t.Helper()
	markLocal(t, s, event.Ref.RecordID)
	if _, err := s.pool.Exec(context.Background(), `UPDATE cairn.agent_event SET sensitivity='local' WHERE event_id=$1`, event.EventID); err != nil {
		t.Fatal(err)
	}
}
