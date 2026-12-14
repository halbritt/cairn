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

// Client evidence is a Claude Code session transcript (JSONL) from the recall
// home. It earns client_seen only when it is one coherent, fresh session in the
// recall project in which the client itself ran a successful cairn_search and
// then a cairn_pull with pull_arguments taken from that search. Anything
// ambiguous is refused rather than credited: incoherent roles, misplaced or
// unpaired tool blocks, missing cwd or session, out-of-order timestamps, or the
// record ID or value reaching the session through any channel other than a
// Cairn tool result.

type clientEvidenceSummary struct {
	SessionID   string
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
	if !within(claudeProjectsDir(receipt.Home), absolute) {
		return nil, errors.New("the transcript is not inside the recall home's projects directory " + claudeProjectsDir(receipt.Home))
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
	var summary clientEvidenceSummary
	if path == "" || receipt.Client != "claude" {
		return summary, errors.New("no supported client evidence")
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
		case item.Cwd != receipt.Project:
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
				results := resultValues(block.Content)
				switch name {
				case "cairn_search":
					summary.Searches++
					for _, result := range results {
						collectKey(result, "pull_arguments", &pullArguments, 0)
					}
				case "cairn_pull":
					linked := false
					for _, offered := range pullArguments {
						if reflect.DeepEqual(offered, call.input) {
							linked = true
						}
					}
					if !linked {
						continue
					}
					summary.LinkedPull = true
					for _, result := range results {
						if holdsRecord(result, challenge, 0) {
							summary.WholePull = true
						}
					}
				}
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
