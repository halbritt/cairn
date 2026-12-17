package mcpapi

import (
	"context"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/halbritt/cairn/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ConfigureSessionIdentity reads the serving process's environment. Call it
// at launch, never while rendering a command for another process.
func (c *Config) ConfigureSessionIdentity(defaultStateRoot func() string) {
	if c.CodexThread {
		return
	}
	if c.NativeSessionID == "" {
		var native string
		switch c.ClientHarness {
		case "", "claude":
			native = os.Getenv("CLAUDE_CODE_SESSION_ID")
		case "muse":
			native = os.Getenv("MUSE_SESSION_ID")
		}
		valid := validSessionID(native, 256)
		if c.ClientHarness == "" {
			// Preserve validation of existing unlabelled launchers. Messaging's
			// fixed ID is checked by Config.Validate before the server starts.
			valid = c.Messaging || (len(native) <= 256 && utf8.ValidString(native) && !strings.ContainsFunc(native, unicode.IsControl))
		}
		if native != "" && valid {
			if c.Messaging {
				c.NativeSessionID = native
			} else {
				c.WriterNativeSessionID = native
			}
		}
	}
	if defaultStateRoot != nil && c.Messaging && c.usesHostProcessIdentity() && c.CoordinationStateRoot == "" &&
		(c.ClientHarness == "agy" || c.NativeSessionID == "") {
		c.CoordinationStateRoot = defaultStateRoot()
	}
}

func (c Config) usesHostProcessIdentity() bool {
	return c.ClientHarness == "" || c.ClientHarness == "agy"
}

// resolveSessionIdentity picks one source for a tool call. The registered
// instance is available when a host-process match already bound the execution.
// Memory attribution can also name an ended conversation so the store can fence
// it. Messaging always needs an online execution.
func (t messagingTools) resolveSessionIdentity(ctx context.Context, request *mcp.CallToolRequest, forMemory bool) (string, *core.AgentInstance, error) {
	c := t.config
	switch {
	case c.ClientHarness == "codex" || c.CodexThread:
		return sessionIDFromMeta(request, "threadId", 240), nil, nil
	case c.ClientHarness == "opencode":
		return sessionIDFromMeta(request, "ai.opencode/sessionID", 256), nil, nil
	case c.ClientHarness == "hermes":
		return "", nil, nil
	case c.ClientHarness != "agy":
		if c.NativeSessionID != "" {
			return c.NativeSessionID, nil, nil
		}
		if forMemory && c.WriterNativeSessionID != "" {
			return c.WriterNativeSessionID, nil, nil
		}
	}
	if !c.usesHostProcessIdentity() || c.CoordinationStateRoot == "" || t.client == nil {
		return "", nil, nil
	}
	_, registered, err := t.selfByHostProcess(ctx)
	if err == nil {
		return registered.NativeSessionID, registered, nil
	}
	if !forMemory || core.Code(err) != "IDENTITY_UNKNOWN" {
		return "", nil, err
	}
	native, err := t.hostConversation(ctx)
	if err == nil && (len(native) > 256 || strings.ContainsFunc(native, unicode.IsControl)) {
		return "", nil, messagingError("IDENTITY_UNKNOWN", "the coordination state of this host process names no usable conversation; this memory write cannot name its writer")
	}
	return native, nil, err
}

func sessionIDFromMeta(request *mcp.CallToolRequest, key string, maxBytes int) string {
	if request == nil || request.Params == nil {
		return ""
	}
	native, _ := request.Params.Meta[key].(string)
	if !validSessionID(native, maxBytes) {
		return ""
	}
	return native
}

func validSessionID(native string, maxBytes int) bool {
	return native != "" && native != "*" && len(native) <= maxBytes && utf8.ValidString(native) &&
		!strings.ContainsFunc(native, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}
