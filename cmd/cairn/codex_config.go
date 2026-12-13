package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

func writeCodexConfig(out io.Writer, args []string, executable string) error {
	f := flags("codex-config")
	o := mcpFlags(f)
	required := f.Bool("required", false, "require Cairn to connect before Codex starts")
	disableStartupUpdate := f.Bool("disable-startup-update-check", false, "emit root check_for_update_on_startup = false before [mcp_servers.cairn]")
	if err := parseHarnessFlags(f, args, out); err != nil {
		return err
	}
	if err := o.validate(f.NArg()); err != nil {
		return err
	}
	command, err := o.command(executable)
	if err != nil {
		return err
	}
	quoted, err := tomlStrings(command)
	if err != nil {
		return err
	}
	// The allowlist names exactly the tools this facade mode serves. A missing
	// name hides a shipped tool from Codex; an extra one names a tool the
	// facade does not serve.
	enabled, err := tomlStrings(o.toolNames())
	if err != nil {
		return err
	}
	prefix := ""
	if *disableStartupUpdate {
		prefix = "check_for_update_on_startup = false\n\n"
	}
	_, err = fmt.Fprintf(out, `%s[mcp_servers.cairn]
command = %s
args = [%s]
enabled_tools = [%s]
required = %t
startup_timeout_sec = 15
`, prefix, quoted[0], strings.Join(quoted[1:], ", "), strings.Join(enabled, ", "), *required)
	return err
}

// tomlStrings quotes values as TOML basic strings. JSON's string escapes also
// work in TOML basic strings. TOML additionally forbids a literal DEL
// character; Go quoting uses escapes such as \x7f that TOML 1.0 does not accept.
func tomlStrings(values []string) ([]string, error) {
	quoted := make([]string, len(values))
	for i, value := range values {
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		quoted[i] = strings.ReplaceAll(string(encoded), "\x7f", `\u007f`)
	}
	return quoted, nil
}
