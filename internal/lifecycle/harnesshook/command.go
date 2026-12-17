package harnesshook

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"
)

// RunArgs is the cairn-lifecycle "hook" command:
//
//	hook --harness NAME --event EVENT [--selection PATH]
//
// Without --selection it reads DefaultSelectionPath. Like Run, it writes one
// reply and exits 0 unless a checked launcher deliberately blocked.
func RunArgs(ctx context.Context, args []string, input io.Reader, out, diagnostic io.Writer) int {
	start := time.Now()
	flags := flag.NewFlagSet("hook", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	harness := flags.String("harness", "", "")
	event := flags.String("event", "", "")
	path := flags.String("selection", "", "")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		fmt.Fprintln(diagnostic, "Cairn hook: usage: hook --harness NAME --event EVENT [--selection PATH]")
		_, _ = readWithin(input, start.Add(time.Second))
		_, _ = io.WriteString(out, "{}\n")
		return 0
	}
	if *path == "" {
		*path = DefaultSelectionPath(*harness, os.Getenv)
	}
	selection, err := ReadSelection(*path)
	if err != nil {
		fmt.Fprintf(diagnostic, "Cairn hook: selection: %v\n", err)
		selection = nil
	}
	return Run(ctx, Options{Harness: *harness, Event: *event, Selection: selection, Start: start}, input, out, diagnostic)
}
