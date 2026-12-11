package memoryhook

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/lifecycle/memoryclient"
	"github.com/halbritt/cairn/internal/lifecycle/value"
)

// pendingEmittedKey holds emitted-source claims of an output made before the
// conversation had a registered session (a Codex SessionStart runs before the
// first prompt registers it). They are recorded at the next boundary whose
// session resolves, before any inventory restore reads the listing.
const (
	pendingEmittedKey = "source_inventory_pending"
	maxEmittedClaims  = 64
)

// emittedSourceClaims derives the sources a final hook output carries, from
// that output alone. It decodes every JSON value in the text and claims each
// object with an exact record reference and a non-empty "body" (the whole body)
// or a "span" with its body (one byte span). Nothing the hook pulled and then
// dropped is in the text, so nothing dropped can be claimed. A reference
// without a body (an index entry, a restored inventory entry) is not a claim.
// The store records a claim only when its digest equals the stored bytes.
func emittedSourceClaims(output string) []core.EmittedSourceClaim {
	claims := []core.EmittedSourceClaim{}
	seen := map[string]bool{}
	add := func(claim core.EmittedSourceClaim) {
		key := fmt.Sprintf("%s/%d/%s", claim.Ref.RecordID, claim.Ref.Version, claim.SHA256)
		if claim.Span != nil {
			key += fmt.Sprintf("/%d+%d", claim.Span.Offset, claim.Span.Length)
		}
		if seen[key] || len(claims) == maxEmittedClaims {
			return
		}
		seen[key] = true
		claims = append(claims, claim)
	}
	for i := 0; i < len(output); i++ {
		if output[i] != '{' {
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(output[i:]))
		decoder.UseNumber()
		var decoded any
		if decoder.Decode(&decoded) != nil {
			continue
		}
		walkEmitted(decoded, add)
		i += int(decoder.InputOffset()) - 1
	}
	return claims
}

func walkEmitted(v any, add func(core.EmittedSourceClaim)) {
	switch item := v.(type) {
	case []any:
		for _, child := range item {
			walkEmitted(child, add)
		}
	case map[string]any:
		if ref, ok := emittedRef(item); ok {
			if body, ok := item["body"].(string); ok && body != "" {
				add(core.EmittedSourceClaim{Ref: ref, SHA256: digestText(body)})
			}
		}
		if span, ok := item["span"].(map[string]any); ok {
			ref, ok := emittedRef(item)
			if !ok {
				if selection, isMap := item["selection"].(map[string]any); isMap {
					if record, isMap := selection["record"].(map[string]any); isMap {
						ref, ok = emittedRef(record)
					}
				}
			}
			if !ok {
				if record, isMap := item["record"].(map[string]any); isMap {
					ref, ok = emittedRef(record)
				}
			}
			if ok {
				if claim, ok := emittedSpan(ref, span); ok {
					add(claim)
				}
			}
		}
		for _, child := range item {
			walkEmitted(child, add)
		}
	}
}

func emittedRef(item map[string]any) (core.RecordVersionRef, bool) {
	id, ok := item["record_id"].(string)
	if !ok {
		return core.RecordVersionRef{}, false
	}
	if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
		return core.RecordVersionRef{}, false
	}
	number, ok := item["version"].(json.Number)
	if !ok {
		return core.RecordVersionRef{}, false
	}
	version, err := number.Int64()
	if err != nil || version < 1 || version > 1<<31-1 {
		return core.RecordVersionRef{}, false
	}
	return core.RecordVersionRef{RecordID: id, Version: int(version)}, true
}

func emittedSpan(ref core.RecordVersionRef, span map[string]any) (core.EmittedSourceClaim, bool) {
	body, ok := span["body"].(string)
	if !ok || body == "" || !utf8.ValidString(body) {
		return core.EmittedSourceClaim{}, false
	}
	offsetNumber, ok := span["offset"].(json.Number)
	if !ok {
		return core.EmittedSourceClaim{}, false
	}
	endNumber, ok := span["end"].(json.Number)
	if !ok {
		return core.EmittedSourceClaim{}, false
	}
	offset, err := offsetNumber.Int64()
	if err != nil {
		return core.EmittedSourceClaim{}, false
	}
	end, err := endNumber.Int64()
	if err != nil || offset < 0 || offset >= 65536 || end-offset != int64(len(body)) || len(body) > 65536 {
		return core.EmittedSourceClaim{}, false
	}
	return core.EmittedSourceClaim{Ref: ref, SHA256: digestText(body), Span: &core.ByteSpanRequest{Offset: int(offset), Length: len(body)}}, true
}

// outputReachesModel reports whether the host delivers this hook's output to
// its model. The Hermes plugin runs SessionStart (startup and compact) but
// discards that output, so recording it would claim a delivery that never
// happened.
func outputReachesModel(config, event *value.Value) bool {
	return !(value.SameText(config.Get("harness"), "hermes") && value.SameText(event.Get("hook_event_name"), "SessionStart"))
}

func digestText(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func pendingEmittedClaims(state *value.Value) []core.EmittedSourceClaim {
	stored := state.Get(pendingEmittedKey)
	if stored == nil || stored.Kind != value.Array {
		return nil
	}
	raw, err := encoded(stored, false)
	if err != nil {
		return nil
	}
	var claims []core.EmittedSourceClaim
	if json.Unmarshal(raw, &claims) != nil {
		return nil
	}
	return claims
}

// recordEmittedSources records claims of an output the hook has committed,
// together with any claims journaled before the session registered, and
// reports whether state changed. Capture is best effort: a refusal or a
// transport failure never fails the hook and never journals new claims; only
// an explicit "no registered session yet" keeps them for the next boundary.
func recordEmittedSources(ctx context.Context, client *memoryclient.Client, state *value.Value, fresh []core.EmittedSourceClaim) bool {
	pending := pendingEmittedClaims(state)
	claims := []core.EmittedSourceClaim{}
	seen := map[string]bool{}
	for _, claim := range append(append([]core.EmittedSourceClaim{}, pending...), fresh...) {
		raw, err := json.Marshal(claim)
		if err != nil || seen[string(raw)] || len(claims) == maxEmittedClaims {
			continue
		}
		seen[string(raw)] = true
		claims = append(claims, claim)
	}
	hadPending := state.Get(pendingEmittedKey) != nil
	if len(claims) == 0 {
		if hadPending {
			state.Members = state.Without(pendingEmittedKey).Members
		}
		return hadPending
	}
	result, err := client.RecordEmitted(ctx, sourceInventorySession(state), claims)
	switch {
	case err == nil && result.Available:
		if hadPending {
			state.Members = state.Without(pendingEmittedKey).Members
		}
		return hadPending
	case err == nil && result.Reason == "inventory_unavailable_no_session":
		journal, err := decoded(claims)
		if err != nil {
			return false
		}
		state.Set(pendingEmittedKey, journal)
		return true
	default:
		return false
	}
}
