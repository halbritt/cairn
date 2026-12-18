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
	"slices"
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
// machine by host name. "allow-private" allows questions and notes to go to the
// exact URL and address.
type EmbeddingServer struct {
	URL        string `json:"url"`
	Model      string `json:"model,omitempty"`
	Permission string `json:"permission,omitempty"`
	Address    string `json:"address,omitempty"`
}

// EmbeddingSettings names the embedding server and up to MaxRerankers
// rerankers that run the same model. One search uses one reranker for all
// its documents, so scores are never mixed. Embedders lists the primary first,
// followed by an optional compatible backup.
type EmbeddingSettings struct {
	Schema           string            `json:"schema"`
	Embedders        []EmbeddingServer `json:"embedders"`
	Rerankers        []EmbeddingServer `json:"rerankers,omitempty"`
	RerankResults    int               `json:"rerank_results,omitempty"`
	QueryTemplate    string            `json:"query_template,omitempty"`
	DocumentTemplate string            `json:"document_template,omitempty"`
	WindowBytes      int               `json:"window_bytes,omitempty"`
	StrideBytes      int               `json:"stride_bytes,omitempty"`
}

// MaxRerankers bounds the reranker list.
const MaxRerankers = 8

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
	if len(s.Embedders) < 1 || len(s.Embedders) > 2 {
		return errors.New("embedders must name a primary and optionally one backup")
	}
	if len(s.Embedders) == 2 && s.Embedders[0].URL == s.Embedders[1].URL {
		return errors.New("the backup must differ from the primary")
	}
	if len(s.Rerankers) > MaxRerankers {
		return fmt.Errorf("at most %d rerankers", MaxRerankers)
	}
	seen := map[string]bool{}
	for _, r := range s.Rerankers {
		if seen[r.URL] {
			return errors.New("a reranker is listed twice")
		}
		seen[r.URL] = true
		if r.Model != s.Rerankers[0].Model {
			return errors.New("all rerankers must name the same model")
		}
	}
	for _, server := range append(slices.Clone(s.Embedders), s.Rerankers...) {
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
	return s.OpenEmbedderAt(ctx, 0)
}

// OpenEmbedderAt resolves each destination against its own grant.
func (s EmbeddingSettings) OpenEmbedderAt(ctx context.Context, i int) (*embeddings.Client, error) {
	if i < 0 || i >= len(s.Embedders) {
		return nil, errors.New("missing embedder")
	}
	return embeddings.Open(ctx, embeddings.Config{EndpointConfig: s.Embedders[i].endpoint(),
		QueryTemplate: s.QueryTemplate, DocumentTemplate: s.DocumentTemplate,
		WindowBytes: s.WindowBytes, StrideBytes: s.StrideBytes})
}

// OpenReranker resolves and authorizes a reranker without sending anything
// to it.
func (e EmbeddingServer) OpenReranker(ctx context.Context) (*embeddings.Reranker, error) {
	return embeddings.OpenReranker(ctx, e.endpoint())
}
