package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"
)

// Client evidence is a Claude Code session transcript (JSONL) or a Codex
// rollout transcript (JSONL) from the recall home. It earns client_seen only
// when it is one coherent, fresh session (matching the recall project when set)
// in which the client itself ran a successful cairn_search and then a cairn_pull
// with pull_arguments taken from that search. Anything ambiguous is refused
// rather than credited: incoherent roles, misplaced or unpaired tool blocks,
// missing cwd or session, out-of-order timestamps, or the record ID or value
// reaching the session through any channel other than a Cairn tool result.

type clientEvidenceSummary struct {
	SessionID   string
	Project     string
	ToolResults int
	Searches    int
	LinkedPull  bool
	WholePull   bool
}

func claudeProjectsDir(home string) string {
	if user, err := os.UserHomeDir(); err == nil && filepath.Clean(user) == home {
		return filepath.Join(home, ".claude", "projects")
	}
	return filepath.Join(home, "projects")
}

func codexSessionsDir(home string) string {
	return filepath.Join(home, "sessions")
}

type evidenceCall struct {
	name     string
	input    any
	at       time.Time
	answered bool
}

// Block types Claude Code writes for each role. Anything else is refused.
var (
	assistantBlockTypes = map[string]bool{"text": true, "thinking": true, "redacted_thinking": true, "tool_use": true}
	userBlockTypes      = map[string]bool{"text": true, "image": true, "tool_result": true}
)

func readEvidenceFile(receipt connectReceipt, path string) ([]byte, error) {
	absolute, err := connectAbsolute("--client-evidence", path)
	if err != nil {
		return nil, err
	}
	expectedDir, label := claudeProjectsDir(receipt.Home), "projects directory "
	if receipt.Client == "codex" {
		expectedDir, label = codexSessionsDir(receipt.Home), "sessions directory "
	}
	if !within(expectedDir, absolute) {
		return nil, errors.New("the transcript is not inside the recall home's " + label + expectedDir)
	}
	if err := connectNoSymlinkPath("--client-evidence", absolute); err != nil {
		return nil, err
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return nil, err
	}
	stat, owned := ownedStat(info)
	if !owned || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || stat.Nlink != 1 {
		return nil, errors.New("the transcript must be a single-link regular file owned by the current user that others cannot write")
	}
	return readInspectedFile("client evidence", absolute, stat, 64<<20)
}

func clientEvidence(receipt connectReceipt, challenge connectChallenge, answer connectAnswer, path string) (clientEvidenceSummary, error) {
	return clientEvidenceBound(receipt, challenge, answer, path, receipt.Project, "")
}

func evidenceMatchesSessionFile(client, path, sessionID string) bool {
	base := filepath.Base(path)
	if base == sessionID+".jsonl" {
		return true
	}
	return client == "codex" && strings.HasSuffix(base, "-"+sessionID+".jsonl")
}

func clientEvidenceBound(receipt connectReceipt, challenge connectChallenge, answer connectAnswer, path, expectedProject, expectedSessionID string) (clientEvidenceSummary, error) {
	var summary clientEvidenceSummary
	if path == "" || (receipt.Client != "claude" && receipt.Client != "codex") {
		return summary, errors.New("no supported client evidence")
	}
	if expectedProject == "" {
		return summary, errors.New("no recall project was pinned on the receipt or --project")
	}
	if expectedSessionID != "" && !evidenceMatchesSessionFile(receipt.Client, path, expectedSessionID) {
		return summary, errors.New("transcript file name does not match --session-id " + expectedSessionID)
	}
	data, err := readEvidenceFile(receipt, path)
	if err != nil {
		return summary, err
	}
	value := ""
	if answer.Value != "" && sha256Hex([]byte(answer.Value)) == challenge.ValueSHA256 {
		value = answer.Value
	}
	holdsID := func(raw []byte) bool { return bytes.Contains(raw, []byte(challenge.RecordID)) }
	holdsValue := func(raw []byte) bool { return value != "" && bytes.Contains(raw, []byte(value)) }
	if receipt.Client == "codex" {
		summary, err = codexClientEvidence(challenge, data, expectedProject, holdsID, holdsValue)
	} else {
		summary, err = claudeClientEvidence(challenge, data, expectedProject, holdsID, holdsValue)
	}
	if err != nil {
		return summary, err
	}
	if expectedSessionID != "" && summary.SessionID != expectedSessionID {
		return summary, errors.New("transcript session ID " + summary.SessionID + " does not match --session-id " + expectedSessionID)
	}
	summary.Project = expectedProject
	return summary, nil
}

func claudeClientEvidence(challenge connectChallenge, data []byte, expectedProject string, holdsID, holdsValue func([]byte) bool) (clientEvidenceSummary, error) {
	var summary clientEvidenceSummary
	calls := map[string]*evidenceCall{}
	var pullArguments []any
	var session string
	var last time.Time
	messages := 0
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 1<<20), 32<<20)
	for line := 1; scanner.Scan(); line++ {
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		where := fmt.Sprintf("transcript line %d: ", line)
		var item struct {
			Type      string          `json:"type"`
			Timestamp string          `json:"timestamp"`
			SessionID string          `json:"sessionId"`
			Cwd       string          `json:"cwd"`
			Message   json.RawMessage `json:"message"`
		}
		if json.Unmarshal(raw, &item) != nil {
			return summary, errors.New(where + "not a JSON object")
		}
		if item.Type != "user" && item.Type != "assistant" {
			if len(item.Message) > 0 {
				return summary, errors.New(where + "entry type " + fmt.Sprintf("%q", item.Type) + " carries a message; refused as ambiguous")
			}
			if holdsID(raw) || holdsValue(raw) {
				return summary, errors.New(where + "a non-message entry contains the record ID or value")
			}
			continue
		}
		messages++
		at, err := time.Parse(time.RFC3339Nano, item.Timestamp)
		switch {
		case err != nil:
			return summary, errors.New(where + "message has no valid timestamp")
		case at.Before(challenge.OpenedAt):
			return summary, errors.New(where + "the session has messages from before the challenge opened; use a new session")
		case at.Before(last):
			return summary, errors.New(where + "timestamps go backwards")
		case item.SessionID == "":
			return summary, errors.New(where + "message has no session ID")
		case session != "" && item.SessionID != session:
			return summary, errors.New(where + "the transcript must hold exactly one session")
		case item.Cwd == "":
			return summary, errors.New(where + "message has no cwd")
		case item.Cwd != expectedProject:
			return summary, errors.New(where + "the session ran in " + item.Cwd + ", not the recall project")
		}
		last, session = at, item.SessionID
		var message struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(item.Message, &message) != nil || message.Role != item.Type || len(message.Content) == 0 {
			return summary, errors.New(where + "message role does not match the entry type")
		}
		var text string
		if json.Unmarshal(message.Content, &text) == nil {
			if item.Type == "user" && (holdsID(message.Content) || holdsValue(message.Content)) {
				return summary, errors.New(where + "a user message already contained the record ID or value")
			}
			if item.Type == "assistant" && earlyAnswer(message.Content, summary, holdsID, holdsValue) {
				return summary, errors.New(where + "the assistant stated the record ID or value before Cairn returned it")
			}
			continue
		}
		var blocks []json.RawMessage
		if json.Unmarshal(message.Content, &blocks) != nil {
			return summary, errors.New(where + "message content is neither text nor a block list")
		}
		for _, rawBlock := range blocks {
			var block struct {
				Type      string          `json:"type"`
				ID        string          `json:"id"`
				Name      string          `json:"name"`
				Input     json.RawMessage `json:"input"`
				ToolUseID string          `json:"tool_use_id"`
				Content   json.RawMessage `json:"content"`
				IsError   bool            `json:"is_error"`
			}
			if json.Unmarshal(rawBlock, &block) != nil {
				return summary, errors.New(where + "a content block is not an object")
			}
			allowed := assistantBlockTypes
			if item.Type == "user" {
				allowed = userBlockTypes
			}
			if !allowed[block.Type] {
				return summary, errors.New(where + item.Type + " message carries a " + fmt.Sprintf("%q", block.Type) + " block; refused as ambiguous")
			}
			switch {
			case block.Type == "tool_use":
				if block.ID == "" || block.Name == "" || calls[block.ID] != nil {
					return summary, errors.New(where + "tool call without a unique id and name")
				}
				var input any
				if len(block.Input) > 0 && json.Unmarshal(block.Input, &input) != nil {
					return summary, errors.New(where + "tool call input is not JSON")
				}
				if earlyAnswer(block.Input, summary, holdsID, holdsValue) {
					return summary, errors.New(where + "a tool call carried the record ID or value before Cairn returned it")
				}
				calls[block.ID] = &evidenceCall{name: block.Name, input: input, at: at}
			case block.Type == "tool_result":
				call := calls[block.ToolUseID]
				if call == nil || call.answered {
					return summary, errors.New(where + "tool result without exactly one earlier matching call")
				}
				call.answered = true
				name, isCairn := strings.CutPrefix(call.name, "mcp__cairn__")
				if !isCairn {
					if holdsID(block.Content) || holdsValue(block.Content) {
						return summary, errors.New(where + "the record ID or value arrived through " + call.name + ", not Cairn")
					}
					continue
				}
				if block.IsError {
					continue
				}
				summary.ToolResults++
				recordCairnResult(&summary, &pullArguments, name, call.input, resultValues(block.Content), challenge)
			default:
				if item.Type == "user" && (holdsID(rawBlock) || holdsValue(rawBlock)) {
					return summary, errors.New(where + "a user message already contained the record ID or value")
				}
				if item.Type == "assistant" && earlyAnswer(rawBlock, summary, holdsID, holdsValue) {
					return summary, errors.New(where + "the assistant stated the record ID or value before Cairn returned it")
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return summary, err
	}
	switch {
	case messages == 0:
		return summary, errors.New("the transcript holds no messages")
	case summary.Searches == 0:
		return summary, errors.New("the session has no successful cairn_search")
	case !summary.LinkedPull:
		return summary, errors.New("no successful cairn_pull used pull_arguments returned by an earlier successful cairn_search")
	}
	summary.SessionID = session
	return summary, nil
}

// earlyAnswer reports assistant text or tool input that holds the record ID
// before any successful Cairn result, or the value before the whole pull.
func earlyAnswer(raw []byte, summary clientEvidenceSummary, holdsID, holdsValue func([]byte) bool) bool {
	return (summary.ToolResults == 0 && holdsID(raw)) || (!summary.WholePull && holdsValue(raw))
}

// resultValues decodes the JSON text parts of a tool result.
func resultValues(content json.RawMessage) []any {
	texts := []string{}
	var single string
	if json.Unmarshal(content, &single) == nil {
		texts = append(texts, single)
	} else {
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(content, &parts) == nil {
			for _, part := range parts {
				if part.Type == "text" {
					texts = append(texts, part.Text)
				}
			}
		}
	}
	values := []any{}
	for _, text := range texts {
		var value any
		if json.Unmarshal([]byte(text), &value) == nil {
			values = append(values, value)
		}
	}
	return values
}

func collectKey(value any, key string, out *[]any, depth int) {
	if depth > 16 {
		return
	}
	switch typed := value.(type) {
	case map[string]any:
		for k, child := range typed {
			if k == key {
				*out = append(*out, child)
			}
			collectKey(child, key, out, depth+1)
		}
	case []any:
		for _, child := range typed {
			collectKey(child, key, out, depth+1)
		}
	}
}

// holdsRecord looks for the challenge record with its exact version and
// complete body.
func holdsRecord(value any, challenge connectChallenge, depth int) bool {
	if depth > 12 {
		return false
	}
	switch typed := value.(type) {
	case map[string]any:
		id, _ := typed["record_id"].(string)
		version, _ := typed["version"].(float64)
		body, _ := typed["body"].(string)
		if id == challenge.RecordID && int(version) == challenge.Version && sha256Hex([]byte(body)) == challenge.BodySHA256 {
			return true
		}
		for _, child := range typed {
			if holdsRecord(child, challenge, depth+1) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if holdsRecord(child, challenge, depth+1) {
				return true
			}
		}
	}
	return false
}

func recordCairnResult(summary *clientEvidenceSummary, pullArguments *[]any, name string, input any, results []any, challenge connectChallenge) {
	switch name {
	case "cairn_search":
		summary.Searches++
		for _, result := range results {
			collectKey(result, "pull_arguments", pullArguments, 0)
		}
	case "cairn_pull":
		linked := false
		for _, offered := range *pullArguments {
			if reflect.DeepEqual(offered, input) {
				linked = true
			}
		}
		if !linked {
			return
		}
		summary.LinkedPull = true
		for _, result := range results {
			if holdsRecord(result, challenge, 0) {
				summary.WholePull = true
			}
		}
	}
}

func codexCairnToolName(namespace, name string) (string, bool) {
	if namespace != "" {
		ns := strings.TrimSuffix(namespace, "__")
		if ns == "mcp__cairn" {
			return strings.TrimPrefix(name, "mcp__cairn__"), true
		}
		return ns + "__" + name, false
	}
	short, ok := strings.CutPrefix(name, "mcp__cairn__")
	if ok {
		return short, true
	}
	return name, false
}

func codexDecodeArguments(raw json.RawMessage) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	var asString string
	if json.Unmarshal(trimmed, &asString) == nil {
		trimmed = bytes.TrimSpace([]byte(asString))
		if len(trimmed) == 0 {
			return nil, nil
		}
	}
	var decoded any
	if err := json.Unmarshal(trimmed, &decoded); err != nil {
		return nil, err
	}
	return decoded, nil
}

func codexOutputValues(raw json.RawMessage) ([]any, bool) {
	var wrapper struct {
		Output  json.RawMessage `json:"output"`
		Content json.RawMessage `json:"content"`
		IsError bool            `json:"isError"`
		IsErr2  bool            `json:"is_error"`
		Success *bool           `json:"success"`
	}
	if json.Unmarshal(raw, &wrapper) == nil && (len(wrapper.Output) > 0 || len(wrapper.Content) > 0 || wrapper.IsError || wrapper.IsErr2 || wrapper.Success != nil) {
		if wrapper.IsError || wrapper.IsErr2 || (wrapper.Success != nil && !*wrapper.Success) {
			return nil, true
		}
		if len(wrapper.Output) > 0 {
			if values, isErr := codexOutputValues(wrapper.Output); isErr || len(values) > 0 {
				return values, isErr
			}
		}
		if len(wrapper.Content) > 0 {
			if values, isErr := codexOutputValues(wrapper.Content); isErr || len(values) > 0 {
				return values, isErr
			}
		}
	}
	var asString string
	if json.Unmarshal(raw, &asString) == nil {
		var nested any
		if json.Unmarshal([]byte(asString), &nested) == nil {
			if m, ok := nested.(map[string]any); ok {
				if isErr, _ := m["isError"].(bool); isErr {
					return nil, true
				}
				if isErr, _ := m["is_error"].(bool); isErr {
					return nil, true
				}
				if okFlag, exists := m["success"].(bool); exists && !okFlag {
					return nil, true
				}
				if content, exists := m["content"]; exists {
					if encoded, err := json.Marshal(content); err == nil {
						if values, isErr := codexOutputValues(encoded); len(values) > 0 || isErr {
							return append([]any{nested}, values...), isErr
						}
					}
				}
			}
			return []any{nested}, false
		}
		return nil, false
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		values := []any{}
		for _, part := range parts {
			if part.Type == "text" || part.Type == "input_text" || part.Type == "output_text" {
				var value any
				if json.Unmarshal([]byte(part.Text), &value) == nil {
					values = append(values, value)
				}
			}
		}
		return values, false
	}
	var direct any
	if json.Unmarshal(raw, &direct) == nil {
		return []any{direct}, false
	}
	return nil, false
}

func codexCheckMessageBlocks(where, role string, content json.RawMessage, summary clientEvidenceSummary, holdsID, holdsValue func([]byte) bool) error {
	if role != "user" && role != "developer" && role != "assistant" {
		return errors.New(where + "message role " + fmt.Sprintf("%q", role) + " refused as ambiguous")
	}
	check := func(raw []byte) error {
		if role != "assistant" && (holdsID(raw) || holdsValue(raw)) {
			return errors.New(where + "a " + role + " message already contained the record ID or value")
		}
		if role == "assistant" && earlyAnswer(raw, summary, holdsID, holdsValue) {
			return errors.New(where + "the assistant stated the record ID or value before Cairn returned it")
		}
		return nil
	}
	var text string
	if json.Unmarshal(content, &text) == nil {
		return check(content)
	}
	var blocks []json.RawMessage
	if json.Unmarshal(content, &blocks) != nil {
		return errors.New(where + "message content is neither text nor a block list")
	}
	for _, rawBlock := range blocks {
		var block struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(rawBlock, &block) != nil {
			return errors.New(where + "a content block is not an object")
		}
		switch block.Type {
		case "text", "input_text", "output_text", "input_image", "image":
		default:
			return errors.New(where + role + " message carries a " + fmt.Sprintf("%q", block.Type) + " block; refused as ambiguous")
		}
		if err := check(rawBlock); err != nil {
			return err
		}
	}
	return nil
}

func codexClientEvidence(challenge connectChallenge, data []byte, expectedProject string, holdsID, holdsValue func([]byte) bool) (clientEvidenceSummary, error) {
	var summary clientEvidenceSummary
	calls := map[string]*evidenceCall{}
	var pullArguments []any
	var session, sessionCwd string
	var last time.Time
	var hasMeta, sawCwd bool
	messages := 0
	checkCwd := func(where, cwd string) error {
		if cwd == "" {
			return nil
		}
		if sessionCwd != "" && cwd != sessionCwd {
			return errors.New(where + "the rollout transcript changed cwd")
		}
		if cwd != expectedProject {
			return errors.New(where + "the session ran in " + cwd + ", not the recall project")
		}
		sessionCwd, sawCwd = cwd, true
		return nil
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 1<<20), 32<<20)
	for line := 1; scanner.Scan(); line++ {
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		where := fmt.Sprintf("transcript line %d: ", line)
		var entry struct {
			Timestamp string          `json:"timestamp"`
			Type      string          `json:"type"`
			Payload   json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(raw, &entry) != nil {
			return summary, errors.New(where + "not a JSON object")
		}
		at, err := time.Parse(time.RFC3339Nano, entry.Timestamp)
		switch {
		case err != nil:
			return summary, errors.New(where + "entry has no valid timestamp")
		case at.Before(challenge.OpenedAt):
			return summary, errors.New(where + "the session has entries from before the challenge opened; use a new session")
		case at.Before(last):
			return summary, errors.New(where + "timestamps go backwards")
		}
		last = at
		switch entry.Type {
		case "session_meta":
			var meta struct {
				ID        string `json:"id"`
				SessionID string `json:"session_id"`
				Timestamp string `json:"timestamp"`
				Cwd       string `json:"cwd"`
			}
			if json.Unmarshal(entry.Payload, &meta) != nil {
				return summary, errors.New(where + "invalid session_meta payload")
			}
			if holdsID(entry.Payload) || holdsValue(entry.Payload) {
				return summary, errors.New(where + "session_meta contains the record ID or value")
			}
			if meta.Timestamp != "" {
				metaAt, err := time.Parse(time.RFC3339Nano, meta.Timestamp)
				if err != nil || metaAt.Before(challenge.OpenedAt) {
					return summary, errors.New(where + "session_meta timestamp precedes the challenge")
				}
			}
			sid := meta.ID
			if sid == "" {
				sid = meta.SessionID
			}
			if sid == "" {
				return summary, errors.New(where + "session_meta has no session ID")
			}
			if session != "" && sid != session {
				return summary, errors.New(where + "the transcript must hold exactly one session")
			}
			if err := checkCwd(where, meta.Cwd); err != nil {
				return summary, err
			}
			session, hasMeta = sid, true
		case "turn_context":
			var ctx struct {
				Cwd string `json:"cwd"`
			}
			if json.Unmarshal(entry.Payload, &ctx) != nil {
				return summary, errors.New(where + "invalid turn_context payload")
			}
			if holdsID(entry.Payload) || holdsValue(entry.Payload) {
				return summary, errors.New(where + "turn_context contains the record ID or value")
			}
			if err := checkCwd(where, ctx.Cwd); err != nil {
				return summary, err
			}
		default:
			if err := codexEntryEvidence(where, entry.Type, entry.Payload, at, challenge, calls, &summary, &pullArguments, &messages, holdsID, holdsValue); err != nil {
				return summary, err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return summary, err
	}
	switch {
	case !hasMeta:
		return summary, errors.New("the rollout transcript has no session_meta")
	case !sawCwd:
		return summary, errors.New("the rollout transcript has no cwd")
	case messages == 0:
		return summary, errors.New("the transcript holds no messages")
	case summary.Searches == 0:
		return summary, errors.New("the session has no successful cairn_search")
	case !summary.LinkedPull:
		return summary, errors.New("no successful cairn_pull used pull_arguments returned by an earlier successful cairn_search")
	}
	summary.SessionID = session
	return summary, nil
}

func codexEntryEvidence(where, entryType string, payload json.RawMessage, at time.Time, challenge connectChallenge, calls map[string]*evidenceCall, summary *clientEvidenceSummary, pullArguments *[]any, messages *int, holdsID, holdsValue func([]byte) bool) error {
	switch entryType {
	case "event_msg":
		var evt struct {
			Type       string `json:"type"`
			Server     string `json:"server"`
			Invocation struct {
				Server string `json:"server"`
			} `json:"invocation"`
		}
		if json.Unmarshal(payload, &evt) != nil || evt.Type == "" {
			return errors.New(where + "invalid event_msg payload")
		}
		switch evt.Type {
		case "agent_message", "task_complete", "agent_reasoning":
			if earlyAnswer(payload, *summary, holdsID, holdsValue) {
				return errors.New(where + "an event message stated the record ID or value before Cairn returned it")
			}
		case "mcp_tool_call_end":
			server := evt.Invocation.Server
			if server == "" {
				server = evt.Server
			}
			if server == "cairn" {
				if earlyAnswer(payload, *summary, holdsID, holdsValue) {
					return errors.New(where + "an event message stated the record ID or value before Cairn returned it")
				}
			} else if holdsID(payload) || holdsValue(payload) {
				return errors.New(where + "a non-cairn mcp_tool_call_end contains the record ID or value")
			}
		default:
			if holdsID(payload) || holdsValue(payload) {
				return errors.New(where + "a non-answer event contains the record ID or value")
			}
		}
		return nil
	case "token_usage_record", "world_state", "compacted":
		if holdsID(payload) || holdsValue(payload) {
			return errors.New(where + "a metadata entry contains the record ID or value")
		}
		return nil
	case "response_item":
	default:
		return errors.New(where + "entry type " + fmt.Sprintf("%q", entryType) + " refused as ambiguous")
	}
	var item struct {
		Type      string          `json:"type"`
		Role      string          `json:"role"`
		Content   json.RawMessage `json:"content"`
		CallID    string          `json:"call_id"`
		Namespace string          `json:"namespace"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Input     json.RawMessage `json:"input"`
		Output    json.RawMessage `json:"output"`
	}
	if json.Unmarshal(payload, &item) != nil {
		return errors.New(where + "invalid response_item payload")
	}
	switch item.Type {
	case "message":
		*messages++
		return codexCheckMessageBlocks(where, item.Role, item.Content, *summary, holdsID, holdsValue)
	case "function_call":
		if item.CallID == "" || item.Name == "" || calls[item.CallID] != nil {
			return errors.New(where + "tool call without a unique id and name")
		}
		input, err := codexDecodeArguments(item.Arguments)
		if err != nil {
			return errors.New(where + "tool call arguments are not JSON")
		}
		if earlyAnswer(item.Arguments, *summary, holdsID, holdsValue) {
			return errors.New(where + "a tool call carried the record ID or value before Cairn returned it")
		}
		short, isCairn := codexCairnToolName(item.Namespace, item.Name)
		recordedName := short
		if isCairn {
			recordedName = "mcp__cairn__" + short
		}
		calls[item.CallID] = &evidenceCall{name: recordedName, input: input, at: at}
	case "function_call_output":
		call := calls[item.CallID]
		if call == nil || call.answered {
			return errors.New(where + "tool output without exactly one earlier matching call")
		}
		call.answered = true
		name, isCairn := strings.CutPrefix(call.name, "mcp__cairn__")
		if !isCairn {
			if holdsID(item.Output) || holdsValue(item.Output) {
				return errors.New(where + "the record ID or value arrived through " + call.name + ", not Cairn")
			}
			return nil
		}
		results, isErr := codexOutputValues(item.Output)
		if isErr {
			return nil
		}
		summary.ToolResults++
		recordCairnResult(summary, pullArguments, name, call.input, results, challenge)
	case "custom_tool_call":
		if item.CallID == "" || item.Name == "" || calls[item.CallID] != nil {
			return errors.New(where + "custom tool call without a unique id and name")
		}
		if earlyAnswer(payload, *summary, holdsID, holdsValue) {
			return errors.New(where + "a tool call carried the record ID or value before Cairn returned it")
		}
		calls[item.CallID] = &evidenceCall{name: item.Name, at: at}
	case "custom_tool_call_output":
		call := calls[item.CallID]
		if call == nil || call.answered {
			return errors.New(where + "custom tool output without exactly one earlier matching call")
		}
		call.answered = true
		if holdsID(item.Output) || holdsValue(item.Output) {
			return errors.New(where + "the record ID or value arrived through " + call.name + ", not Cairn")
		}
	case "reasoning":
		if earlyAnswer(payload, *summary, holdsID, holdsValue) {
			return errors.New(where + "reasoning stated the record ID or value before Cairn returned it")
		}
	default:
		return errors.New(where + "response_item type " + fmt.Sprintf("%q", item.Type) + " refused as ambiguous")
	}
	return nil
}
