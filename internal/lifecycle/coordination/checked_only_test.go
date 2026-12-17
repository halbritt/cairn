package coordination

import (
	"testing"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

// Muse coordination is new: the unchecked config loader refuses it exactly as
// before Muse was supported, and only the receipt-checked entry admits it.
func TestUncheckedEntryStillRefusesMuse(t *testing.T) {
	config := func(harness string) *value.Value {
		return value.Mapping(
			value.Field("cairn", value.Text("/bin/cairn")), value.Field("socket", value.Text("/run/api.sock")),
			value.Field("token_file", value.Text("/etc/token")), value.Field("state_dir", value.Text("/var/state")),
			value.Field("harness", value.Text(harness)), value.Field("repo", value.Text("fixture:checked")),
			value.Field("binding", value.Text("fixture")),
		)
	}
	host := func(harness string) *Host {
		return &Host{ReadConfig: func(string) (*value.Value, error) { return config(harness), nil }}
	}
	if _, err := LoadConfig(host("muse"), "/cfg.json"); nativeCode(err) != "INVALID_CONFIG" || err.Error() == "" {
		t.Fatalf("unchecked Muse config: %v", err)
	}
	for _, harness := range []string{"claude", "codex", "agy", "opencode", "hermes"} {
		if _, err := LoadConfig(host(harness), "/cfg.json"); err != nil {
			t.Fatalf("unchecked %s config: %v", harness, err)
		}
	}
	if _, err := ValidateConfig(config("muse")); err != nil {
		t.Fatalf("the checked entry validates Muse: %v", err)
	}
}
