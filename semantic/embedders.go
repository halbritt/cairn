package semantic

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/halbritt/cairn/internal/embeddings"
)

// A generation belongs to a vector space, not to a network address. Both
// endpoints use the generation's saved text form and independent grants.
type embedderPair struct {
	settings EmbeddingSettings
	report   func(string, string, string, string)
	changed  func()
	mu       sync.Mutex
	clients  [2]*embeddings.Client
	closed   bool
}

type queryVector struct {
	vector  []float32
	warning string
}

func (p *embedderPair) open(ctx context.Context, i int) (*embeddings.Client, error) {
	p.mu.Lock()
	c, closed := p.clients[i], p.closed
	p.mu.Unlock()
	if closed {
		return nil, context.Canceled
	}
	if c != nil {
		return c, nil
	}
	opened, err := p.settings.OpenEmbedderAt(ctx, i)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		opened.Close()
		return nil, context.Canceled
	}
	if p.clients[i] != nil {
		opened.Close()
		return p.clients[i], nil
	}
	p.clients[i] = opened
	return opened, nil
}

func (p *embedderPair) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for _, c := range p.clients {
		if c != nil {
			c.Close()
		}
	}
}

// Reserve time for a second attempt under the caller's original deadline.
func attemptContext(ctx context.Context, more bool) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok && more {
		return context.WithTimeout(ctx, time.Until(deadline)*3/5)
	}
	return context.WithCancel(ctx)
}

func tryEmbedder[T any](ctx context.Context, p *embedderPair, query bool, run func(context.Context, *embeddings.Client, bool) (T, string, error)) (T, string, error) {
	var zero T
	var primaryErr error
	var warning string
	dual := len(p.settings.Embedders) == 2
	for i := range p.settings.Embedders {
		call, cancel := attemptContext(ctx, dual && i == 0)
		client, err := p.open(call, i)
		var value T
		var model string
		if err == nil {
			value, model, err = run(call, client, i == 1)
		}
		cancel()
		if err != nil && ctx.Err() == context.Canceled {
			return zero, "", ctx.Err()
		}
		if !dual && err == nil {
			return value, "", nil
		}
		name := fmt.Sprintf("embedder %d", i+1)
		if err == nil {
			p.report(name, "ready", "", model)
			return value, warning, nil
		}
		reason, text := describe(fmt.Sprintf("Embedder %d", i+1), err)
		if (reason == string(embeddings.Down) || reason == string(embeddings.Slow)) && client != nil {
			// Re-resolve on recovery without interrupting concurrent requests.
			p.mu.Lock()
			if p.clients[i] == client {
				p.clients[i] = nil
				client.CloseIdleConnections()
			}
			p.mu.Unlock()
		}
		if !dual {
			return zero, "", err
		}
		if i == 1 && modelChanged(err) {
			text = "The backup embedder is incompatible with the current index."
		}
		p.report(name, reason, text, "")
		if i == 0 {
			if modelChanged(err) {
				if !query {
					return zero, "", err
				}
				// Rebuild for the new primary independently of answering this
				// search against the previous, verified standby generation.
				p.changed()
			}
			primaryErr = err
			warning = text + " Using the backup embedder."
		}
	}
	// The primary alone can trigger a rebuild of a healthy generation.
	if !noteLevel(primaryErr) {
		return zero, "", &embeddings.Warning{Server: embeddings.Embedder, Reason: embeddings.Unavailable}
	}
	return zero, "", primaryErr
}

type observation struct {
	embeddings.CheckResult
	prep   embeddings.Preparation
	backup bool
}

func (p *embedderPair) Check(ctx context.Context, previous *embeddings.Model) (observation, error) {
	result, _, err := tryEmbedder(ctx, p, false, func(ctx context.Context, c *embeddings.Client, backup bool) (observation, string, error) {
		check, err := c.Check(ctx, previous)
		if err == nil && backup && previous != nil && !previous.Matches(check.Model) {
			err = &embeddings.Warning{Server: embeddings.Embedder, Reason: embeddings.ModelChanged}
		}
		return observation{check, c.Preparation(check.Model), backup}, check.Model.Name, err
	})
	return result, err
}

func (p *embedderPair) Query(ctx context.Context, model embeddings.Model, text string) (queryVector, error) {
	v, warning, err := tryEmbedder(ctx, p, true, func(ctx context.Context, c *embeddings.Client, _ bool) ([]float32, string, error) {
		// Check even if name and width match, including on primary recovery.
		if err := c.Verify(ctx, model); err != nil {
			return nil, "", err
		}
		vector, err := c.Query(ctx, model, text)
		return vector, model.Name, err
	})
	return queryVector{v, warning}, err
}

func (p *embedderPair) Index(ctx context.Context, model embeddings.Model, bodies []string) ([][]embeddings.Passage, error) {
	passages, _, err := tryEmbedder(ctx, p, false, func(ctx context.Context, c *embeddings.Client, backup bool) ([][]embeddings.Passage, string, error) {
		if backup {
			if err := c.Verify(ctx, model); err != nil {
				return nil, "", err
			}
		}
		result, err := c.Index(ctx, model, bodies)
		// Never publish unchecked work, even if the process stops immediately
		// after commit and the old model returns before the next startup.
		if err == nil {
			err = c.Verify(ctx, model)
		}
		return result, model.Name, err
	})
	return passages, err
}
