package embeddings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func axis(width, component int) []float32 {
	v := make([]float32, width)
	v[component] = 1
	return v
}

func writeVectors(w http.ResponseWriter, name string, vectors [][]float32) {
	type row struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	}
	rows := make([]row, len(vectors))
	for i, v := range vectors {
		rows[len(rows)-i-1] = row{Index: i, Embedding: v}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"model": name, "data": rows})
}

type fakeEmbed func(w http.ResponseWriter, r *http.Request, inputs []string)

func fakeHandler(t *testing.T, work fakeEmbed) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/embeddings" {
			t.Errorf("unexpected method or path: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
			return
		}
		var req Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("bad request: %v", err)
			w.WriteHeader(400)
			return
		}
		if req.Model != "" || req.EncodingFormat != "float" {
			t.Errorf("unexpected model or encoding format: %q, %q", req.Model, req.EncodingFormat)
		}
		work(w, r, req.Input)
	})
}

func testClient(t *testing.T, work fakeEmbed, timeout time.Duration) *Client {
	t.Helper()
	server := httptest.NewServer(fakeHandler(t, work))
	t.Cleanup(server.Close)
	client, err := Open(t.Context(), Config{EndpointConfig: EndpointConfig{Endpoint: server.URL, RequestTimeout: timeout}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func assertWarning(t *testing.T, err error, server Server, reason Reason) {
	t.Helper()
	var w *Warning
	if !errors.As(err, &w) || w.Server != server || w.Reason != reason {
		t.Fatalf("warning = %v, want %s %s", err, server, reason)
	}
	fallback := "Use keyword search."
	if server == RerankServer {
		fallback = "Keep the original result order."
	}
	if reason != ModelChanged && reason != Truncation && !strings.Contains(w.Error(), fallback) {
		t.Errorf("warning missing fallback: %v", w)
	}
}

func TestCheckAndOrdinaryReplyUseProbesForNameChanges(t *testing.T) {
	const oldName = "/example/old/Qwen3-Embedding-0.6B-Q8_0.gguf"
	const newName = "/example/new/Qwen3-Embedding-0.6B-F16.gguf"
	cases := []struct {
		name       string
		width      int
		drift      float32
		realChange bool
	}{
		{oldName, 3, 0, false},
		{newName, 3, 0.04, false},
		{"renamed-embedder", 3, 0.04, false},
		{"", 3, 0.04, false},
		{newName, 3, 1, true},
		{oldName, 7, 0, true},
		{oldName, 3, 1, true},
	}
	var stage atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request, inputs []string) {
		tc := cases[stage.Load()]
		vectors := make([][]float32, len(inputs))
		for i := range vectors {
			vectors[i] = axis(tc.width, i)
			vectors[i][(i+1)%tc.width] = tc.drift
		}
		writeVectors(w, tc.name, vectors)
	}, 0)
	first, err := c.Check(t.Context(), nil)
	if err != nil || len(first.Warnings) != 0 || first.Model.Name != oldName || first.Model.Dimensions != 3 || len(first.Model.Probes) != 3 {
		t.Fatalf("first check = %+v, %v", first, err)
	}
	for i, tc := range cases {
		stage.Store(int32(i))
		next, err := c.Check(t.Context(), &first.Model)
		if err != nil || (len(next.Warnings) != 0) != tc.realChange {
			t.Fatalf("case %d: check = %+v, %v", i, next, err)
		}
		wantName := tc.name
		if wantName == "" {
			wantName = oldName
		}
		if next.Model.Name != wantName || next.Model.Dimensions != tc.width {
			t.Fatalf("case %d: observed model = %+v", i, next.Model)
		}
		if tc.realChange {
			assertWarning(t, next.Warnings[0], Embedder, ModelChanged)
		}
		if !tc.realChange && c.Preparation(next.Model) != c.Preparation(first.Model) {
			t.Fatal("renaming the same model changed text preparation")
		}
		// A same-name, same-width swap is detectable only by Check.
		expectReplyWarning := tc.realChange && (tc.name != oldName || tc.width != first.Model.Dimensions)
		query, err := c.Query(t.Context(), first.Model, "Where is the kite?")
		index, indexErr := c.Index(t.Context(), first.Model, []string{"The kite is in a tree."})
		if expectReplyWarning {
			assertWarning(t, err, Embedder, ModelChanged)
			assertWarning(t, indexErr, Embedder, ModelChanged)
			if query != nil || index != nil {
				t.Fatal("returned vectors for the old generation")
			}
		} else if err != nil || indexErr != nil || len(query) != tc.width || len(index) != 1 {
			t.Fatalf("case %d: query=%v, %v; index=%v, %v", i, query, err, index, indexErr)
		}
	}
}

func TestNameVerificationRequiresProbeFromReplyModel(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request, inputs []string) {
		if len(inputs) == 1 {
			writeVectors(w, "replacement", [][]float32{{1, 0, 0}})
			return
		}
		writeVectors(w, "original", [][]float32{axis(3, 0), axis(3, 1), axis(3, 2)})
	}, 0)
	model := Model{Name: "original", Dimensions: 3, Probes: [][]float32{axis(3, 0), axis(3, 1), axis(3, 2)}}
	v, err := c.Query(t.Context(), model, "Where is the kite?")
	assertWarning(t, err, Embedder, Failed)
	if v != nil {
		t.Fatal("accepted a reply verified against a different server model")
	}
}

func TestQueryUsesReportedFormatAndOverride(t *testing.T) {
	const q = "Where is the kite?"
	for _, tc := range []struct{ name, override, want string }{
		{"Qwen/Qwen3-Embedding-0.6B", "", "Instruct: Given a software agent's search query, retrieve saved memory notes (lessons, decisions, procedures, handoffs, observations) that answer it\nQuery:" + q},
		{"BAAI/bge-small-en-v1.5", "", "Represent this sentence for searching relevant passages: " + q},
		{"intfloat/e5-base-v2", "", "query: " + q},
		{"nomic-ai/nomic-embed-text-v1.5", "", "search_query: " + q},
		{"some-new-model", "", q},
		{"", "", q},
		{"Qwen3-Embedding-0.6B", "{query}", q},
		{"Qwen3-Embedding-0.6B", "Find: {query}", "Find: " + q},
	} {
		t.Run(tc.name+"/"+tc.override, func(t *testing.T) {
			server := httptest.NewServer(fakeHandler(t, func(w http.ResponseWriter, _ *http.Request, inputs []string) {
				if !reflect.DeepEqual(inputs, []string{tc.want}) {
					t.Errorf("inputs = %q, want %q", inputs, tc.want)
				}
				writeVectors(w, tc.name, [][]float32{{0, 0, 4}})
			}))
			defer server.Close()
			c, err := Open(t.Context(), Config{EndpointConfig: EndpointConfig{Endpoint: server.URL}, QueryTemplate: tc.override})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			v, err := c.Query(t.Context(), Model{Name: tc.name, Dimensions: 3}, q)
			if err != nil || !reflect.DeepEqual(v, []float32{0, 0, 1}) {
				t.Fatalf("query = %v, %v", v, err)
			}
		})
	}
}

func TestIndexSplitsAndRetainsNonWhitespace(t *testing.T) {
	var batches atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request, inputs []string) {
		if len(inputs) > batchSize {
			t.Errorf("batch of %d", len(inputs))
		}
		if len(inputs) > 1 {
			batches.Add(1)
		}
		vectors := make([][]float32, len(inputs))
		for i, input := range inputs {
			if !utf8.ValidString(input) || strings.ContainsRune(input, utf8.RuneError) {
				t.Errorf("invalid passage: %q", input)
			}
			if strings.TrimSpace(input) == "" {
				t.Errorf("sent a whitespace-only passage")
			}
			if len(input) > 5 {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":{"type":"exceed_context_size_error"}}`)
				return
			}
			vectors[i] = axis(256, int(input[0]))
		}
		writeVectors(w, "", vectors)
	}, 0)
	notes := []string{"😀aa", strings.Repeat(" abcあ😀é \n", 105), strings.Repeat(" \u2003", 180), "", strings.Repeat(" ", 600) + "xyz"}
	out, err := c.Index(t.Context(), Model{Dimensions: 256}, notes)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(notes) || batches.Load() == 0 || len(out[2]) != 0 || len(out[3]) != 0 {
		t.Fatalf("bad note grouping: %d results, %d batches", len(out), batches.Load())
	}
	for i, v := range out {
		covered := 0
		last := -1
		for _, span := range v {
			end := span.Offset + span.Length
			if span.Offset < last || (span.Offset > covered && strings.TrimSpace(notes[i][covered:span.Offset]) != "") || span.Length > 5 || !utf8.ValidString(notes[i][span.Offset:end]) ||
				span.Vector[notes[i][span.Offset]] != 1 {
				t.Fatalf("corrupt or misordered span in note %d: %d:%d", i, span.Offset, end)
			}
			last, covered = span.Offset, max(covered, end)
		}
		if strings.TrimSpace(notes[i][covered:]) != "" {
			t.Fatalf("note %d coverage %d, want %d", i, covered, len(notes[i]))
		}
	}
	if _, err := c.Index(t.Context(), Model{Dimensions: 256}, []string{"\xff"}); err == nil {
		t.Fatal("invalid UTF-8 accepted")
	}
}

func TestIndexCannotSplitOneRune(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request, _ []string) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	}, 0)
	result, err := c.Index(t.Context(), Model{Dimensions: 256}, []string{"😀"})
	if result != nil || !errors.Is(err, ErrInputTooLong) {
		t.Fatalf("result=%v, error=%v", result, err)
	}
}

func TestQueryBypassesActiveIndexAndBlocksNextBatch(t *testing.T) {
	indexStarted := make(chan struct{})
	indexRelease := make(chan struct{})
	queryStarted := make(chan struct{}, querySlots+1)
	checkStarted := make(chan struct{})
	checkRelease := make(chan struct{})
	queryRelease := make(chan struct{})
	events := make(chan string, querySlots+4)
	var indexCalls atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, r *http.Request, inputs []string) {
		switch inputs[0] {
		case "A paper kite caught the wind.":
			close(checkStarted)
			select {
			case <-checkRelease:
			case <-r.Context().Done():
				return
			}
		case "where is the kite?":
			events <- "query"
			queryStarted <- struct{}{}
			select {
			case <-queryRelease:
			case <-r.Context().Done():
				return
			}
		default:
			if len(inputs[0]) > 100 {
				break // The truncation probe is independent of both lanes.
			}
			events <- "index"
			if indexCalls.Add(1) == 1 {
				close(indexStarted)
				select {
				case <-indexRelease:
				case <-r.Context().Done():
					return
				}
			}
		}
		vectors := make([][]float32, len(inputs))
		for i := range vectors {
			vectors[i] = axis(8, i)
		}
		writeVectors(w, "", vectors)
	}, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	wait := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}

	indexed, queried, checked := make(chan error, 1), make(chan error, querySlots+1), make(chan error, 1)
	go func() {
		_, err := c.Index(ctx, Model{Dimensions: 8}, []string{"one", "two", "three", "four", "five"})
		indexed <- err
	}()
	wait(indexStarted)
	go func() {
		_, err := c.Check(ctx, nil)
		checked <- err
	}()
	wait(checkStarted)
	startQuery := func() {
		go func() {
			_, err := c.Query(ctx, Model{Dimensions: 8}, "where is the kite?")
			queried <- err
		}()
	}
	for range querySlots {
		startQuery()
	}
	for range querySlots {
		wait(queryStarted)
	}
	startQuery()
	close(indexRelease)
	if first := <-events; first != "index" {
		t.Fatalf("first request = %s", first)
	}
	for range querySlots {
		if next := <-events; next != "query" {
			t.Fatalf("index bypassed an active query: %s", next)
		}
	}
	select {
	case event := <-events:
		t.Fatalf("sent %s while all query slots were occupied", event)
	case <-time.After(30 * time.Millisecond):
	}
	close(queryRelease)
	close(checkRelease)
	waitDone := func(done <-chan error) {
		t.Helper()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	for range querySlots + 1 {
		waitDone(queried)
	}
	waitDone(indexed)
	waitDone(checked)
	if indexCalls.Load() != 2 {
		t.Fatalf("expected 2 indexing batches, got %d", indexCalls.Load())
	}
}

func TestEmbeddingWarningsAndRecovery(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		reason Reason
	}{
		{0, "", Slow},
		{http.StatusBadRequest, `{"error":{"type":"exceed_context_size_error"}}`, InputTooLong},
		{http.StatusUnauthorized, "reflected synthetic query", Failed},
		{http.StatusServiceUnavailable, "reflected synthetic query", Unavailable},
		{http.StatusOK, `{"data":[{"index":0,"embedding":[0,0]}]}`, Failed},
		{http.StatusOK, `{"data":[{"index":0,"embedding":[1,null]}]}`, Failed},
		{http.StatusOK, `{"data":[{"embedding":[1,2]}]}`, Failed},
	} {
		t.Run(fmt.Sprint(tc.status, tc.body), func(t *testing.T) {
			var recovered atomic.Bool
			c := testClient(t, func(w http.ResponseWriter, r *http.Request, _ []string) {
				if recovered.Load() {
					writeVectors(w, "", [][]float32{{0, 1}})
				} else if tc.status == 0 {
					<-r.Context().Done()
				} else {
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.body)
				}
			}, 150*time.Millisecond)
			model := Model{Dimensions: 2}
			_, err := c.Query(t.Context(), model, "reflected synthetic query")
			assertWarning(t, err, Embedder, tc.reason)
			if strings.Contains(err.Error(), "reflected synthetic query") {
				t.Fatal("warning echoed server text")
			}
			recovered.Store(true)
			if _, err := c.Query(t.Context(), model, "Where is the kite?"); err != nil {
				t.Fatalf("query after recovery: %v", err)
			}
		})
	}
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.Close()
	c, err := Open(t.Context(), Config{EndpointConfig: EndpointConfig{Endpoint: server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = c.Check(t.Context(), nil)
	assertWarning(t, err, Embedder, Down)
}

func TestCheckWarnsAboutSilentTruncation(t *testing.T) {
	for _, mode := range []string{"intact", "drops start", "drops end", "refuses long inputs"} {
		t.Run(mode, func(t *testing.T) {
			var sawLong atomic.Bool
			c := testClient(t, func(w http.ResponseWriter, _ *http.Request, inputs []string) {
				vectors := make([][]float32, len(inputs))
				if len(inputs[0]) > 100 {
					sawLong.Store(true)
					if len(inputs) != 3 || len(inputs[0]) != len(inputs[1]) || len(inputs[0]) != len(inputs[2]) {
						t.Errorf("expected equally long inputs to compare")
						w.WriteHeader(400)
						return
					}
					cut := len(inputs[0]) / 2
					if inputs[0][:cut] == inputs[1][:cut] || inputs[0][cut:] != inputs[1][cut:] ||
						inputs[0][:cut] != inputs[2][:cut] || inputs[0][cut:] == inputs[2][cut:] {
						t.Error("expected differences confined to the start or to the end")
					}
					if mode == "refuses long inputs" {
						w.WriteHeader(http.StatusRequestEntityTooLarge)
						return
					}
					for i := range inputs {
						switch mode {
						case "drops start":
							inputs[i] = inputs[i][cut:]
						case "drops end":
							inputs[i] = inputs[i][:cut]
						}
					}
				}
				seen := map[string]int{}
				for i, input := range inputs {
					component, ok := seen[input]
					if !ok {
						component = len(seen)
						seen[input] = component
					}
					vectors[i] = axis(3, component)
				}
				writeVectors(w, "synthetic-model", vectors)
			}, 0)
			result, err := c.Check(t.Context(), nil)
			if err != nil || !sawLong.Load() || result.Model.Dimensions != 3 {
				t.Fatalf("check=%+v, err=%v", result, err)
			}
			if mode == "drops start" || mode == "drops end" {
				if len(result.Warnings) != 1 {
					t.Fatalf("warnings = %v", result.Warnings)
				}
				assertWarning(t, result.Warnings[0], Embedder, Truncation)
			} else if len(result.Warnings) != 0 {
				t.Fatalf("warnings = %v", result.Warnings)
			}
			if _, err := c.Query(t.Context(), result.Model, "Where is the kite?"); err != nil {
				t.Fatalf("check refused to let the model serve queries: %v", err)
			}
		})
	}
}

func TestDocumentTemplateAndModelSelector(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Model != "request-model" {
			t.Errorf("request model = %q", req.Model)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if calls.Add(1) == 3 && !reflect.DeepEqual(req.Input, []string{"<doc> The kite is in a tree. </doc>"}) {
			t.Errorf("index input = %q", req.Input)
		}
		vectors := make([][]float32, len(req.Input))
		for i := range vectors {
			vectors[i] = axis(3, i)
		}
		writeVectors(w, "observed-model", vectors)
	}))
	defer server.Close()
	cfg := Config{EndpointConfig: EndpointConfig{Endpoint: server.URL, Model: "request-model"},
		DocumentTemplate: "<doc>{document}</doc>"}
	c, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	check, err := c.Check(t.Context(), nil)
	if err != nil || check.Model.Name != "observed-model" {
		t.Fatalf("check=%+v err=%v", check, err)
	}
	const text = " The kite is in a tree. "
	indexed, err := c.Index(t.Context(), check.Model, []string{"\u2003\n ", text})
	if err != nil || len(indexed) != 2 || len(indexed[0]) != 0 || len(indexed[1]) != 1 ||
		indexed[1][0].Offset != 0 || indexed[1][0].Length != len(text) || calls.Load() != 3 {
		t.Fatalf("index=%+v err=%v requests=%d", indexed, err, calls.Load())
	}
	before := c.Preparation(check.Model)
	if before.Version == 0 || before.WindowBytes != 480 || before.StrideBytes != 360 ||
		before.QueryTemplate != "{query}" || before.DocumentTemplate != cfg.DocumentTemplate {
		t.Fatalf("preparation = %+v", before)
	}
	for _, override := range []Config{
		{EndpointConfig: cfg.EndpointConfig, DocumentTemplate: "{document}"},
		{EndpointConfig: cfg.EndpointConfig, DocumentTemplate: cfg.DocumentTemplate, QueryTemplate: "Find: {query}"},
		{EndpointConfig: cfg.EndpointConfig, DocumentTemplate: cfg.DocumentTemplate, WindowBytes: 960, StrideBytes: 720},
	} {
		other, err := Open(t.Context(), override)
		if err != nil {
			t.Fatal(err)
		}
		after := other.Preparation(check.Model)
		other.Close()
		if before == after {
			t.Fatalf("changed forms retained the same preparation: %+v", after)
		}
	}
}

func TestCheckAfterRecoveryDetectsSameNameAndWidthReplacement(t *testing.T) {
	var state atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request, inputs []string) {
		s := state.Load()
		if s == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		vectors := make([][]float32, len(inputs))
		for i := range vectors {
			vectors[i] = axis(3, i)
			if s == 2 {
				vectors[i][i] = -1
			}
		}
		writeVectors(w, "stable-server-name", vectors)
	}, 0)
	before, err := c.Check(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	state.Store(1)
	_, err = c.Check(t.Context(), &before.Model)
	assertWarning(t, err, Embedder, Unavailable)
	state.Store(2)
	after, err := c.Check(t.Context(), &before.Model)
	if err != nil || len(after.Warnings) != 1 {
		t.Fatalf("check after recovery = %+v, %v", after, err)
	}
	assertWarning(t, after.Warnings[0], Embedder, ModelChanged)
	periodic, err := c.Check(t.Context(), &after.Model)
	if err != nil || len(periodic.Warnings) != 0 {
		t.Fatalf("unchanged periodic check = %+v, %v", periodic, err)
	}
}

// The scored Qwen3 form uses 1,600-byte windows; other models keep windows
// that fit small contexts, and either can be set.
func TestPreparationWindowsByModelAndOverride(t *testing.T) {
	c, err := Open(t.Context(), Config{EndpointConfig: EndpointConfig{Endpoint: "http://127.0.0.1:9/v1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	qwen := c.Preparation(Model{Name: "Qwen3-Embedding-0.6B-Q8_0.gguf", Dimensions: 1024})
	other := c.Preparation(Model{Name: "unknown-model", Dimensions: 8})
	if qwen.WindowBytes != 1600 || qwen.StrideBytes != 1200 || qwen.DocumentTemplate != "{document}" ||
		qwen.QueryTemplate != "Instruct: "+Qwen3Task+"\nQuery:{query}" || other.WindowBytes != 480 || other.StrideBytes != 360 {
		t.Fatalf("qwen=%+v other=%+v", qwen, other)
	}
	set, err := Open(t.Context(), Config{EndpointConfig: EndpointConfig{Endpoint: "http://127.0.0.1:9/v1"}, WindowBytes: 800, StrideBytes: 600})
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	if p := set.Preparation(Model{Name: "Qwen3-Embedding-0.6B", Dimensions: 1024}); p.WindowBytes != 800 || p.StrideBytes != 600 {
		t.Fatalf("override=%+v", p)
	}
	for _, bad := range [][2]int{{800, 0}, {0, 600}, {32, 16}, {800, 900}} {
		if _, err := Open(t.Context(), Config{EndpointConfig: EndpointConfig{Endpoint: "http://127.0.0.1:9/v1"}, WindowBytes: bad[0], StrideBytes: bad[1]}); err == nil {
			t.Fatalf("windows %v were accepted", bad)
		}
	}
	// A body longer than one window is split into Qwen3-sized passages.
	var inputs []string
	server := httptest.NewServer(fakeHandler(t, func(w http.ResponseWriter, _ *http.Request, in []string) {
		inputs = append(inputs, in...)
		vectors := make([][]float32, len(in))
		for i := range vectors {
			vectors[i] = axis(3, 0)
		}
		writeVectors(w, "Qwen3-Embedding-0.6B", vectors)
	}))
	defer server.Close()
	q, err := Open(t.Context(), Config{EndpointConfig: EndpointConfig{Endpoint: server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	body := strings.Repeat("word ", 700)
	passages, err := q.Index(t.Context(), Model{Name: "Qwen3-Embedding-0.6B", Dimensions: 3}, []string{body})
	if err != nil || len(passages[0]) != 3 || passages[0][0].Length != 1600 || passages[0][1].Offset > 1200+240 {
		t.Fatalf("passages=%+v err=%v", passages, err)
	}
}
