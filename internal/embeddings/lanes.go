package embeddings

import (
	"context"
	"sync"
)

const querySlots = 4

// Queries have their own slots. Indexing admits one batch when no queries are
// active or waiting. Background checks use neither lane.
type lanes struct {
	mu      sync.Mutex
	changed chan struct{}
	queries int
	active  int
	index   bool
}

func (l *lanes) acquire(ctx context.Context, query bool) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if query {
		l.queries++
	}
	for ctx.Err() == nil {
		if query && l.active < querySlots {
			l.active++
			return func() { l.release(true) }, nil
		}
		if !query && !l.index && l.queries == 0 {
			l.index = true
			return func() { l.release(false) }, nil
		}
		changed := l.changed
		l.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
		}
		l.mu.Lock()
	}
	if query {
		l.queries--
		l.notify()
	}
	return nil, ctx.Err()
}

func (l *lanes) release(query bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if query {
		l.active--
		l.queries--
	} else {
		l.index = false
	}
	l.notify()
}

func (l *lanes) notify() {
	close(l.changed)
	l.changed = make(chan struct{})
}
