package semantic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"syscall"

	"github.com/halbritt/cairn/internal/embeddings"
	"github.com/halbritt/cairn/internal/statefile"
)

// EmbeddingSettingsFile, in Cairn's data directory, makes the API search with
// an embedding server the user runs. Without it nothing changes.
const (
	EmbeddingSettingsFile   = "embeddings.json"
	EmbeddingSettingsSchema = "cairn.embeddings/1"
)

// EmbeddingServer is one server and the owner's decision about it. A server
// on this machine needs no permission. "owner-machine" names the owner's own
// machine by host name. "allow-private" allows questions and shareable notes,
// never local-only notes, for the exact URL and address.
type EmbeddingServer struct {
	URL        string `json:"url"`
	Model      string `json:"model,omitempty"`
	Permission string `json:"permission,omitempty"`
	Address    string `json:"address,omitempty"`
}

type EmbeddingSettings struct {
	Schema           string           `json:"schema"`
	Embedder         EmbeddingServer  `json:"embedder"`
	Reranker         *EmbeddingServer `json:"reranker,omitempty"`
	RerankResults    int              `json:"rerank_results,omitempty"`
	QueryTemplate    string           `json:"query_template,omitempty"`
	DocumentTemplate string           `json:"document_template,omitempty"`
	WindowBytes      int              `json:"window_bytes,omitempty"`
	StrideBytes      int              `json:"stride_bytes,omitempty"`
}

// ReadEmbeddingSettings returns nil when the file does not exist.
func ReadEmbeddingSettings(path string) (*EmbeddingSettings, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Geteuid()) {
		return nil, fmt.Errorf("%s must be a regular owner-only file owned by the current user", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, 64*1024))
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var s EmbeddingSettings
	if err = decoder.Decode(&s); err != nil {
		return nil, fmt.Errorf("invalid %s: %v", path, err)
	}
	if decoder.More() {
		return nil, fmt.Errorf("invalid %s: expected one object", path)
	}
	if err = s.Validate(); err != nil {
		return nil, fmt.Errorf("invalid %s: %v", path, err)
	}
	return &s, nil
}

// WriteEmbeddingSettings replaces the file atomically with owner-only access.
func WriteEmbeddingSettings(path string, s EmbeddingSettings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return statefile.Replace(path, append(raw, '\n'))
}

func (s EmbeddingSettings) Validate() error {
	if s.Schema != EmbeddingSettingsSchema {
		return fmt.Errorf("schema must be %s", EmbeddingSettingsSchema)
	}
	if s.RerankResults != 0 && (s.RerankResults < 2 || s.RerankResults > 100) {
		return errors.New("rerank_results must be from 2 to 100")
	}
	servers := []EmbeddingServer{s.Embedder}
	if s.Reranker != nil {
		servers = append(servers, *s.Reranker)
	}
	for _, server := range servers {
		if server.URL == "" {
			return errors.New("a server needs a url")
		}
		switch server.Permission {
		case "", string(embeddings.OwnerMachine):
			if server.Address != "" {
				return errors.New("address belongs to allow-private")
			}
		case string(embeddings.AllowPrivate):
			if ip, err := netip.ParseAddr(server.Address); err != nil || !ip.IsValid() {
				return errors.New("allow-private needs the granted address")
			}
		default:
			return fmt.Errorf("unknown permission %q", server.Permission)
		}
	}
	return nil
}

// Depth is the number of leading results the reranker orders.
func (s EmbeddingSettings) Depth() int {
	if s.RerankResults == 0 {
		return DefaultRerankResults
	}
	return s.RerankResults
}

func (e EmbeddingServer) endpoint() embeddings.EndpointConfig {
	cfg := embeddings.EndpointConfig{Endpoint: e.URL, Model: e.Model}
	switch e.Permission {
	case string(embeddings.OwnerMachine):
		cfg.Grants = []embeddings.Grant{{Destination: embeddings.Destination{Endpoint: e.URL}, Permission: embeddings.OwnerMachine}}
	case string(embeddings.AllowPrivate):
		ip, _ := netip.ParseAddr(e.Address)
		cfg.Grants = []embeddings.Grant{{Destination: embeddings.Destination{Endpoint: e.URL, IP: ip}, Permission: embeddings.AllowPrivate}}
	}
	return cfg
}

// OpenEmbedder resolves and authorizes the embedding server without sending
// anything to it.
func (s EmbeddingSettings) OpenEmbedder(ctx context.Context) (*embeddings.Client, error) {
	return embeddings.Open(ctx, embeddings.Config{EndpointConfig: s.Embedder.endpoint(),
		QueryTemplate: s.QueryTemplate, DocumentTemplate: s.DocumentTemplate,
		WindowBytes: s.WindowBytes, StrideBytes: s.StrideBytes})
}

// OpenReranker returns nil when no reranker is configured.
func (s EmbeddingSettings) OpenReranker(ctx context.Context) (*embeddings.Reranker, error) {
	if s.Reranker == nil {
		return nil, nil
	}
	return embeddings.OpenReranker(ctx, s.Reranker.endpoint())
}

// mayReceiveLocal reports whether local-only notes may go to a server opened
// with this permission: only this machine and the owner's named machines.
func mayReceiveLocal(p embeddings.Permission) bool {
	return p == embeddings.LocalMachine || p == embeddings.OwnerMachine
}
