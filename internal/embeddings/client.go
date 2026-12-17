package embeddings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	batchSize    = 4
	queryTimeout = 2 * time.Second
)

var (
	ErrInputTooLong = errors.New("embedding input is too long")
	ErrIncompatible = errors.New("embedding server failed verification")
)

// Config names the server and the embedding representation. Model overrides
// the server's request alias; the preset always controls formatting and checks.
type Config struct {
	Endpoint, Preset, Model, APIKey string
	Socket                          string // local Unix socket, instead of Endpoint
	Dimensions                      int
	Grants                          []Grant
	RequestTimeout                  time.Duration // per attempt; defaults to 45 seconds
}

// Client can be used concurrently. Open constructs it only after verification.
type Client struct {
	preset      Preset
	destination Destination
	model, key  string
	http        *http.Client
	lanes       lanes
	lifetime    context.Context
	close       context.CancelFunc
}

// Open resolves and authorizes the destination, then verifies the preset
// with public probes. Use a new Client after a server restart or replacement.
func Open(ctx context.Context, cfg Config) (*Client, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	p, err := LookupPreset(cfg.Preset, cfg.Dimensions)
	if err != nil {
		return nil, err
	}
	var d Destination
	if cfg.Socket == "" {
		d, err = ResolveDestination(ctx, cfg.Endpoint)
	} else if cfg.Endpoint == "" {
		d, err = socketDestination(cfg.Socket)
	} else {
		return nil, fmt.Errorf("%w: supply only one of an endpoint and a Unix socket", ErrDestination)
	}
	if err != nil {
		return nil, err
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 45 * time.Second
	}
	httpClient, err := destinationClient(d, cfg.Grants, cfg.RequestTimeout)
	if err != nil {
		return nil, err
	}
	if cfg.Model == "" {
		cfg.Model = p.Model
	}
	lifetime, stop := context.WithCancel(context.Background())
	c := &Client{preset: p, destination: d, model: cfg.Model, key: cfg.APIKey, http: httpClient,
		lifetime: lifetime, close: stop, lanes: lanes{changed: make(chan struct{})}}
	if err := c.verify(ctx); err != nil {
		c.Close()
		return nil, fmt.Errorf("verify embedding server: %w", err)
	}
	return c, nil
}

func (c *Client) Preset() Preset           { return c.preset }
func (c *Client) Destination() Destination { return c.destination }

// Close cancels active calls and releases idle connections.
func (c *Client) Close() {
	c.close()
	c.http.CloseIdleConnections()
}

func (c *Client) operation(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.lifetime, cancel)
	if c.lifetime.Err() != nil {
		cancel()
	}
	return ctx, func() {
		stop()
		cancel()
	}
}

// Query embeds the entire question, including the preset's instruction.
// A question that cannot fit returns ErrInputTooLong.
func (c *Client) Query(ctx context.Context, text string) ([]float32, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	ctx, finish := c.operation(ctx)
	defer finish()

	input := c.preset.FormatQuery(text)
	if !utf8.ValidString(input) {
		return nil, fmt.Errorf("query is not valid UTF-8")
	}
	if err := c.checkLength(input); err != nil {
		return nil, err
	}
	release, err := c.lanes.acquire(ctx, true)
	if err != nil {
		return nil, err
	}
	defer release()

	vectors, err := c.embed(ctx, []string{input}, false)
	if err != nil {
		return nil, err
	}
	return c.project(vectors[0])
}

func (c *Client) checkLength(text string) error {
	if len(text) > c.preset.MaxInputBytes {
		return fmt.Errorf("%w: %d bytes exceeds the %d-byte formatted limit",
			ErrInputTooLong, len(text), c.preset.MaxInputBytes)
	}
	return nil
}

func (c *Client) project(v []float32) ([]float32, error) {
	out := Normalize(v[:c.preset.Dimensions])
	if normSquared(out) == 0 {
		return nil, fmt.Errorf("embedding has zero norm at %d dimensions", c.preset.Dimensions)
	}
	return out, nil
}

// embed sends one batch in native width. The caller chooses the lane and any
// recovery from an explicit length refusal.
func (c *Client) embed(ctx context.Context, inputs []string, bulk bool) ([][]float32, error) {
	body, err := json.Marshal(Request{Model: c.model, Input: inputs, EncodingFormat: "float"})
	if err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		release := func() {}
		if bulk {
			release, err = c.lanes.acquire(ctx, false)
			if err != nil {
				return nil, err
			}
		}
		raw, status, err := PostJSON(ctx, c.http, c.destination.Endpoint, c.key, body, 1<<20)
		release()
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(err, ErrRedirect) || errors.Is(err, ErrDestination):
			return nil, err
		case status == http.StatusOK && err == nil:
			vectors, err := c.decode(raw, len(inputs))
			if err != nil {
				return nil, fmt.Errorf("%w: %w", ErrIncompatible, err)
			}
			return vectors, nil
		case inputTooLong(status, raw):
			return nil, fmt.Errorf("%w: server refused the length (HTTP %d)", ErrInputTooLong, status)
		case err == nil:
			err = responseStatus(status)
			if status != http.StatusRequestTimeout && status != http.StatusTooManyRequests && status < 500 {
				return nil, err
			}
		}
		if attempt == 2 {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 100 * time.Millisecond):
		}
	}
}

func (c *Client) decode(raw []byte, count int) ([][]float32, error) {
	vectors, _, err := DecodeResponse(raw, count)
	if err != nil {
		return nil, err
	}
	for _, v := range vectors {
		if len(v) != c.preset.NativeDimensions {
			return nil, fmt.Errorf("embedding has %d dimensions, expected %d", len(v), c.preset.NativeDimensions)
		}
		if normSquared(v) == 0 {
			return nil, fmt.Errorf("embedding has zero norm")
		}
	}
	return vectors, nil
}

type responseStatus int

func (s responseStatus) Error() string { return fmt.Sprintf("embedding server returned HTTP %d", s) }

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
