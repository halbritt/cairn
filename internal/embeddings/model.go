package embeddings

import (
	"context"
	"errors"
	"math"
	"path"
	"strings"
	"time"
)

const checkTimeout = 15 * time.Second

// Model is a server observation to save with an index generation.
// Probes are embeddings of fixed, public sentences in native dimensions.
type Model struct {
	Name       string
	Dimensions int
	Probes     [][]float32
	// FormatName retains the default text forms across verified renames.
	// A nil value uses Name, including for observations saved by older clients.
	FormatName *string
}

// CheckResult carries a usable observation alongside any warnings.
type CheckResult struct {
	Model    Model
	Warnings []*Warning
}

// Check discovers the current model and checks for silent passage truncation.
// Compare with the generation's saved observation, or pass nil at startup.
func (c *Client) Check(ctx context.Context, previous *Model) (CheckResult, error) {
	ctx, cancel := c.operation(ctx, checkTimeout)
	defer cancel()
	current, err := c.observe(ctx)
	changed := previous != nil && previous.differs(current)
	c.retireRename(current, changed || err != nil)
	if err != nil {
		return CheckResult{}, err
	}
	result := CheckResult{Model: current}
	formatName := current.Name
	if previous != nil {
		if changed {
			result.Warnings = append(result.Warnings, &Warning{Server: Embedder, Reason: ModelChanged})
		} else {
			formatName = previous.formatName()
			if current.Name == "" {
				result.Model.Name = previous.Name
			}
		}
	}
	result.Model.FormatName = &formatName
	if warning := c.checkTruncation(ctx, result.Model); warning != nil {
		result.Warnings = append(result.Warnings, warning)
	}
	return result, nil
}

func (c *Client) observe(ctx context.Context) (Model, error) {
	vectors, current, err := c.embed(ctx, []string{
		"A paper kite caught the wind.",
		"The kettle whistles when the water boils.",
		"Copper conducts electricity.",
	})
	current.Probes = vectors
	return current, err
}

// Matches reports whether vectors observed as current can be compared with an
// index built under m: the same width and, when m has probes, probe vectors
// within small differences between machines.
func (m Model) Matches(current Model) bool { return !m.differs(current) }

func (m Model) differs(current Model) bool {
	if m.Dimensions != current.Dimensions {
		return true
	}
	if len(m.Probes) == 0 {
		return current.Name != "" && current.Name != m.Name
	}
	return probesDiffer(m.Probes, current.Probes)
}

func (c *Client) checkTruncation(ctx context.Context, model Model) *Warning {
	prep := c.Preparation(model)
	const head, otherHead = "A kettle boils water. ", "A fox stalks a mouse. "
	const tail, otherTail = " A violet blooms in spring.", " A rocket carries a camera."
	const filler = "1;2+3=4^5/6|7%8!9?0:"
	padding := strings.Repeat(filler, prep.WindowBytes/len(filler)+1)
	middle := padding[:prep.WindowBytes-len(head)-len(tail)]
	probes := []string{head + middle + tail, otherHead + middle + tail, head + middle + otherTail}
	for i, body := range probes {
		probes[i] = strings.ReplaceAll(prep.DocumentTemplate, "{document}", body)
	}
	vectors, actual, err := c.embed(ctx, probes)
	if errors.Is(err, ErrInputTooLong) {
		return nil // Explicit refusals are handled by the index splitter.
	}
	if err != nil {
		var warning *Warning
		if errors.As(err, &warning) {
			return warning
		}
		return c.warn(Failed, "passage truncation check did not finish")
	}
	if actual.Name != "" && actual.Name != model.Name || actual.Dimensions != model.Dimensions {
		c.retireRename(actual, true)
		return c.warn(Failed, "model changed during the passage truncation check")
	}
	if cosine(vectors[0], vectors[1]) >= 0.999999 || cosine(vectors[0], vectors[2]) >= 0.999999 {
		return &Warning{Server: Embedder, Reason: Truncation}
	}
	return nil
}

// Preparation is a comparable value to store with a generation. Change
// Version whenever the splitting or formatting algorithm changes.
type Preparation struct {
	Version, WindowBytes, StrideBytes int
	QueryTemplate, DocumentTemplate   string
}

func (m Model) formatName() string {
	if m.FormatName != nil {
		return *m.FormatName
	}
	return m.Name
}

// Qwen3Task is the question form that retrieval evaluation scored for
// Qwen3-Embedding over coding-agent memory notes.
const Qwen3Task = "Given a software agent's search query, retrieve saved memory notes (lessons, decisions, procedures, handoffs, observations) that answer it"

func (c *Client) Preparation(model Model) Preparation {
	query, document, window, stride := modelFormat(model.formatName())
	p := Preparation{Version: 2, WindowBytes: window, StrideBytes: stride,
		QueryTemplate: query + "{query}", DocumentTemplate: document + "{document}"}
	if c.queryTemplate != "" {
		p.QueryTemplate = c.queryTemplate
	}
	if c.documentTemplate != "" {
		p.DocumentTemplate = c.documentTemplate
	}
	if c.windowBytes != 0 {
		p.WindowBytes, p.StrideBytes = c.windowBytes, c.strideBytes
	}
	return p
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
// or determine what dimensions a server can return. Unknown models get
// windows that fit small contexts; a refused window is split.
func modelFormat(name string) (query, document string, window, stride int) {
	name = path.Base(strings.ToLower(strings.ReplaceAll(name, "\\", "/")))
	window, stride = 480, 360
	switch {
	case strings.HasPrefix(name, "qwen3-embedding-"):
		// https://huggingface.co/Qwen/Qwen3-Embedding-0.6B; the task and
		// 1,600-byte windows are the form retrieval evaluation scored.
		return "Instruct: " + Qwen3Task + "\nQuery:", "", 1600, 1200
	case strings.HasPrefix(name, "bge-small-en"), strings.HasPrefix(name, "bge-base-en"), strings.HasPrefix(name, "bge-large-en"):
		// https://huggingface.co/BAAI/bge-small-en-v1.5
		query = "Represent this sentence for searching relevant passages: "
	case name == "e5-small-v2", name == "e5-base-v2", name == "e5-large-v2",
		name == "multilingual-e5-small", name == "multilingual-e5-base", name == "multilingual-e5-large":
		// https://huggingface.co/intfloat/e5-base-v2
		query, document = "query: ", "passage: "
	case name == "nomic-embed-text", name == "nomic-embed-text-v1", name == "nomic-embed-text-v1.5":
		// https://huggingface.co/nomic-ai/nomic-embed-text-v1.5
		query, document = "search_query: ", "search_document: "
	}
	return query, document, window, stride
}

// Verify checks the vector space independently of the advertised model name.
// Use before switching servers and before committing an indexing batch.
func (c *Client) Verify(ctx context.Context, expected Model) error {
	ctx, cancel := c.operation(ctx, checkTimeout)
	defer cancel()
	current, err := c.observe(ctx)
	if err != nil {
		return err
	}
	if !expected.Matches(current) {
		c.retireRename(current, true)
		return &Warning{Server: Embedder, Reason: ModelChanged}
	}
	return nil
}
