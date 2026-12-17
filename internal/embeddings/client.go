// Package embeddings connects to already running embedding and reranking servers.
// Call Client.Check at startup, after an unreachable server returns, and
// periodically while running. A replacement with the same name and dimensions
// is detectable only by checking its probe vectors.
package embeddings

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const queryTimeout = 2 * time.Second

// EndpointConfig supplies trusted connection settings for either API.
type EndpointConfig struct {
	Endpoint, APIKey string
	Model            string // optional name sent in requests
	Socket           string // local Unix socket, instead of Endpoint
	Grants           []Grant
	RequestTimeout   time.Duration // per HTTP request, defaults to 45 seconds
}

type Config struct {
	EndpointConfig
	QueryTemplate    string // empty uses the model's format, "{query}" sends plain text
	DocumentTemplate string // empty uses the model's format, "{document}" sends plain text
}

// Client can be used concurrently.
type Client struct {
	*endpoint
	queryTemplate, documentTemplate string
	lanes                           lanes
}

// Open resolves and authorizes the destination. Check observes its model.
func Open(ctx context.Context, cfg Config) (*Client, error) {
	if t := cfg.QueryTemplate; t != "" && (!utf8.ValidString(t) || strings.Count(t, "{query}") != 1) {
		return nil, errors.New("embedding query template must be UTF-8 and contain one {query}")
	}
	if t := cfg.DocumentTemplate; t != "" && (!utf8.ValidString(t) || strings.Count(t, "{document}") != 1) {
		return nil, errors.New("embedding document template must be UTF-8 and contain one {document}")
	}
	e, err := openEndpoint(ctx, cfg.EndpointConfig, Embedder)
	if err != nil {
		return nil, err
	}
	return &Client{
		endpoint: e, queryTemplate: cfg.QueryTemplate, documentTemplate: cfg.DocumentTemplate,
		lanes: lanes{changed: make(chan struct{})},
	}, nil
}

// Query embeds a full question under the caller's index generation model.
// A width mismatch or a name that fails probe verification returns a warning
// instead of a vector for the old index.
func (c *Client) Query(ctx context.Context, model Model, text string) ([]float32, error) {
	if model.Dimensions <= 0 {
		return nil, errors.New("check the embedding model before querying")
	}
	if !utf8.ValidString(text) {
		return nil, errors.New("embedding query is not valid UTF-8")
	}
	input := strings.ReplaceAll(c.Preparation(model).QueryTemplate, "{query}", text)
	ctx, cancel := c.operation(ctx, queryTimeout)
	defer cancel()
	vectors, err := c.embedForModel(ctx, model, []string{input}, true)
	if err != nil {
		return nil, err
	}
	return vectors[0], nil
}

func (c *Client) embedForModel(ctx context.Context, expected Model, inputs []string, search bool) ([][]float32, error) {
	release, err := c.lanes.acquire(ctx, search)
	if err != nil {
		return nil, c.contextError(err)
	}
	defer release()

	vectors, actual, err := c.embed(ctx, inputs)
	if err != nil {
		return nil, err
	}
	if err := c.matchModel(ctx, expected, actual); err != nil {
		return nil, err
	}
	return vectors, nil
}

func (c *Client) embed(ctx context.Context, inputs []string) ([][]float32, Model, error) {
	raw, err := c.post(ctx, Request{Model: c.model, Input: inputs, EncodingFormat: "float"})
	if err != nil {
		return nil, Model{}, err
	}
	vectors, name, err := DecodeResponse(raw, len(inputs))
	if err != nil {
		return nil, Model{}, c.warn(Failed, "returned invalid vectors")
	}
	for i, v := range vectors {
		if normSquared(v) == 0 {
			return nil, Model{}, c.warn(Failed, "returned a zero vector")
		}
		vectors[i] = Normalize(v)
	}
	return vectors, Model{Name: name, Dimensions: len(vectors[0])}, nil
}

// Verify a name change against the generation's probes before accepting the
// data reply. The probe response must describe the same model as that reply.
func (c *Client) matchModel(ctx context.Context, expected, actual Model) error {
	if actual.Dimensions != expected.Dimensions {
		return &Warning{Server: Embedder, Reason: ModelChanged}
	}
	if actual.Name == "" || actual.Name == expected.Name {
		return nil
	}
	current, err := c.observe(ctx)
	if err != nil {
		return err
	}
	if current.Name != actual.Name || current.Dimensions != actual.Dimensions {
		return c.warn(Failed, "model changed while verifying a reply")
	}
	if expected.differs(current) {
		return &Warning{Server: Embedder, Reason: ModelChanged}
	}
	return nil
}

func inputTooLong(status int, body []byte) bool {
	if status == http.StatusRequestEntityTooLarge {
		return true
	}
	if status != http.StatusBadRequest && status != http.StatusUnprocessableEntity {
		return false
	}
	msg := strings.ToLower(string(body))
	for _, phrase := range []string{
		"exceed_context_size_error", "context_length_exceeded",
		"larger than the max context size", "exceeds the available context size",
		"maximum context length", "exceeds the context length", "too large to process", "input is too long", "input too long",
		"maximum number of tokens", "input must have less than", "too many tokens",
	} {
		if strings.Contains(msg, phrase) {
			return true
		}
	}
	return false
}
