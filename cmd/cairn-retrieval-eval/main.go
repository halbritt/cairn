// Command cairn-retrieval-eval scores retrieval setups against a labelled
// question set built from a snapshot of shareable Cairn notes.
// See docs/retrieval-evaluation.md.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/halbritt/cairn/internal/retrievaleval"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := retrievaleval.Main(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "cairn-retrieval-eval:", err)
		os.Exit(1)
	}
}
