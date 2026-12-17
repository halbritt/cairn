package embeddings

import (
	"context"
	"sync"
)

// One request per lane. A waiting or active query prevents admission of
// another indexing batch. An active indexing request never holds the query lane.
type lanes struct {
	mu      sync.Mutex
	changed chan struct{}
	queries int
	query   bool
	index   bool
}

func (l *lanes) acquire(ctx context.Context, query bool) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if query {
		l.queries++
	}
	for ctx.Err() == nil {
		if query && !l.query {
			l.query = true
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
		l.query = false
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
