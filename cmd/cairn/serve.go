package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
	"github.com/halbritt/cairn/semantic"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func serveLocal(ctx context.Context, dsn string, args []string) error {
	directory, err := dataDirectory()
	if err != nil {
		return err
	}
	f := flags("serve")
	config := f.String("identities", filepath.Join(directory, "identities.json"), "owner-only identity configuration")
	socket := f.String("socket", filepath.Join(directory, "api.sock"), "private Unix socket")
	listen := f.String("listen", "", "optional remote TCP listener")
	cert := f.String("tls-cert", "", "remote listener TLS certificate")
	key := f.String("tls-key", "", "remote listener TLS private key")
	proxy := f.Bool("tls-terminated-proxy", false, "explicit loopback backend for a deployment-managed HTTPS proxy")
	hostname, _ := os.Hostname()
	machine := f.String("machine-id", strings.ToLower(strings.SplitN(hostname, ".", 2)[0]), "local directory machine ID")
	semanticCommand := f.String("semantic-command", "", "optional absolute local CPU scoring executable")
	semanticStreamCommand := f.String("semantic-stream-command", "", "optional absolute reusable local CPU scoring executable")
	embeddingCommand := f.String("embedding-command", "", "optional absolute local embedding executable for persistent passage retrieval")
	rustConfigPath := f.String("semantic-rust-config", "", "optional absolute Rust worker configuration file; overrides active-embed.json")
	checkRustConfig := f.Bool("check-semantic-rust-config", false, "require and validate the selected Rust worker configuration without starting the API or worker")
	noSemanticRust := f.Bool("no-semantic-rust", false, "disable automatic selection of <data-dir>/semantic-rust/active-embed.json")
	semanticIdle := f.Duration("semantic-idle-timeout", 30*time.Second, "positive idle lifetime for the reusable semantic worker")
	if err = f.Parse(args); err != nil {
		return invalid(err.Error())
	}
	if f.NArg() != 0 {
		return invalid("unexpected serve arguments")
	}
	semanticModes := 0
	for _, path := range []string{*semanticCommand, *semanticStreamCommand, *embeddingCommand, *rustConfigPath} {
		if path != "" {
			semanticModes++
		}
	}
	if semanticModes > 1 {
		return invalid("choose one semantic command mode")
	}
	if *noSemanticRust && *rustConfigPath != "" {
		return invalid("cannot combine --no-semantic-rust with --semantic-rust-config")
	}
	rustConfig, err := resolveServeRustConfig(directory, *rustConfigPath, semanticModes == 0 && !*noSemanticRust)
	if err != nil {
		return err
	}
	if *checkRustConfig {
		if rustConfig == nil {
			return invalid("no Rust semantic configuration selected")
		}
		return nil
	}
	idleConfigured := false
	machineConfigured := false
	f.Visit(func(option *flag.Flag) {
		if option.Name == "machine-id" {
			machineConfigured = true
		}
		if option.Name == "semantic-idle-timeout" {
			idleConfigured = true
		}
	})
	if idleConfigured && *semanticStreamCommand == "" && (rustConfig == nil || rustConfig.Mode != semantic.RustStream) {
		return invalid("semantic-idle-timeout requires --semantic-stream-command or a Rust stream configuration")
	}
	if *semanticIdle <= 0 {
		return invalid("semantic idle timeout must be positive")
	}
	info, err := os.Lstat(*config)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Geteuid()) {
		return invalid("identity configuration must be a regular owner-only file owned by the current user")
	}
	file, err := os.Open(*config)
	if err != nil {
		return err
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, 128*1024))
	decoder.DisallowUnknownFields()
	var identities []localapi.Identity
	if err = decoder.Decode(&identities); err != nil {
		return invalid("invalid identity configuration")
	}
	var extra any
	if err = decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return invalid("expected one identity array")
	}
	sourceOpening, err := localapi.ParseSourceOpeningBinding(os.Getenv(localapi.SourceOpeningBindingEnv))
	if err != nil {
		return err
	}
	constraintsOff, err := localapi.ParseCampaignConstraints(os.Getenv(localapi.CampaignConstraintsEnv))
	if err != nil {
		return err
	}
	var ranker core.SemanticRanker
	if *semanticCommand != "" {
		ranker, err = semantic.Command(*semanticCommand)
		if err != nil {
			return err
		}
	}
	if rustConfig != nil && rustConfig.Mode == semantic.RustRank {
		ranker, err = semantic.RustCommand(*rustConfig)
		if err != nil {
			return err
		}
	}
	if *semanticStreamCommand != "" {
		var closeWorker func()
		ranker, closeWorker, err = semantic.StreamCommandWithIdleTimeout(ctx, *semanticStreamCommand, *semanticIdle)
		if err != nil {
			return err
		}
		defer closeWorker()
	}
	if rustConfig != nil && rustConfig.Mode == semantic.RustStream {
		var closeWorker func()
		ranker, closeWorker, err = semantic.RustStreamCommand(ctx, *rustConfig, *semanticIdle)
		if err != nil {
			return err
		}
		defer closeWorker()
	}
	// An embedding server the user named with `cairn embeddings use` answers
	// first; a persistent Rust index stays as its fallback.
	serverSettings, err := semantic.ReadEmbeddingSettings(filepath.Join(directory, semantic.EmbeddingSettingsFile))
	if err != nil {
		return err
	}
	var handler *localapi.Server
	if serverSettings != nil {
		if ranker != nil {
			slog.Warn("the embedding server replaces the configured scoring command for search")
		}
		var rust core.SemanticRetriever
		if *embeddingCommand != "" || rustConfig != nil && rustConfig.Mode == semantic.RustEmbed {
			onError := func(err error) {
				slog.Warn("semantic indexing unavailable; lexical retrieval remains available", "error", err)
			}
			var closeIndex func()
			if rustConfig != nil {
				rust, closeIndex, err = semantic.StartRustIndex(ctx, dsn, *rustConfig, onError)
			} else {
				rust, closeIndex, err = semantic.StartIndex(ctx, dsn, *embeddingCommand, onError)
			}
			if err != nil {
				return err
			}
			defer closeIndex()
		}
		retrieve, closeServer, startErr := semantic.StartServerIndex(ctx, dsn, *serverSettings, rust)
		if startErr != nil {
			return startErr
		}
		defer closeServer()
		handler, err = localapi.NewWithSemanticRetriever(ctx, dsn, identities, retrieve, localapi.WithSourceOpeningBinding(sourceOpening), localapi.WithCampaignConstraintsOff(constraintsOff))
	} else if *embeddingCommand != "" || rustConfig != nil && rustConfig.Mode == semantic.RustEmbed {
		onError := func(err error) {
			slog.Warn("semantic indexing unavailable; lexical retrieval remains available", "error", err)
		}
		var retrieve core.SemanticRetriever
		var closeIndex func()
		var startErr error
		if rustConfig != nil {
			retrieve, closeIndex, startErr = semantic.StartRustIndex(ctx, dsn, *rustConfig, onError)
		} else {
			retrieve, closeIndex, startErr = semantic.StartIndex(ctx, dsn, *embeddingCommand, onError)
		}
		if startErr != nil {
			return startErr
		}
		defer closeIndex()
		handler, err = localapi.NewWithSemanticRetriever(ctx, dsn, identities, retrieve, localapi.WithSourceOpeningBinding(sourceOpening), localapi.WithCampaignConstraintsOff(constraintsOff))
	} else {
		handler, err = localapi.NewWithSemanticRanker(ctx, dsn, identities, ranker, localapi.WithSourceOpeningBinding(sourceOpening), localapi.WithCampaignConstraintsOff(constraintsOff))
	}
	if err != nil {
		return err
	}
	defer handler.Close()
	// A derived hostname is optional attribution, not a new startup requirement
	// for existing installations. Explicit machine IDs remain strictly checked.
	if err = handler.SetLocalMachineID(*machine); err != nil && machineConfigured {
		return err
	}
	remote, err := listenRemote(*listen, *cert, *key, *proxy)
	if err != nil {
		return err
	}
	if remote != nil {
		defer remote.Close()
	}
	local, err := listenPrivateUnix(*socket)
	if err != nil {
		return err
	}
	defer local.Close()
	endpoints := []apiEndpoint{{listener: local, handler: handler}}
	if remote != nil {
		endpoints = append(endpoints, apiEndpoint{listener: remote, handler: handler.RemoteHandler()})
	}
	return serveAPIs(ctx, endpoints)
}

func resolveServeRustConfig(directory, explicitPath string, allowDefault bool) (*semantic.RustWorkerConfig, error) {
	if explicitPath != "" {
		selected, err := semantic.ReadRustWorkerConfig(explicitPath)
		if err != nil {
			return nil, invalid(err.Error())
		}
		return &selected, nil
	}
	if !allowDefault {
		return nil, nil
	}
	activePath := filepath.Join(directory, "semantic-rust", "active-embed.json")
	info, err := os.Lstat(activePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Geteuid()) {
		return nil, invalid("active Rust semantic configuration must be a regular owner-only file owned by the current user")
	}
	selected, err := semantic.ReadRustWorkerConfig(activePath)
	if err != nil {
		return nil, invalid(err.Error())
	}
	return &selected, nil
}
