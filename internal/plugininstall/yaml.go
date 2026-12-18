//go:build linux

package plugininstall

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

func yamlRoot(raw []byte) (*yaml.Node, error) {
	var node yaml.Node
	if err := yaml.Unmarshal(raw, &node); err != nil {
		return nil, err
	}
	if len(node.Content) == 0 {
		return &yaml.Node{Kind: yaml.MappingNode}, nil
	}
	root := node.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("Hermes configuration must be a mapping")
	}
	// Decode validates duplicate keys (the node decoder preserves them).
	var decoded map[string]any
	return root, root.Decode(&decoded)
}

func yamlMember(root *yaml.Node, name string) (*yaml.Node, *yaml.Node) {
	if root != nil && root.Kind == yaml.MappingNode {
		for i := 0; i < len(root.Content); i += 2 {
			if root.Content[i].Value == name {
				return root.Content[i], root.Content[i+1]
			}
		}
	}
	return nil, nil
}

// yamlInlineMember reports whether the top-level member name is a flow
// (inline) mapping such as `mcp_servers: {cairn: {...}}`.
func yamlInlineMember(raw []byte, name string) bool {
	root, err := yamlRoot(raw)
	if err != nil {
		return false
	}
	_, member := yamlMember(root, name)
	return member != nil && member.Kind == yaml.MappingNode && member.Style&yaml.FlowStyle != 0
}

func yamlLine(raw []byte, line int) int {
	at := 0
	for i := 1; i < line && at < len(raw); i++ {
		end := bytes.IndexByte(raw[at:], '\n')
		if end < 0 {
			return len(raw)
		}
		at += end + 1
	}
	return at
}

func yamlLastLine(node *yaml.Node) int {
	line := node.Line
	for _, child := range node.Content {
		line = max(line, yamlLastLine(child))
	}
	return line
}

func (e *entry) applyYAML(raw []byte, forward, replay bool) ([]byte, error) {
	root, err := yamlRoot(raw)
	if err != nil {
		return nil, err
	}
	parentKey, parent := yamlMember(root, e.Key[0])
	key, node := yamlMember(parent, e.Key[1])
	if forward {
		if key == nil {
			if replay {
				return raw, nil
			}
			return nil, errors.New("selected Hermes MCP registration disappeared")
		}
		if parent.Style&yaml.FlowStyle != 0 {
			return nil, errors.New("Hermes MCP registration uses an inline map; expand it into block YAML")
		}
		var current any
		if err := node.Decode(&current); err != nil {
			return nil, err
		}
		if !jsonEqual(jsonBytes(current), e.Before) {
			return nil, errors.New("selected Hermes MCP registration was edited")
		}
		left, right := yamlLine(raw, key.Line), yamlLine(raw, yamlLastLine(node)+1)
		at, body := left, []byte(nil)
		if len(parent.Content) == 2 {
			// Removing the only child would turn the parent into YAML null.
			// Remove its header together with its only child.
			at = yamlLine(raw, parentKey.Line)
			comment := raw[at:left]
			if bytes.Contains(comment, []byte("#")) {
				// Leave comments and an explicit empty map in place.
				at = left
				body = []byte(strings.Repeat(" ", key.Column-1) + "{}\n")
			}
		}
		next := splice(raw, at, right, body)
		if !replay {
			e.Offset, e.AfterDigest, e.Splice = at, digest(next), bytes.Clone(raw[at:right])
			e.YAMLBlank = len(body)
		}
		return next, nil
	}
	if key != nil {
		var current any
		if node.Decode(&current) == nil && jsonEqual(jsonBytes(current), e.Before) {
			return raw, nil
		}
		return nil, errors.New("the restored Hermes MCP slot has been recreated")
	}
	if digest(raw) == e.AfterDigest {
		return splice(raw, e.Offset, e.Offset+e.YAMLBlank, e.Splice), nil
	}
	entryKey := func() ([]byte, error) {
		var value any
		if err := yaml.Unmarshal(e.Before, &value); err != nil {
			return nil, err
		}
		return yaml.Marshal(map[string]any{e.Key[1]: value})
	}
	child, err := entryKey()
	if err != nil {
		return nil, err
	}
	if parent == nil {
		body := append([]byte(e.Key[0]+":\n"), indentYAML(child, 2)...)
		if len(raw) > 0 && raw[len(raw)-1] != '\n' {
			body = append([]byte{'\n'}, body...)
		}
		return append(bytes.Clone(raw), body...), nil
	}
	if parent.Kind != yaml.MappingNode && parent.Tag != "!!null" {
		return nil, errors.New("the Hermes MCP container has been replaced")
	}
	if len(parent.Content) == 0 && parent.Style&yaml.FlowStyle != 0 {
		// Hermes typically rewrites the empty map onto the header line.
		at := yamlLine(raw, parent.Line) + parent.Column - 1
		if at+2 > len(raw) || string(raw[at:at+2]) != "{}" {
			return nil, errors.New("unexpected empty inline Hermes MCP mapping")
		}
		raw = splice(raw, at, at+2, nil)
	}
	if parent.Style&yaml.FlowStyle != 0 && len(parent.Content) != 0 {
		return nil, errors.New("the Hermes MCP container was rewritten as a nonempty inline map")
	}
	indent := parentKey.Column + 1
	if len(parent.Content) != 0 {
		indent = parent.Content[0].Column - 1
	}
	at := yamlLine(raw, parentKey.Line+1)
	body := indentYAML(child, indent)
	if at > 0 && raw[at-1] != '\n' {
		body = append([]byte{'\n'}, body...)
	}
	return splice(raw, at, at, body), nil
}

func indentYAML(body []byte, spaces int) []byte {
	var result strings.Builder
	for _, line := range strings.Split(strings.TrimSuffix(string(body), "\n"), "\n") {
		fmt.Fprintf(&result, "%s%s\n", strings.Repeat(" ", spaces), line)
	}
	return []byte(result.String())
}
