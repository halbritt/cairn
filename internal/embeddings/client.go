// Package embeddings connects to already running embedding and reranking servers.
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
	Socket           string // local Unix socket, instead of Endpoint
	Grants           []Grant
	RequestTimeout   time.Duration // per HTTP request, defaults to 45 seconds
}

type Config struct {
	EndpointConfig
	QueryTemplate string // empty uses the model's format, "{query}" sends plain text
}

// Client can be used concurrently. Call Check at startup and when checking
// whether an index generation still matches the server.
type Client struct {
	*endpoint
	queryTemplate string
	lanes         lanes
}

// Open resolves and authorizes the destination. Check observes its model.
func Open(ctx context.Context, cfg Config) (*Client, error) {
	if t := cfg.QueryTemplate; t != "" && (!utf8.ValidString(t) || strings.Count(t, "{query}") != 1) {
		return nil, errors.New("embedding query template must be UTF-8 and contain one {query}")
	}
	e, err := openEndpoint(ctx, cfg.EndpointConfig, Embedder)
	if err != nil {
		return nil, err
	}
	return &Client{endpoint: e, queryTemplate: cfg.QueryTemplate, lanes: lanes{changed: make(chan struct{})}}, nil
}

// Query embeds a full question under the caller's index generation model.
// If the reply identifies a different model, the caller should Check again
// and avoid comparing this reply with the old index.
func (c *Client) Query(ctx context.Context, model Model, text string) ([]float32, error) {
	if model.Dimensions <= 0 {
		return nil, errors.New("check the embedding model before querying")
	}
	if !utf8.ValidString(text) {
		return nil, errors.New("embedding query is not valid UTF-8")
	}
	query, _ := modelPrefixes(model.Name)
	input := query + text
	if c.queryTemplate != "" {
		input = strings.ReplaceAll(c.queryTemplate, "{query}", text)
	}
	ctx, cancel := c.operation(ctx, queryTimeout)
	defer cancel()
	vectors, actual, err := c.embed(ctx, []string{input}, false)
	if err != nil {
		return nil, err
	}
	if err := matchModel(model, actual); err != nil {
		return nil, err
	}
	return vectors[0], nil
}

func (c *Client) embed(ctx context.Context, inputs []string, bulk bool) ([][]float32, Model, error) {
	release, err := c.lanes.acquire(ctx, !bulk)
	if err != nil {
		return nil, Model{}, c.contextError(err)
	}
	defer release()

	raw, err := c.post(ctx, Request{Input: inputs, EncodingFormat: "float"})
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

// matchModel detects metadata changes between checks. Probe comparisons are
// made by Check. An absent name in a regular reply is allowed.
func matchModel(expected, actual Model) error {
	if actual.Dimensions != expected.Dimensions || (actual.Name != "" && actual.Name != expected.Name) {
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
