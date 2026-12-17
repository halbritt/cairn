package embeddings

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
)

const minReferenceCosine = 0.99

// The references are FP32 Hugging Face outputs for public synthetic inputs,
// normalized for storage. Each preset has independent query and document probes.
//
//go:embed references.json
var referenceJSON []byte

type reference struct {
	Query  bool      `json:"query,omitempty"`
	Text   string    `json:"text"`
	Vector []float32 `json:"vector"`
}

var references = sync.OnceValues(func() (map[string][]reference, error) {
	var out map[string][]reference
	err := json.Unmarshal(referenceJSON, &out)
	return out, err
})

func (c *Client) verify(ctx context.Context) error {
	refs, err := references()
	if err != nil {
		return err
	}
	probes := refs[c.preset.Name]
	if len(probes) != batchSize {
		return fmt.Errorf("missing reference probes for %s", c.preset.Name)
	}
	inputs := make([]string, len(probes))
	for i, probe := range probes {
		inputs[i] = c.referenceInput(probe)
	}
	got, err := c.embed(ctx, inputs, false)
	if err != nil {
		return canaryRequestError(err)
	}
	for i, probe := range probes {
		if len(probe.Vector) != len(got[i]) || normSquared(probe.Vector) == 0 {
			return fmt.Errorf("invalid reference for probe %d", i+1)
		}
		if similarity := cosine(probe.Vector, got[i]); similarity < minReferenceCosine {
			return fmt.Errorf("%w: probe %d cosine %.6f is below %.2f for %s", ErrIncompatible, i+1, similarity, minReferenceCosine, c.preset.Name)
		}
		if _, err := c.project(got[i]); err != nil {
			return fmt.Errorf("%w: %w", ErrIncompatible, err)
		}
	}

	for _, query := range []bool{false, true} {
		inputs := tailProbes(c.preset, query)
		got, err := c.embed(ctx, inputs, false)
		if err != nil {
			return fmt.Errorf("maximum-size probe (query=%t): %w", query, canaryRequestError(err))
		}
		// A lost last byte makes the two inputs identical to the model.
		// Leave a small margin for arithmetic variation across requests.
		if similarity := cosine(got[0], got[1]); similarity >= 0.999999 {
			return fmt.Errorf("%w: maximum-size probe (query=%t) did not distinguish the final byte", ErrIncompatible, query)
		}
	}
	return nil
}

func canaryRequestError(err error) error {
	var status responseStatus
	if errors.Is(err, ErrInputTooLong) || (errors.As(err, &status) &&
		(status == http.StatusBadRequest || status == http.StatusUnprocessableEntity)) {
		return fmt.Errorf("%w: %w", ErrIncompatible, err)
	}
	return err
}

func (c *Client) referenceInput(probe reference) string {
	if !probe.Query {
		return c.preset.FormatDocument(probe.Text)
	}
	if c.preset.Name == Qwen {
		// The calibrated query references use this public task. The production
		// task uses the same template and is used in the maximum-size probe.
		return qwenPrefix("Given a web search query, retrieve relevant passages that answer the query") + probe.Text
	}
	return c.preset.FormatQuery(probe.Text)
}

func tailProbes(p Preset, query bool) []string {
	prefix := ""
	if query {
		prefix = p.FormatQuery("")
	}
	// Punctuation makes the shared prefix token-dense, especially for BGE.
	const pattern = "!?#%&*@+"
	n := p.MaxInputBytes - len(prefix) - len(" answer: z")
	padding := strings.Repeat(pattern, (n+len(pattern)-1)/len(pattern))[:n]
	common := prefix + padding + " answer: "
	return []string{common + "a", common + "z"}
}
