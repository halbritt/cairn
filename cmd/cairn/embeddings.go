package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/embeddings"
	"github.com/halbritt/cairn/semantic"
	"github.com/jackc/pgx/v5"
)

const embeddingsHelp = `Cairn search by meaning with your own embedding server

  embeddings use URL [--backup URL] [--rerank URL]... [--mine | --allow-private] [--model NAME]
    [--rerank-model NAME] [--rerank-results N] [--no-restart]
  embeddings status
  embeddings off [--no-restart]

use checks each server with made-up text, saves the choice in embeddings.json in
Cairn's data directory, and restarts cairn-api.service when it is running.
A server on this machine needs no flag. --mine says another machine is yours:
every note and question may go to it. --allow-private allows questions and
notes to go to a server that is not yours, for the exact URL and address. Any
other server is refused.

--backup adds a compatible second embedder. The first handles queries and
indexing whenever available. The index builds in the background. While it
builds or both servers are unavailable, search uses the built-in index or
keywords and says so in its result.
Reranking is off unless --rerank is given; --rerank-results (2 to 100,
default 20) sets how many leading results it orders. Repeat --rerank for
servers that run the same reranker model: each search uses the one with the
fewest of the API's requests in flight and tries the next if it fails.

off returns to the built-in index or keyword search. The server's index is
kept, so using the same server again needs no full rebuild.
See docs/persistent-semantic-retrieval.md.`

type embeddingServerReport struct {
	URL        string   `json:"url"`
	Permission string   `json:"permission"`
	Model      string   `json:"model,omitempty"`
	Dimensions int      `json:"dimensions,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
}

type embeddingsUseResult struct {
	Settings      string                  `json:"settings"`
	Embedders     []embeddingServerReport `json:"embedders"`
	Rerankers     []embeddingServerReport `json:"rerankers,omitempty"`
	RerankResults int                     `json:"rerank_results,omitempty"`
	Service       string                  `json:"service"`
}

type embeddingsOffResult struct {
	Settings string `json:"settings"`
	Removed  bool   `json:"removed"`
	Service  string `json:"service"`
}

type embeddingGenerationReport struct {
	ID         int64      `json:"id"`
	Model      string     `json:"model"`
	Dimensions int        `json:"dimensions"`
	Indexed    int64      `json:"indexed"`
	CreatedAt  time.Time  `json:"created_at"`
	ReadyAt    *time.Time `json:"ready_at,omitempty"`
}

type embeddingStateReport struct {
	State     string    `json:"state"`
	Warning   string    `json:"warning,omitempty"`
	Model     string    `json:"model,omitempty"`
	ChangedAt time.Time `json:"changed_at"`
}

type embeddingsStatusResult struct {
	Configured    bool                            `json:"configured"`
	Settings      string                          `json:"settings"`
	Embedders     []semantic.EmbeddingServer      `json:"embedders,omitempty"`
	Rerankers     []semantic.EmbeddingServer      `json:"rerankers,omitempty"`
	RerankResults int                             `json:"rerank_results,omitempty"`
	Notes         int64                           `json:"notes"`
	Generations   []embeddingGenerationReport     `json:"generations"`
	Servers       map[string]embeddingStateReport `json:"servers"`
}

func embeddingsCommand(ctx context.Context, args []string) (any, error) {
	if len(args) == 0 || isHelpFlag(args[0]) || args[0] == "help" {
		return commandHelp(embeddingsHelp), nil
	}
	switch args[0] {
	case "use":
		return embeddingsUse(ctx, args[1:])
	case "status":
		return embeddingsStatus(ctx, args[1:])
	case "off":
		return embeddingsOff(ctx, args[1:])
	}
	return nil, invalid("unknown embeddings command; use embeddings --help")
}

func embeddingsSettingsPath() (string, error) {
	directory, err := dataDirectory()
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, semantic.EmbeddingSettingsFile), nil
}

func embeddingsUse(ctx context.Context, args []string) (any, error) {
	var result embeddingsUseResult
	f := flags("embeddings use")
	var rerank, backup explainList
	f.Var(&backup, "backup", "backup embedding server URL")
	f.Var(&rerank, "rerank", "reranker URL (base URL or /v1/rerank); repeat for servers running the same model; reranking is off without it")
	mine := f.Bool("mine", false, "the servers on other machines are the owner's own")
	allowPrivate := f.Bool("allow-private", false, "allow questions and notes to reach a server on a machine that is not yours")
	model := f.String("model", "", "model name to send to the embedding server")
	rerankModel := f.String("rerank-model", "", "model name to send to the reranker")
	results := f.Int("rerank-results", semantic.DefaultRerankResults, "number of leading results the reranker orders (2 to 100)")
	noRestart := f.Bool("no-restart", false, "do not restart cairn-api.service")
	url := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		url, args = args[0], args[1:]
	}
	if err := f.Parse(args); err != nil {
		return result, invalid(err.Error())
	}
	if url == "" && f.NArg() == 1 {
		url = f.Arg(0)
	} else if f.NArg() != 0 {
		return result, invalid("expected one embedding server URL")
	}
	if url == "" {
		return result, invalid("expected an embedding server URL")
	}
	if *mine && *allowPrivate {
		return result, invalid("choose --mine or --allow-private")
	}
	if *results < 2 || *results > 100 {
		return result, invalid("--rerank-results must be from 2 to 100")
	}
	path, err := embeddingsSettingsPath()
	if err != nil {
		return result, err
	}
	settings := semantic.EmbeddingSettings{Schema: semantic.EmbeddingSettingsSchema}
	if len(rerank) > semantic.MaxRerankers {
		return result, invalid(fmt.Sprintf("at most %d rerankers", semantic.MaxRerankers))
	}
	if len(rerank) > 0 {
		settings.RerankResults = *results
	}
	permission := ""
	if *mine {
		permission = string(embeddings.OwnerMachine)
	} else if *allowPrivate {
		permission = string(embeddings.AllowPrivate)
	}
	embedder, err := embeddingServer(ctx, url, *model, embeddings.Embedder, permission)
	if err != nil {
		return result, err
	}
	settings.Embedders = []semantic.EmbeddingServer{embedder}
	if len(backup) > 1 {
		return result, invalid("choose at most one backup embedder")
	}
	for _, u := range backup {
		server, err := embeddingServer(ctx, u, *model, embeddings.Embedder, permission)
		if err != nil {
			return result, err
		}
		settings.Embedders = append(settings.Embedders, server)
	}
	for _, url := range rerank {
		server, err := embeddingServer(ctx, url, *rerankModel, embeddings.RerankServer, permission)
		if err != nil {
			return result, err
		}
		settings.Rerankers = append(settings.Rerankers, server)
	}
	if err = settings.Validate(); err != nil {
		return result, invalid(err.Error())
	}
	var primary embeddings.Model
	for i := range settings.Embedders {
		report, model, err := probeEmbedder(ctx, settings, i)
		if err != nil {
			return result, err
		}
		if i == 0 {
			primary = model
		} else if !primary.Matches(model) {
			return result, invalid("the backup embedder returned incompatible probe vectors. Nothing was changed.")
		}
		result.Embedders = append(result.Embedders, report)
	}
	for _, server := range settings.Rerankers {
		report, err := probeReranker(ctx, server)
		if err != nil {
			return result, err
		}
		for _, prior := range result.Rerankers {
			if report.Model != "" && prior.Model != "" && report.Model != prior.Model {
				return result, invalid("rerankers reported different models. Nothing was changed.")
			}
		}
		result.Rerankers = append(result.Rerankers, report)
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return result, err
	}
	if err = semantic.WriteEmbeddingSettings(path, settings); err != nil {
		return result, err
	}
	result.Settings, result.RerankResults = path, settings.RerankResults
	result.Service, err = applyEmbeddingSettings(ctx, *noRestart)
	return result, err
}

// embeddingServer canonicalizes the URL and records the owner's permission.
// A server on this machine needs none; any other needs --mine or
// --allow-private, which grants only the address it resolves to now.
func embeddingServer(ctx context.Context, url, model string, server embeddings.Server, permission string) (semantic.EmbeddingServer, error) {
	d, err := embeddings.ResolveServer(ctx, url, server)
	if err != nil {
		return semantic.EmbeddingServer{}, invalid(fmt.Sprintf("%s URL: %v", server, err))
	}
	s := semantic.EmbeddingServer{URL: d.Endpoint, Model: model}
	if local, err := openProbe(ctx, s, server); err == nil {
		local()
		return s, nil
	} else if !errors.Is(err, embeddings.ErrDestination) {
		return s, err
	}
	switch permission {
	case string(embeddings.OwnerMachine):
		s.Permission = permission
	case string(embeddings.AllowPrivate):
		s.Permission, s.Address = permission, d.IP.String()
	default:
		return s, invalid(fmt.Sprintf("the %s is on another machine. Add --mine if that machine is yours, or --allow-private to send it questions and notes anyway", server))
	}
	return s, nil
}

func openProbe(ctx context.Context, s semantic.EmbeddingServer, server embeddings.Server) (func(), error) {
	if server == embeddings.RerankServer {
		r, err := s.OpenReranker(ctx)
		if err != nil {
			return nil, err
		}
		return r.Close, nil
	}
	settings := semantic.EmbeddingSettings{Schema: semantic.EmbeddingSettingsSchema, Embedders: []semantic.EmbeddingServer{s}}
	c, err := settings.OpenEmbedder(ctx)
	if err != nil {
		return nil, err
	}
	return c.Close, nil
}

func probeEmbedder(ctx context.Context, settings semantic.EmbeddingSettings, i int) (embeddingServerReport, embeddings.Model, error) {
	server := settings.Embedders[i]
	report := embeddingServerReport{URL: server.URL, Permission: permissionName(server.Permission)}
	client, err := settings.OpenEmbedderAt(ctx, i)
	if err != nil {
		return report, embeddings.Model{}, serverRefusal(err)
	}
	defer client.Close()
	check, err := client.Check(ctx, nil)
	if err != nil {
		return report, embeddings.Model{}, serverRefusal(err)
	}
	report.Model, report.Dimensions = check.Model.Name, check.Model.Dimensions
	for _, w := range check.Warnings {
		report.Warnings = append(report.Warnings, w.Error())
	}
	return report, check.Model, nil
}

func probeReranker(ctx context.Context, server semantic.EmbeddingServer) (embeddingServerReport, error) {
	report := embeddingServerReport{URL: server.URL, Permission: permissionName(server.Permission)}
	reranker, err := server.OpenReranker(ctx)
	if err != nil {
		return report, serverRefusal(err)
	}
	defer reranker.Close()
	probe, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, report.Model, err = reranker.ScoresWithModel(probe, "Where did the paper kite land?", []string{"The paper kite landed in the oak tree.", "The kettle whistles when the water boils."}); err != nil {
		return report, serverRefusal(err)
	}
	return report, nil
}

func permissionName(p string) string {
	if p == "" {
		return string(embeddings.LocalMachine)
	}
	return p
}

func serverRefusal(err error) error {
	return &core.Error{Code: "WORKER_UNAVAILABLE", Message: err.Error() + " Nothing was changed.", Cause: err}
}

// applyEmbeddingSettings restarts the API when it runs as a user service.
func applyEmbeddingSettings(ctx context.Context, noRestart bool) (string, error) {
	output, err := systemctl(ctx, "is-active", "cairn-api.service")
	active := err == nil && strings.TrimSpace(string(output)) == "active"
	switch {
	case !active:
		return "cairn-api.service is not running; the setting applies when the API starts", nil
	case noRestart:
		return "restart cairn-api.service to apply the setting", nil
	}
	if err = restartAPI(ctx); err != nil {
		return "", err
	}
	return "restarted cairn-api.service", nil
}

func embeddingsOff(ctx context.Context, args []string) (any, error) {
	var result embeddingsOffResult
	f := flags("embeddings off")
	noRestart := f.Bool("no-restart", false, "do not restart cairn-api.service")
	if err := f.Parse(args); err != nil {
		return result, invalid(err.Error())
	}
	if f.NArg() != 0 {
		return result, invalid("embeddings off takes no arguments")
	}
	path, err := embeddingsSettingsPath()
	if err != nil {
		return result, err
	}
	result.Settings = path
	switch err = os.Remove(path); {
	case err == nil:
		result.Removed = true
	case !errors.Is(err, os.ErrNotExist):
		return result, err
	}
	if !result.Removed {
		result.Service = "no embedding server was configured"
		return result, nil
	}
	result.Service, err = applyEmbeddingSettings(ctx, *noRestart)
	return result, err
}

func embeddingsStatus(ctx context.Context, args []string) (any, error) {
	result := embeddingsStatusResult{Generations: []embeddingGenerationReport{}, Servers: map[string]embeddingStateReport{}}
	f := flags("embeddings status")
	if err := f.Parse(args); err != nil {
		return result, invalid(err.Error())
	}
	if f.NArg() != 0 {
		return result, invalid("embeddings status takes no arguments")
	}
	path, err := embeddingsSettingsPath()
	if err != nil {
		return result, err
	}
	result.Settings = path
	settings, err := semantic.ReadEmbeddingSettings(path)
	if err != nil {
		return result, err
	}
	if settings != nil {
		result.Configured = true
		result.Embedders, result.Rerankers = settings.Embedders, settings.Rerankers
		if len(settings.Rerankers) > 0 {
			result.RerankResults = settings.Depth()
		}
	}
	dsn, err := databaseURL()
	if err != nil {
		return result, err
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return result, err
	}
	defer conn.Close(context.Background())
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM cairn.semantic_current_source`).Scan(&result.Notes); err != nil {
		return result, err
	}
	rows, err := conn.Query(ctx, `SELECT g.generation_id,COALESCE(g.model->>'Name',''),g.dimensions,g.created_at,g.ready_at,
 (SELECT count(*) FROM cairn.embedding_document d WHERE d.generation_id=g.generation_id)
 FROM cairn.embedding_generation g ORDER BY g.generation_id DESC`)
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var g embeddingGenerationReport
		if err = rows.Scan(&g.ID, &g.Model, &g.Dimensions, &g.CreatedAt, &g.ReadyAt, &g.Indexed); err != nil {
			rows.Close()
			return result, err
		}
		result.Generations = append(result.Generations, g)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return result, err
	}
	rows, err = conn.Query(ctx, `SELECT server,state,warning,model,changed_at FROM cairn.embedding_state ORDER BY server`)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var server string
		var s embeddingStateReport
		if err = rows.Scan(&server, &s.State, &s.Warning, &s.Model, &s.ChangedAt); err != nil {
			return result, err
		}
		result.Servers[server] = s
	}
	return result, rows.Err()
}
