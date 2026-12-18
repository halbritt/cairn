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
	out, err := embeddingsUse(t.Context(), []string{server.URL, "--rerank", server.URL + "/v1", "--rerank-results", "30"})
	if err != nil {
		t.Fatal(err)
	}
	result := out.(embeddingsUseResult)
	if result.Embedder.Permission != "local-machine" || result.Embedder.Model != "fake-embedder" || result.Embedder.Dimensions != 4 ||
		result.Reranker == nil || result.RerankResults != 30 || result.Service != "restarted cairn-api.service" {
		t.Fatalf("use: %+v", result)
	}
	path := filepath.Join(home, semantic.EmbeddingSettingsFile)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("settings file: %v %v", info, err)
	}
	settings, err := semantic.ReadEmbeddingSettings(path)
	if err != nil || settings.Embedder.URL != server.URL+"/v1/embeddings" || settings.Reranker.URL != server.URL+"/v1/rerank" || settings.Depth() != 30 {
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
	if r := out.(embeddingsUseResult); r.Embedder.Permission != "allow-private" || r.Service != "restart cairn-api.service to apply the setting" {
		t.Fatalf("allow-private: %+v", r)
	}
	settings, err := semantic.ReadEmbeddingSettings(filepath.Join(home, semantic.EmbeddingSettingsFile))
	if err != nil || settings.Embedder.Address != address {
		t.Fatalf("grant: %+v %v", settings, err)
	}
}
