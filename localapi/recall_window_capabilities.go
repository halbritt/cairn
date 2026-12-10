package localapi

const RecallWindowCapabilitiesSchema = "cairn.recall-window-capabilities/1"

// RecallWindowCapabilities declares shared per-window recall allowance
// support, not that any window has room left. Separate from the closed
// retrieval-capabilities/1 contract for old readers, so a new facade against
// an old API reports this support as unknown instead of silently uncharged.
type RecallWindowCapabilities struct {
	Schema         string `json:"schema"`
	SharedWindowV1 bool   `json:"shared_window_v1"`
}

func CurrentRecallWindowCapabilities() *RecallWindowCapabilities {
	return &RecallWindowCapabilities{Schema: RecallWindowCapabilitiesSchema, SharedWindowV1: true}
}

// ParseRecallWindowCapabilities reads only the bounded, complete declaration.
// A malformed declaration is unknown, distinct from explicit false support.
func ParseRecallWindowCapabilities(raw []byte) (RecallWindowCapabilities, bool) {
	return decodeCapability(capabilityRecallWindow, raw, func(schema string, flags map[string]bool) RecallWindowCapabilities {
		return RecallWindowCapabilities{Schema: schema, SharedWindowV1: flags["shared_window_v1"]}
	})
}
