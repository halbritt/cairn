package embeddings

import (
	"context"
	"math"
	"path"
	"strings"
)

// Model is a server observation to save with an index generation.
// Probes are embeddings of fixed, public sentences in native dimensions.
type Model struct {
	Name       string
	Dimensions int
	Probes     [][]float32
}

// CheckResult carries a usable observation even when Warning reports a change.
type CheckResult struct {
	Model   Model
	Warning *Warning
}

// Check discovers the current model from an embeddings reply. Compare it
// with the generation's saved observation, or pass nil for a first check.
func (c *Client) Check(ctx context.Context, previous *Model) (CheckResult, error) {
	ctx, cancel := c.operation(ctx, queryTimeout)
	defer cancel()
	const (
		first  = "A paper kite caught the wind."
		second = "The kettle whistles when the water boils."
		third  = "Copper conducts electricity."
	)
	vectors, current, err := c.embed(ctx, []string{first, second, third}, false)
	if err != nil {
		return CheckResult{}, err
	}
	current.Probes = vectors
	result := CheckResult{Model: current}
	if previous == nil {
		return result, nil
	}
	changed := previous.Dimensions != current.Dimensions ||
		(current.Name != "" && current.Name != previous.Name)
	if len(previous.Probes) > 0 {
		changed = changed || probesDiffer(previous.Probes, vectors)
	}
	if changed {
		result.Warning = &Warning{Server: Embedder, Reason: ModelChanged}
	} else if current.Name == "" {
		// An unnamed reply can continue to use the previously observed format
		// when its dimensions and probes agree.
		result.Model.Name = previous.Name
	}
	return result, nil
}

func probesDiffer(old, current [][]float32) bool {
	if len(old) != len(current) {
		return true
	}
	for i, v := range old {
		if len(v) != len(current[i]) || normSquared(v) == 0 {
			return true
		}
		if similarity := cosine(v, current[i]); math.IsNaN(similarity) || similarity < 0.99 {
			return true
		}
	}
	return false
}

// Model labels select published formatting only. They never select weights
// or determine what dimensions a server can return.
func modelPrefixes(name string) (query, document string) {
	name = path.Base(strings.ToLower(strings.ReplaceAll(name, "\\", "/")))
	switch {
	case strings.HasPrefix(name, "qwen3-embedding-"):
		// https://huggingface.co/Qwen/Qwen3-Embedding-0.6B
		return "Instruct: Retrieve saved notes relevant to the question.\nQuery:", ""
	case strings.HasPrefix(name, "bge-small-en"), strings.HasPrefix(name, "bge-base-en"), strings.HasPrefix(name, "bge-large-en"):
		// https://huggingface.co/BAAI/bge-small-en-v1.5
		return "Represent this sentence for searching relevant passages: ", ""
	case name == "e5-small-v2", name == "e5-base-v2", name == "e5-large-v2",
		name == "multilingual-e5-small", name == "multilingual-e5-base", name == "multilingual-e5-large":
		// https://huggingface.co/intfloat/e5-base-v2
		return "query: ", "passage: "
	case name == "nomic-embed-text", name == "nomic-embed-text-v1", name == "nomic-embed-text-v1.5":
		// https://huggingface.co/nomic-ai/nomic-embed-text-v1.5
		return "search_query: ", "search_document: "
	default:
		return "", ""
	}
}
