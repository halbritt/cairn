// Package embeddings provides verified, destination-pinned HTTP embeddings.
package embeddings

import "fmt"

const (
	BGE  = "bge-small"
	Qwen = "qwen3"
)

// Preset describes a versioned embedding representation. MaxInputBytes
// includes the query instruction. MaxInputTokens includes special tokens.
type Preset struct {
	Name, Version, Model, Pooling, QueryPrefix string
	ReferenceRevision                          string
	NativeDimensions, Dimensions               int
	MaxInputBytes, MaxInputTokens, StrideBytes int
}

const bgeQueryPrefix = "Represent this sentence for searching relevant passages: "
const qwenTask = "Given a coding agent's question, retrieve relevant project decisions, implementation details, troubleshooting evidence and prior work from its memory."

func qwenPrefix(task string) string { return "Instruct: " + task + "\nQuery:" }

// LookupPreset returns the default BGE preset for an empty name. Qwen uses
// native width by default; 512 selects its leading dimensions followed by L2
// normalization in Go. Both presets use raw document text and L2 normalization.
func LookupPreset(name string, dimensions int) (Preset, error) {
	var p Preset
	switch name {
	case "", BGE:
		p = Preset{Name: BGE, Version: "1", Model: "BAAI/bge-small-en-v1.5", Pooling: "cls",
			QueryPrefix: bgeQueryPrefix, ReferenceRevision: "5c38ec7c",
			NativeDimensions: 384, MaxInputBytes: 480, MaxInputTokens: 512, StrideBytes: 360}
	case Qwen, "qwen3-0.6b":
		p = Preset{Name: Qwen, Version: "1", Model: "Qwen/Qwen3-Embedding-0.6B", Pooling: "last",
			QueryPrefix: qwenPrefix(qwenTask), ReferenceRevision: "97b0c614",
			NativeDimensions: 1024, MaxInputBytes: 1600, MaxInputTokens: 2047, StrideBytes: 1200}
	default:
		return Preset{}, fmt.Errorf("unknown embedding preset %q", name)
	}
	p.Dimensions = p.NativeDimensions
	if dimensions == 512 && p.Name == Qwen {
		p.Dimensions = dimensions
	} else if dimensions != 0 && dimensions != p.NativeDimensions {
		return Preset{}, fmt.Errorf("unsupported output dimensions for %s", p.Name)
	}
	return p, nil
}

func (p Preset) FormatQuery(text string) string    { return p.QueryPrefix + text }
func (p Preset) FormatDocument(text string) string { return text }
