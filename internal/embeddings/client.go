// Package embeddings connects to already running embedding and reranking servers.
// Call Client.Check at startup and periodically while running. Reopen the
// client after an unreachable server returns, then call Check. The server
// address is resolved only at Open. A replacement with the same name and
// dimensions is detectable only by checking its probe vectors.
package embeddings

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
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
	// WindowBytes and StrideBytes override the model's passage windows together.
	WindowBytes, StrideBytes int
}

// Client can be used concurrently.
type Client struct {
	*endpoint
	queryTemplate, documentTemplate string
	windowBytes, strideBytes        int
	lanes                           lanes
	renameMu                        sync.Mutex
	rename                          *renameProbe
}

type renameProbe struct {
	name       string
	dimensions int
	done       chan struct{}
	model      Model
	err        error
}

// Open resolves and authorizes the destination. Check observes its model.
func Open(ctx context.Context, cfg Config) (*Client, error) {
	if t := cfg.QueryTemplate; t != "" && (!utf8.ValidString(t) || strings.Count(t, "{query}") != 1) {
		return nil, errors.New("embedding query template must be UTF-8 and contain one {query}")
	}
	if t := cfg.DocumentTemplate; t != "" && (!utf8.ValidString(t) || strings.Count(t, "{document}") != 1) {
		return nil, errors.New("embedding document template must be UTF-8 and contain one {document}")
	}
	if w, st := cfg.WindowBytes, cfg.StrideBytes; (w != 0 || st != 0) && (w < 64 || w > 1<<20 || st < 1 || st > w) {
		return nil, errors.New("embedding windows need 64 to 1048576 bytes and a stride from 1 to the window")
	}
	e, err := openEndpoint(ctx, cfg.EndpointConfig, Embedder)
	if err != nil {
		return nil, err
	}
	return &Client{
		endpoint: e, queryTemplate: cfg.QueryTemplate, documentTemplate: cfg.DocumentTemplate,
		windowBytes: cfg.WindowBytes, strideBytes: cfg.StrideBytes,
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

// Share verification for the current reported identity. A different identity
// retires the old observation even when it matches the caller's model.
func (c *Client) matchModel(ctx context.Context, expected, actual Model) error {
	c.renameMu.Lock()
	p := c.rename
	switched := p != nil && (p.name != actual.Name || p.dimensions != actual.Dimensions)
	if switched {
		c.rename, p = nil, nil
	}
	if actual.Dimensions != expected.Dimensions {
		c.renameMu.Unlock()
		return &Warning{Server: Embedder, Reason: ModelChanged}
	}
	if actual.Name == "" || (actual.Name == expected.Name && p == nil && !switched) {
		c.renameMu.Unlock()
		return nil
	}
	if p == nil {
		p = &renameProbe{name: actual.Name, dimensions: actual.Dimensions, done: make(chan struct{})}
		c.rename = p
		c.renameMu.Unlock()

		current, err := c.observe(ctx)
		if err == nil && (current.Name != p.name || current.Dimensions != p.dimensions) {
			err = c.warn(Failed, "model changed while verifying a reply")
		}
		c.renameMu.Lock()
		p.model, p.err = current, err
		if err != nil && c.rename == p {
			c.rename = nil
		}
		close(p.done)
		c.renameMu.Unlock()
	} else {
		c.renameMu.Unlock()
		select {
		case <-p.done:
		case <-ctx.Done():
			return c.contextError(ctx.Err())
		}
	}

	c.renameMu.Lock()
	defer c.renameMu.Unlock()
	if p.err != nil {
		return p.err
	}
	if c.rename != p {
		return c.warn(Failed, "model changed while verifying a reply")
	}
	if expected.differs(p.model) {
		return &Warning{Server: Embedder, Reason: ModelChanged}
	}
	return nil
}

// Fresh background probes can invalidate an alias even when its name and
// dimensions are unchanged. A superseded in-flight probe cannot restore it.
func (c *Client) retireRename(current Model, changed bool) {
	c.renameMu.Lock()
	defer c.renameMu.Unlock()
	if p := c.rename; p != nil && (changed || p.name != current.Name ||
		p.dimensions != current.Dimensions || len(p.model.Probes) > 0 && p.model.differs(current)) {
		c.rename = nil
	}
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
