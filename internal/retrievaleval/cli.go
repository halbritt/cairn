package retrievaleval

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const usage = `usage: cairn-retrieval-eval COMMAND [flags]

Commands:
  snapshot   copy shareable notes (and today's stored worker vectors) read-only
  embed      embed the snapshot through an OpenAI-style /v1/embeddings endpoint
  score      score systems against the labelled questions and compare them
  pool       list the candidate notes to judge for each question
  packets    write judging packets for pooled or unjudged pairs
  ingest     add judge answers to the relevance labels
  unjudged   list top-ranked notes a system returned that have no label
  agree      measure agreement between two judging passes; adjudicate
  rerank     score ranked notes with a /v1/rerank server and cache the scores
  assess     judge a setup's new results with a hosted model, score it against
             the current setup and write a verdict, unattended

Every command takes --data DIR (default $CAIRN_EVAL_DIR or
$XDG_DATA_HOME/cairn-embeddings-eval). The directory holds note text and
questions; keep it private (mode 0700) and out of any repository.
See docs/developer/retrieval-evaluation.md.
`

func defaultDataDir() string {
	if d := os.Getenv("CAIRN_EVAL_DIR"); d != "" {
		return d
	}
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "cairn-embeddings-eval")
}

// Main runs one subcommand.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stdout, usage)
		return nil
	}
	cmd, rest := args[0], args[1:]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", defaultDataDir(), "private evaluation data directory")
	switch cmd {
	case "snapshot":
		dsn := fs.String("dsn", os.Getenv("CAIRN_DATABASE_URL"), "Cairn database (read-only session; default $CAIRN_DATABASE_URL)")
		collection := fs.String("collection", "", "Cairn collection (repository scope) to copy")
		vectors := fs.Bool("worker-vectors", true, "also copy today's stored worker passage vectors")
		pause := fs.Duration("pause", 200*time.Millisecond, "pause between vector batches")
		checkScope := fs.Bool("check-scope", false, "do not take a snapshot: record the current sensitivity and scope of every note of the existing one from the database")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if *checkScope {
			if *dsn == "" {
				return errors.New("snapshot --check-scope needs --dsn")
			}
			if err := ensurePrivateDir(*data); err != nil {
				return err
			}
			bad, err := CheckScope(ctx, *dsn, filepath.Join(*data, "snapshot"), *pause)
			if err != nil {
				return err
			}
			if bad > 0 {
				return fmt.Errorf("%d notes are no longer shareable repository-scope notes (or are gone); assess will refuse this snapshot: take a new one", bad)
			}
			fmt.Fprintln(stdout, "every note of the snapshot is shareable and repository-scoped")
			return nil
		}
		if *dsn == "" || *collection == "" {
			return errors.New("snapshot needs --dsn and --collection")
		}
		if err := ensurePrivateDir(*data); err != nil {
			return err
		}
		meta, err := Snapshot(ctx, *dsn, *collection, filepath.Join(*data, "snapshot"), *vectors, *pause)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "snapshot %s: %d notes, %d bytes; excluded %v; worker vectors %d documents, %d passages\n", meta.ID, meta.Notes, meta.Bytes, meta.Excluded, meta.WorkerDocuments, meta.WorkerPassages)
		return nil
	case "embed":
		return runEmbed(ctx, fs, data, rest, stdout, stderr)
	case "score":
		return runScore(ctx, fs, data, rest, stdout, stderr)
	case "pool":
		return runPool(ctx, fs, data, rest, stdout, stderr)
	case "packets":
		return runPackets(fs, data, rest, stdout)
	case "ingest":
		return runIngest(fs, data, rest, stdout)
	case "unjudged":
		return runUnjudged(ctx, fs, data, rest, stdout, stderr)
	case "agree":
		return runAgree(fs, data, rest, stdout)
	case "assess":
		return runAssess(ctx, fs, data, rest, stdout, stderr)
	case "rerank":
		return runRerank(ctx, fs, data, rest, stdout, stderr)
	}
	fmt.Fprint(stderr, usage)
	return fmt.Errorf("unknown command %q", cmd)
}

// ensurePrivateDir creates dir with mode 0700 and refuses a directory that
// other users can read.
func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is readable by other users; chmod 700 it first", dir)
	}
	return nil
}
