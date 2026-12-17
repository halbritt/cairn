package embeddings

import (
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
)

func TestRerankStableOrder(t *testing.T) {
	docs := []string{"A sparrow perched on a twig.", "The kite caught the wind.", "The kite landed in a tree."}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req RerankRequest
		err := json.NewDecoder(r.Body).Decode(&req)
		if err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/rerank" ||
			req.Model != "request-reranker" || req.Query != "Where is the kite?" || req.TopN != len(docs) || !reflect.DeepEqual(req.Documents, docs) {
			t.Errorf("unexpected rerank request: %+v, %v", req, err)
		}
		fmt.Fprint(w, `{"results":[{"index":2,"relevance_score":0.75},{"index":0,"relevance_score":-0.1},{"index":1,"relevance_score":0.75}]}`)
	}))
	defer server.Close()
	r, err := OpenReranker(t.Context(), EndpointConfig{Endpoint: server.URL + "/v1", Model: "request-reranker"})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	order, err := r.Rerank(t.Context(), "Where is the kite?", docs)
	if err != nil || !reflect.DeepEqual(order, []int{1, 2, 0}) {
		t.Fatalf("rerank = %v, %v", order, err)
	}
}

func TestRerankerWarnings(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		reason Reason
	}{
		{0, "", Slow},
		{404, "reflected synthetic text", Unavailable},
		{503, "reflected synthetic text", Unavailable},
		{500, "reflected synthetic text", Failed},
		{200, `{"results":[{"index":0,"relevance_score":null}]}`, Failed},
		{200, `{"results":[{"relevance_score":0.4}]}`, Failed},
		{200, `{"results":[]}`, Failed},
	} {
		t.Run(fmt.Sprint(tc.status, tc.body), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.status == 0 {
					// Drain the request so the server notices client cancellation.
					var req RerankRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					<-r.Context().Done()
					return
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			r, err := OpenReranker(t.Context(), EndpointConfig{Endpoint: server.URL + "/v1/rerank", RequestTimeout: 150 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			order, err := r.Rerank(t.Context(), "Where is the kite?", []string{"reflected synthetic text"})
			assertWarning(t, err, RerankServer, tc.reason)
			if order != nil || strings.Contains(err.Error(), "reflected synthetic text") {
				t.Fatalf("invalid response produced order or echoed text: %v, %v", order, err)
			}
		})
	}
}

func TestRerankRedirect(t *testing.T) {
	var forwarded atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { forwarded.Add(1) }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.URL+"/v1/rerank")
		w.WriteHeader(307)
	}))
	defer redirect.Close()
	r, err := OpenReranker(t.Context(), EndpointConfig{Endpoint: redirect.URL + "/v1/rerank"})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	_, err = r.Rerank(t.Context(), "kite", []string{"A paper kite."})
	if !errors.Is(err, ErrRedirect) || forwarded.Load() != 0 {
		t.Fatalf("redirect error=%v, forwards=%d", err, forwarded.Load())
	}
	assertWarning(t, err, RerankServer, Failed)
}

// The scored setup: long notes go in 6,000-byte windows with a 5,000-byte
// stride, at most 16 windows per request, and take their best window's
// score; a refused window is split rather than failing the call.
func TestRerankScoresWindowsAndSplitsRefusals(t *testing.T) {
	var requests [][]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req RerankRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Query != "kite" || req.TopN != len(req.Documents) {
			t.Errorf("request %+v, %v", req, err)
		}
		requests = append(requests, req.Documents)
		results := []string{}
		for i, doc := range req.Documents {
			if len(doc) > 5000 && strings.Contains(doc, "refuse") {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"message":"input is too large to process. increase the physical batch size"}}`)
				return
			}
			score := 0.1
			if strings.Contains(doc, "KITE") {
				score = 0.9
			}
			results = append(results, fmt.Sprintf(`{"index":%d,"relevance_score":%g}`, i, score))
		}
		fmt.Fprintf(w, `{"results":[%s]}`, strings.Join(results, ","))
	}))
	defer server.Close()
	r, err := OpenReranker(t.Context(), EndpointConfig{Endpoint: server.URL + "/v1/rerank"})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	long := strings.Repeat("word ", 2000) + "KITE " + strings.Repeat("word ", 400)
	notes := []string{"short note", long, "", strings.Repeat("refuse ", 900)}
	for range 14 {
		notes = append(notes, "filler")
	}
	scores, err := r.Scores(t.Context(), "kite", notes)
	if err != nil {
		t.Fatal(err)
	}
	if scores[0] != 0.1 || scores[1] != 0.9 || scores[2] != -math.MaxFloat64 || scores[3] != 0.1 {
		t.Fatalf("scores = %v", scores[:4])
	}
	if len(requests[0]) != 16 || len(requests[0][1]) > 6000 || len(requests[0][2]) > 6000 {
		t.Fatalf("first request has %d windows", len(requests[0]))
	}
	for _, docs := range requests {
		for _, doc := range docs {
			if doc == "" || doc == long {
				t.Fatal("sent an empty note or a long note whole")
			}
		}
	}
}
