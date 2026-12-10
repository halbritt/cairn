package coordination

import (
	"strings"
	"testing"
)

func TestDisplayOnlyCuesEnabledSwitches(t *testing.T) {
	cli := &CLI{LookupEnv: func(string) (string, bool) { return "", false }}
	if !cli.displayOnlyCuesEnabled(nativeMap()) {
		t.Fatal("default should be enabled")
	}
	if cli.displayOnlyCuesEnabled(nativeMap("display_only_cues", false)) {
		t.Fatal("config false should disable")
	}
	if !cli.displayOnlyCuesEnabled(nativeMap("display_only_cues", true)) {
		t.Fatal("config true should enable")
	}
	for _, off := range []string{"0", "false", "NO", "off"} {
		cli.LookupEnv = func(k string) (string, bool) {
			if k == "CAIRN_DISPLAY_ONLY_CUES" {
				return off, true
			}
			return "", false
		}
		if cli.displayOnlyCuesEnabled(nativeMap("display_only_cues", true)) {
			t.Fatalf("env %q should disable", off)
		}
	}
}

func TestValidateConfigDisplayOnlyCues(t *testing.T) {
	cfg := nativeMap("cairn", "/bin/cairn", "socket", "/tmp/s", "token_file", "/tmp/t", "state_dir", "/tmp/st",
		"harness", "claude", "repo", "r", "binding", "b", "display_only_cues", true)
	if _, err := ValidateConfig(cfg); err != nil {
		t.Fatalf("bool accepted: %v", err)
	}
	cfg.Set("display_only_cues", nativeMap())
	// nativeMap value above replaces with object via Set of *value.Value
	if _, err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "display_only_cues requires a boolean") {
		t.Fatalf("non-bool should fail, got %v", err)
	}
}

func TestInboxDisplayCueText(t *testing.T) {
	cli := &CLI{}
	pending := nativeMap("requests", 1, "notices", 2, "responses", 0, "truncated", false)
	agent := nativeMap("display_name", "agent-9\x1b[31m")
	got := cli.InboxDisplayCueText(pending, agent)
	want := "Cairn inbox: 1 request, 2 notices waiting for agent-9 (delivers at next turn boundary)."
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if strings.Contains(got, "inbox next") || strings.Contains(got, "drain") {
		t.Fatalf("display text must not carry model commands: %q", got)
	}
	if got := cli.InboxDisplayCueText(nativeMap("requests", 0, "notices", 0, "responses", 0), agent); got != "" {
		t.Fatalf("empty counts: %q", got)
	}
}

func TestCueIsSubagentEvent(t *testing.T) {
	if cueIsSubagentEvent(nativeMap("session_id", "s")) {
		t.Fatal("plain event is not subagent")
	}
	for _, key := range []string{"agent_id", "agent_type", "parent_session_id"} {
		if !cueIsSubagentEvent(nativeMap(key, "x")) {
			t.Fatalf("%s should mark subagent", key)
		}
	}
	if cueIsSubagentEvent(nativeMap("agent_id", "")) {
		t.Fatal("empty marker is not subagent")
	}
}
