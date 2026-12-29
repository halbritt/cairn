package memoryclient

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/indexview"
)

// CaptureReads shares a grace period across a group of reads. Cap any one
// search or pull at 15 seconds and retain the ordinary timeout once the
// grace period expires. The caller's context always bounds the operation.
type CaptureReads struct {
	Client interface {
		Search(context.Context, string, SearchOptions) (indexview.View, error)
		Pull(context.Context, core.ExpandRequest, time.Duration) (json.RawMessage, error)
	}
	Until time.Time
}

func (r CaptureReads) timeout() time.Duration {
	return max(callTimeout, min(15*time.Second, time.Until(r.Until)))
}

func (r CaptureReads) Search(ctx context.Context, query string, options SearchOptions) (indexview.View, error) {
	if options.Timeout == nil {
		timeout := r.timeout()
		options.Timeout = &timeout
	}
	return r.Client.Search(ctx, query, options)
}

func (r CaptureReads) Pull(ctx context.Context, request core.ExpandRequest) (json.RawMessage, error) {
	return r.Client.Pull(ctx, request, r.timeout())
}

type CheckpointCache struct {
	Lookup func(entry indexview.Entry) (json.RawMessage, bool)
	Store  func(entry indexview.Entry, record json.RawMessage)
}

func (c *Client) Checkpoint(ctx context.Context, title string) (json.RawMessage, error) {
	return c.CheckpointWithCache(ctx, title, CheckpointCache{})
}

func (c *Client) CheckpointWithCache(ctx context.Context, title string, cache CheckpointCache) (json.RawMessage, error) {
	return CaptureReads{Client: c}.CheckpointWithCache(ctx, title, cache)
}

func (r CaptureReads) CheckpointWithCache(ctx context.Context, title string, cache CheckpointCache) (json.RawMessage, error) {
	room := 16000
	view, err := r.Search(ctx, `"`+title+`"`, SearchOptions{Room: &room})
	if err != nil {
		return nil, err
	}
	prefix := title + "\n"
	for _, entry := range view.Index {
		if !strings.HasPrefix(entry.Summary, prefix) {
			continue
		}
		if cache.Lookup != nil {
			if record, ok := cache.Lookup(entry); ok {
				var members map[string]json.RawMessage
				if err := json.Unmarshal(record, &members); err == nil && members != nil {
					var body *string
					if err := json.Unmarshal(members["body"], &body); err == nil && body != nil && strings.HasPrefix(*body, prefix) {
						return record, nil
					}
				}
			}
		}
		raw, err := r.Pull(ctx, entry.PullArguments)
		if err != nil {
			return nil, err
		}
		record, body, err := checkpointRecord(raw)
		if err != nil {
			return nil, err
		}
		if cache.Store != nil {
			cache.Store(entry, record)
		}
		if strings.HasPrefix(body, prefix) {
			return record, nil
		}
	}
	return nil, nil
}

func checkpointRecord(raw json.RawMessage) (json.RawMessage, string, error) {
	var expansion map[string]json.RawMessage
	if err := json.Unmarshal(raw, &expansion); err != nil {
		return nil, "", &responseError{reason: ErrCheckpointRecord, cause: err}
	}
	var selection map[string]json.RawMessage
	if err := json.Unmarshal(expansion["selection"], &selection); err != nil || selection == nil {
		return nil, "", &responseError{reason: ErrCheckpointRecord, cause: err}
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(selection["record"], &members); err != nil || members == nil {
		return nil, "", &responseError{reason: ErrCheckpointRecord, cause: err}
	}
	var body *string
	if err := json.Unmarshal(members["body"], &body); err != nil || body == nil {
		return nil, "", &responseError{reason: ErrCheckpointRecord, cause: err}
	}
	return selection["record"], *body, nil
}
