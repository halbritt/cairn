package wake

import (
	"strings"
	"testing"
)

// All idle wake transports take the same prompt. Check the text before
// transport encoding and include the wrapper the Claude recognizer sees.
func TestModelVisibleWakeBudget(t *testing.T) {
	session := SessionRef{AgentID: testAgentID, ExecutionID: testExecID}
	prompt := WakeMessage(session, testDeliveryID)
	if size := len(prompt); size > 1024 {
		t.Fatalf("wake prompt has %d UTF-8 bytes, budget 1024", size)
	}
	meta := ClaudeChannelMeta{
		// RegisterAgent accepts up to 256 UTF-8 bytes.
		NativeSessionID: strings.Repeat("é", 128),
		AgentID:         session.AgentID,
		ExecutionID:     session.ExecutionID,
		DeliveryID:      testDeliveryID,
	}
	channel := FormatClaudeChannelPrompt(meta, prompt)
	if size := len(channel); size > 1536 {
		t.Fatalf("Claude channel prompt has %d UTF-8 bytes, budget 1536", size)
	}
}
