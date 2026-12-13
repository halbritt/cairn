package main

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/halbritt/cairn/core"
)

// The browser supplies neither a collection nor a sensitivity. Both come
// from the server that admitted the request.
type swarmMemoryReader interface {
	SwarmMemories(context.Context, string, bool, string, string, int, int, func(core.SwarmMemory) bool) (core.SwarmMemoryPage, error)
	SwarmMemoryDetail(context.Context, string, bool, string, int, func(core.SwarmMemory) bool) (core.SwarmMemory, error)
}

var privateCouncil = regexp.MustCompile(`(?i)private[\s_-]+council|council[\s_-]+private`)

// Inspect the whole text before the store counts a match or cuts a preview.
// A token may consist solely of letters and escape the generic secret rules.
func (s *swarmServer) memoryVisible(ctx context.Context, m core.SwarmMemory) bool {
	for _, field := range []string{m.Scope.TaskID, m.Scope.RunID, m.ObservedWriter, m.Body} {
		if ctx.Err() != nil || privateCouncil.MatchString(field) || !s.needSafeBody(ctx, field) {
			return false
		}
		if n := s.publicTokenLength; n > 0 {
			for i := 0; i+n <= len(field); i++ {
				if sha256.Sum256([]byte(field[i:i+n])) == s.publicTokenHash {
					return false
				}
			}
		}
	}
	return true
}

func memoryQuery(r *http.Request, detail bool) (url.Values, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, false
	}
	for key, values := range q {
		if len(values) != 1 || !utf8.ValidString(values[0]) || strings.ContainsRune(values[0], 0) {
			return nil, false
		}
		switch key {
		case "id", "version":
			if !detail {
				return nil, false
			}
		case "q", "kind", "limit", "offset":
			if detail {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	return q, true
}

func memoryNumber(q url.Values, key string, fallback int) int {
	if !q.Has(key) {
		return fallback
	}
	n, err := strconv.ParseUint(q.Get(key), 10, 31)
	if err != nil {
		return -1
	}
	return int(n)
}

func (s *swarmServer) memoriesHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		swarmMethod(w, http.MethodGet)
		return
	}
	detail := r.URL.Path == "/api/swarm/memories/detail"
	q, ok := memoryQuery(r, detail)
	if !ok {
		swarmRefuse(w, 400, "INVALID_REQUEST", "Invalid memory query.")
		return
	}
	local := swarmDoorOf(r) == swarmDoorLoopback
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	visible := func(m core.SwarmMemory) bool { return s.memoryVisible(ctx, m) }
	var answer any
	var err error
	if detail {
		id, version := q.Get("id"), memoryNumber(q, "version", 0)
		if len(id) != 36 || !plantUUID.MatchString(id) || version < 1 {
			swarmRefuse(w, 400, "INVALID_REQUEST", "A record ID and positive version are required.")
			return
		}
		answer, err = s.memories.SwarmMemoryDetail(ctx, s.collection, local, id, version, visible)
	} else {
		limit, offset := memoryNumber(q, "limit", 25), memoryNumber(q, "offset", 0)
		var page core.SwarmMemoryPage
		page, err = s.memories.SwarmMemories(ctx, s.collection, local, strings.TrimSpace(q.Get("q")), q.Get("kind"), limit, offset, visible)
		answer = struct {
			core.SwarmMemoryPage
			Local bool `json:"local"`
		}{page, local}
	}
	if err == nil && ctx.Err() == nil {
		writeSwarmJSON(w, http.StatusOK, answer)
		return
	}
	switch core.Code(err) {
	case "NOT_FOUND", "AUTHORITY_DENIED", "VERSION_CONFLICT":
		swarmRefuse(w, 404, "NOT_FOUND", "This version is unavailable. Refresh the list.")
	case "INVALID_REQUEST":
		swarmRefuse(w, 400, "INVALID_REQUEST", "Invalid memory query.")
	default:
		swarmRefuse(w, 503, "UNAVAILABLE", "Could not read memories. Try again.")
	}
}
