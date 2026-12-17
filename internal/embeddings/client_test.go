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
	if reason != ModelChanged && !strings.Contains(w.Error(), fallback) {
		t.Errorf("warning missing fallback: %v", w)
	}
}

func TestCheckDiscoversAndReportsModelChange(t *testing.T) {
	var stage atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request, inputs []string) {
		name := "invented-embedder"
		width, drift := 3, false
		switch stage.Load() {
		case 1:
			drift = true
		case 2:
			name = "another-invented-embedder"
		case 3:
			width = 7
		case 4:
			name = ""
		case 5:
			name, drift = "", true
		}
		vectors := make([][]float32, len(inputs))
		for i := range vectors {
			vectors[i] = axis(width, i%width)
			if drift {
				vectors[i][(i+1)%width] = 0.01
			}
			if stage.Load() == 6 {
				vectors[i][i%width] = -1
			}
		}
		writeVectors(w, name, vectors)
	}, 0)
	first, err := c.Check(t.Context(), nil)
	if err != nil || first.Warning != nil || first.Model.Name != "invented-embedder" || first.Model.Dimensions != 3 || len(first.Model.Probes) != 3 {
		t.Fatalf("first check = %+v, %v", first, err)
	}
	for i, wantChange := range []bool{false, true, true, false, false, true} {
		stage.Store(int32(i + 1))
		next, err := c.Check(t.Context(), &first.Model)
		if err != nil || (next.Warning != nil) != wantChange {
			t.Fatalf("stage %d: check = %+v, %v", i+1, next, err)
		}
		if wantChange {
			assertWarning(t, next.Warning, Embedder, ModelChanged)
		}
		if i == 2 && next.Model.Dimensions != 7 {
			t.Fatalf("new model width = %d", next.Model.Dimensions)
		}
		if i == 2 {
			if out, err := c.Query(t.Context(), next.Model, "Where is the kite?"); err != nil || len(out) != 7 {
				t.Fatalf("query with new model = %v, %v", out, err)
			}
			out, err := c.Query(t.Context(), first.Model, "Where is the kite?")
			assertWarning(t, err, Embedder, ModelChanged)
			if out != nil {
				t.Fatal("returned a vector for the old generation")
			}
		}
	}
}

func TestQueryUsesReportedFormatAndOverride(t *testing.T) {
	const q = "Where is the kite?"
	for _, tc := range []struct{ name, override, want string }{
		{"Qwen/Qwen3-Embedding-0.6B", "", "Instruct: Retrieve saved notes relevant to the question.\nQuery:" + q},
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

func TestIndexSplitsAndRetainsEveryByte(t *testing.T) {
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
			if len(input) > 5 {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":{"type":"exceed_context_size_error"}}`)
				return
			}
			vectors[i] = axis(256, int(input[0]))
		}
		writeVectors(w, "", vectors)
	}, 0)
	notes := []string{"😀aa", strings.Repeat(" abcあ😀é \n", 105), "     ", "", "xyz"}
	out, err := c.Index(t.Context(), Model{Dimensions: 256}, notes)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(notes) || batches.Load() == 0 || len(out[3]) != 0 {
		t.Fatalf("bad note grouping: %d results, %d batches", len(out), batches.Load())
	}
	for i, v := range out {
		covered := 0
		last := -1
		for _, span := range v {
			end := span.Offset + span.Length
			if span.Offset < last || span.Offset > covered || span.Length > 5 || !utf8.ValidString(notes[i][span.Offset:end]) ||
				span.Vector[notes[i][span.Offset]] != 1 {
				t.Fatalf("corrupt or misordered span in note %d: %d:%d", i, span.Offset, end)
			}
			last, covered = span.Offset, max(covered, end)
		}
		if covered != len(notes[i]) {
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
	queryStarted := make(chan struct{})
	queryRelease := make(chan struct{})
	events := make(chan string, 8)
	var indexCalls atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, r *http.Request, inputs []string) {
		if inputs[0] == "where is the kite?" {
			events <- "query"
			close(queryStarted)
			select {
			case <-queryRelease:
			case <-r.Context().Done():
				return
			}
		} else {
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

	indexed, queried := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := c.Index(ctx, Model{Dimensions: 8}, []string{"one", "two", "three", "four", "five"})
		indexed <- err
	}()
	wait(indexStarted)
	go func() {
		_, err := c.Query(ctx, Model{Dimensions: 8}, "where is the kite?")
		queried <- err
	}()
	wait(queryStarted)
	close(indexRelease)
	// The active query holds admission even after the first batch finishes.
	if first, second := <-events, <-events; first != "index" || second != "query" {
		t.Fatalf("unexpected order: %s, %s", first, second)
	}
	select {
	case event := <-events:
		t.Fatalf("sent %s while query was active", event)
	case <-time.After(30 * time.Millisecond):
	}
	close(queryRelease)
	for _, done := range []<-chan error{queried, indexed} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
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
