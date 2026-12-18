package main

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/semantic"
)

func fakeEmbeddingServer(t *testing.T, listen string, requests *atomic.Int64) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var req struct {
			Input     []string
			Documents []string
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if r.URL.Path == "/v1/rerank" {
			results := []map[string]any{}
			for i := range req.Documents {
				results = append(results, map[string]any{"index": i, "relevance_score": float64(i)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
			return
		}
		data := []map[string]any{}
		for i, in := range req.Input {
			v := []float64{0.1, 0.1, 0.1, 0.1}
			v[len(in)%4] += float64(len(in))
			v[strings.Count(in, "e")%4] += 3
			data = append(data, map[string]any{"index": i, "embedding": v})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "fake-embedder", "data": data})
	}))
	if listen != "" {
		l, err := net.Listen("tcp", listen)
		if err != nil {
			t.Skip(err)
		}
		server.Listener.Close()
		server.Listener = l
	}
	server.Start()
	t.Cleanup(server.Close)
	return server
}

func TestEmbeddingsUseAndOff(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CAIRN_HOME", home)
	fakeSystemctl(t, home)
	var requests atomic.Int64
	server := fakeEmbeddingServer(t, "", &requests)
	second := fakeEmbeddingServer(t, "", &requests)
	out, err := embeddingsUse(t.Context(), []string{server.URL, "--rerank", server.URL + "/v1", "--rerank", second.URL, "--rerank-results", "30"})
	if err != nil {
		t.Fatal(err)
	}
	result := out.(embeddingsUseResult)
	if len(result.Embedders) != 1 || result.Embedders[0].Permission != "local-machine" || result.Embedders[0].Model != "fake-embedder" || result.Embedders[0].Dimensions != 4 ||
		len(result.Rerankers) != 2 || result.RerankResults != 30 || result.Service != "restarted cairn-api.service" {
		t.Fatalf("use: %+v", result)
	}
	path := filepath.Join(home, semantic.EmbeddingSettingsFile)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("settings file: %v %v", info, err)
	}
	settings, err := semantic.ReadEmbeddingSettings(path)
	if err != nil || settings.Embedders[0].URL != server.URL+"/v1/embeddings" || len(settings.Rerankers) != 2 || settings.Rerankers[0].URL != server.URL+"/v1/rerank" || settings.Rerankers[1].URL != second.URL+"/v1/rerank" || settings.Depth() != 30 {
		t.Fatalf("saved settings: %+v %v", settings, err)
	}
	off, err := embeddingsOff(t.Context(), nil)
	if err != nil || !off.(embeddingsOffResult).Removed {
		t.Fatalf("off: %+v %v", off, err)
	}
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("off kept the settings")
	}
}

// A server on another machine is refused before anything is sent to it,
// unless the owner names it as theirs or allows private use.
func TestEmbeddingsUseRefusesAnotherMachine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CAIRN_HOME", home)
	fakeSystemctl(t, home)
	address := ""
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ip, ok := a.(*net.IPNet); ok && ip.IP.To4() != nil && !ip.IP.IsLoopback() && !ip.IP.IsLinkLocalUnicast() {
				address = ip.IP.String()
				break
			}
		}
	}
	if address == "" {
		t.Skip("no non-loopback IPv4 address")
	}
	var requests atomic.Int64
	server := fakeEmbeddingServer(t, net.JoinHostPort(address, "0"), &requests)
	_, err := embeddingsUse(t.Context(), []string{server.URL})
	var coded *core.Error
	if !errors.As(err, &coded) || coded.Code != "INVALID_REQUEST" || !strings.Contains(err.Error(), "--allow-private") {
		t.Fatalf("remote server accepted: %v", err)
	}
	if requests.Load() != 0 {
		t.Fatal("a refused server received a request")
	}
	if _, err = os.Stat(filepath.Join(home, semantic.EmbeddingSettingsFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refused server was saved")
	}
	out, err := embeddingsUse(t.Context(), []string{server.URL, "--allow-private", "--no-restart"})
	if err != nil {
		t.Fatal(err)
	}
	if r := out.(embeddingsUseResult); r.Embedders[0].Permission != "allow-private" || r.Service != "restart cairn-api.service to apply the setting" {
		t.Fatalf("allow-private: %+v", r)
	}
	settings, err := semantic.ReadEmbeddingSettings(filepath.Join(home, semantic.EmbeddingSettingsFile))
	if err != nil || settings.Embedders[0].Address != address {
		t.Fatalf("grant: %+v %v", settings, err)
	}
}

func TestEmbeddingsBackup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CAIRN_HOME", home)
	fakeSystemctl(t, home)
	var requests atomic.Int64
	a, b := fakeEmbeddingServer(t, "", &requests), fakeEmbeddingServer(t, "", &requests)
	out, err := embeddingsUse(t.Context(), []string{a.URL, "--backup", b.URL})
	if err != nil || len(out.(embeddingsUseResult).Embedders) != 2 {
		t.Fatalf("backup: %v %v", out, err)
	}
	wrong := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input []string }
		json.NewDecoder(r.Body).Decode(&req)
		var data []map[string]any
		for i := range req.Input {
			data = append(data, map[string]any{"index": i, "embedding": []int{1, 2, 3, 4}})
		}
		json.NewEncoder(w).Encode(map[string]any{"model": "fake-embedder", "data": data})
	}))
	defer wrong.Close()
	for _, url := range []string{a.URL + "/v1/embeddings", wrong.URL} {
		if _, err = embeddingsUse(t.Context(), []string{a.URL, "--backup", url}); err == nil {
			t.Fatalf("accepted %s", url)
		}
	}
	s, err := semantic.ReadEmbeddingSettings(filepath.Join(home, semantic.EmbeddingSettingsFile))
	if err != nil || len(s.Embedders) != 2 || s.Embedders[0].URL != a.URL+"/v1/embeddings" || s.Embedders[1].URL != b.URL+"/v1/embeddings" {
		t.Fatalf("settings changed: %+v %v", s, err)
	}
}
