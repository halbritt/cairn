package embeddings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

type testResponseRow struct {
	Index     int       `json:"index"`
	Embedding []float32 `json:"embedding"`
}

func axis(width, component int) []float32 {
	v := make([]float32, width)
	v[component] = 1
	return v
}

func writeVectors(w http.ResponseWriter, vectors [][]float32) {
	rows := make([]testResponseRow, len(vectors))
	for i, v := range vectors {
		// The server chooses reply order independently of input order.
		rows[len(rows)-i-1] = testResponseRow{Index: i, Embedding: v}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"model": "unchecked response label", "data": rows})
}

type fakeEmbed func(w http.ResponseWriter, r *http.Request, inputs []string)

func fakeServer(t *testing.T, p Preset, work fakeEmbed, alter func(call int, vectors [][]float32)) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(fakeHandler(t, p, work, alter))
	t.Cleanup(server.Close)
	return server
}

func fakeHandler(t *testing.T, p Preset, work fakeEmbed, alter func(call int, vectors [][]float32)) http.Handler {
	t.Helper()
	refs, err := references()
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/embeddings" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request: %v", r)
			w.WriteHeader(400)
			return
		}
		var req Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("bad request: %v", err)
			w.WriteHeader(400)
			return
		}
		if req.EncodingFormat != "float" || req.Model != p.Model {
			t.Errorf("unexpected wire options: encoding=%q, model=%q", req.EncodingFormat, req.Model)
		}
		call := int(calls.Add(1))
		switch call {
		case 1:
			probes := refs[p.Name]
			if len(req.Input) != len(probes) {
				t.Errorf("expected %d probes, got %d", len(probes), len(req.Input))
				w.WriteHeader(400)
				return
			}
			vectors := make([][]float32, len(probes))
			for i, probe := range probes {
				want := probe.Text
				if probe.Query && p.Name == BGE {
					want = p.QueryPrefix + want
				}
				if probe.Query && p.Name == Qwen {
					want = "Instruct: Given a web search query, retrieve relevant passages that answer the query\nQuery:" + want
				}
				if req.Input[i] != want {
					t.Errorf("probe %d input = %q, want %q", i, req.Input[i], want)
				}
				vectors[i] = append([]float32(nil), probe.Vector...)
			}
			if alter != nil {
				alter(call, vectors)
			}
			writeVectors(w, vectors)
		case 2, 3:
			if len(req.Input) != 2 || len(req.Input[0]) != p.MaxInputBytes || len(req.Input[1]) != p.MaxInputBytes {
				t.Errorf("expected two maximum-length probes, got %d", len(req.Input))
			}
			vectors := [][]float32{axis(p.NativeDimensions, 0), axis(p.NativeDimensions, 1)}
			if alter != nil {
				alter(call, vectors)
			}
			writeVectors(w, vectors)
		default:
			if work == nil {
				t.Error("unexpected request after verification")
				w.WriteHeader(400)
				return
			}
			work(w, r, req.Input)
		}
	})
}

func testClient(t *testing.T, name string, dimensions int, work fakeEmbed, timeout time.Duration) *Client {
	t.Helper()
	p, err := LookupPreset(name, dimensions)
	if err != nil {
		t.Fatal(err)
	}
	server := fakeServer(t, p, work, nil)
	client, err := Open(t.Context(), Config{Endpoint: server.URL, Preset: name, Dimensions: dimensions, RequestTimeout: timeout})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func TestPresetsAndQueryProjection(t *testing.T) {
	for _, tc := range []struct {
		name, wantName, query string
		dim, width, limit     int
	}{
		{"", BGE, "Represent this sentence for searching relevant passages: retry tests", 384, 384, 512},
		{Qwen, Qwen, "Instruct: Given a coding agent's question, retrieve relevant project decisions, implementation details, troubleshooting evidence and prior work from its memory.\nQuery:retry tests", 512, 1024, 2047},
	} {
		t.Run(tc.wantName, func(t *testing.T) {
			c := testClient(t, tc.name, tc.dim, func(w http.ResponseWriter, _ *http.Request, inputs []string) {
				if !reflect.DeepEqual(inputs, []string{tc.query}) {
					t.Errorf("inputs = %q, want %q", inputs, tc.query)
				}
				v := axis(tc.width, 2)
				v[5] = 2
				if tc.width > tc.dim {
					v[tc.width-1] = 100
				}
				writeVectors(w, [][]float32{v})
			}, 0)
			if p := c.Preset(); p.Name != tc.wantName || p.MaxInputTokens != tc.limit || p.FormatDocument("sample") != "sample" {
				t.Fatalf("preset: %+v", p)
			}
			out, err := c.Query(t.Context(), "retry tests")
			if err != nil || len(out) != tc.dim || out[2] < 0.4 || math.Abs(normSquared(out)-1) > 1e-6 {
				t.Fatalf("dimension/projection: %d, %v", len(out), err)
			}
			if _, err := c.Query(t.Context(), strings.Repeat("x", c.preset.MaxInputBytes)); !errors.Is(err, ErrInputTooLong) {
				t.Fatalf("expected length error for formatted query, got %v", err)
			}
		})
	}
}

func TestCanaryRefusesIncompatibleServer(t *testing.T) {
	for _, name := range []string{BGE, Qwen} {
		for _, mode := range []string{"compatible variation", "same-width wrong model", "wrong query format", "truncated document", "truncated query"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				p, _ := LookupPreset(name, 0)
				server := fakeServer(t, p, nil, func(call int, vectors [][]float32) {
					switch {
					case call == 1 && mode == "compatible variation":
						for _, v := range vectors {
							v[11] += 0.02
						}
					case call == 1 && mode == "same-width wrong model":
						vectors[0] = axis(p.NativeDimensions, 1)
					case call == 1 && mode == "wrong query format":
						vectors[2] = vectors[0]
					case call == 2 && mode == "truncated document", call == 3 && mode == "truncated query":
						vectors[1] = vectors[0]
					}
				})
				client, err := Open(t.Context(), Config{Endpoint: server.URL + "/v1", Preset: name})
				if mode == "compatible variation" {
					if err != nil {
						t.Fatal(err)
					}
					client.Close()
				} else if client != nil || !errors.Is(err, ErrIncompatible) {
					t.Fatalf("expected incompatibility, got client=%v error=%v", client != nil, err)
				}
			})
		}
	}
}

func TestIndexSplitsAndRetainsEveryByte(t *testing.T) {
	var batches atomic.Int32
	c := testClient(t, BGE, 0, func(w http.ResponseWriter, _ *http.Request, inputs []string) {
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
			vectors[i] = axis(384, int(input[0]))
		}
		writeVectors(w, vectors)
	}, 0)
	notes := []string{"😀aa", strings.Repeat(" abcあ😀é \n", 105), "     ", "", "xyz"}
	out, err := c.Index(t.Context(), notes)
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
	if _, err := c.Index(t.Context(), []string{"\xff"}); err == nil {
		t.Fatal("invalid UTF-8 accepted")
	}
}

func TestIndexCannotSplitOneRune(t *testing.T) {
	c := testClient(t, Qwen, 0, func(w http.ResponseWriter, _ *http.Request, _ []string) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	}, 0)
	result, err := c.Index(t.Context(), []string{"😀"})
	if result != nil || !errors.Is(err, ErrInputTooLong) {
		t.Fatalf("result=%v, error=%v", result, err)
	}
}

func TestDamagedResponses(t *testing.T) {
	for name, data := range map[string]string{
		"missing":        `{"data":[]}`,
		"duplicate":      `{"data":[{"index":0,"embedding":[1]},{"index":0,"embedding":[1]}]}`,
		"no index":       `{"data":[{"embedding":[1]}]}`,
		"out of range":   `{"data":[{"index":1,"embedding":[1]}]}`,
		"width":          `{"data":[{"index":0,"embedding":[1]}]}`,
		"mixed width":    `{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[1,2]}]}`,
		"null component": `{"data":[{"index":0,"embedding":[null,1]}]}`,
		"overflow":       `{"data":[{"index":0,"embedding":[1e300]}]}`,
		"invalid JSON":   `{"data":[`,
		"trailing JSON":  `{"data":[]}{}`,
		"zero vector":    `{"data":[{"index":0,"embedding":[` + strings.Repeat("0,", 383) + `0]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			c := Client{preset: Preset{NativeDimensions: 384}}
			count := 1
			if name == "duplicate" || name == "mixed width" {
				count = 2
			}
			if out, err := c.decode([]byte(data), count); out != nil || err == nil {
				t.Fatalf("damaged input accepted: %v, %v", out, err)
			}
		})
	}
}

func TestRetryTimeoutAndRefusal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first int
		count int32
		err   error
	}{
		{"rate limited", 429, 2, nil},
		{"unavailable", 503, 2, nil},
		{"transport timeout", 0, 2, nil},
		{"length refused", 400, 1, ErrInputTooLong},
		{"authentication refused", 401, 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := testClient(t, BGE, 0, func(w http.ResponseWriter, r *http.Request, _ []string) {
				if calls.Add(1) != 1 {
					writeVectors(w, [][]float32{axis(384, 0)})
					return
				}
				if tc.first == 0 {
					<-r.Context().Done()
					return
				}
				w.WriteHeader(tc.first)
				if tc.first == 400 {
					fmt.Fprint(w, `{"error":{"message":"input (513 tokens) is too large to process. increase the physical batch size","type":"invalid_request_error"}}`)
				}
				fmt.Fprint(w, "reflected private test text")
			}, 200*time.Millisecond)
			_, err := c.Query(t.Context(), "sample question")
			if calls.Load() != tc.count || (tc.count == 1 && err == nil) || (tc.count > 1 && err != nil) ||
				(tc.err != nil && !errors.Is(err, tc.err)) || (err != nil && strings.Contains(err.Error(), "private test text")) {
				t.Fatalf("calls=%d, error=%v", calls.Load(), err)
			}
		})
	}
}

func TestQueryBypassesActiveIndexAndBlocksNextBatch(t *testing.T) {
	indexStarted := make(chan struct{})
	indexRelease := make(chan struct{})
	queryStarted := make(chan struct{})
	queryRelease := make(chan struct{})
	events := make(chan string, 8)
	var indexCalls atomic.Int32
	c := testClient(t, BGE, 0, func(w http.ResponseWriter, r *http.Request, inputs []string) {
		if strings.HasPrefix(inputs[0], bgeQueryPrefix) {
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
			vectors[i] = axis(384, i)
		}
		writeVectors(w, vectors)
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
		_, err := c.Index(ctx, []string{"one", "two", "three", "four", "five"})
		indexed <- err
	}()
	wait(indexStarted)
	go func() {
		_, err := c.Query(ctx, "where is the report?")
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

func TestOpenDistinguishesRefusalFromOutage(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}))
			defer server.Close()
			client, err := Open(t.Context(), Config{Endpoint: server.URL})
			if client != nil || err == nil || errors.Is(err, ErrIncompatible) != (status == http.StatusBadRequest) {
				t.Fatalf("HTTP %d: client returned=%v, error=%v", status, client != nil, err)
			}
		})
	}
}
