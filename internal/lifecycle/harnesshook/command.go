package harnesshook

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// RunArgs is the cairn-lifecycle "hook" command:
//
//	hook --installation ID --event EVENT [--check]
//	hook --harness NAME --event EVENT [--selection PATH]
//
// With --installation it reads that installation record from the default
// store and nothing else: no selection file and no other installation.
// --check verifies the record instead of handling an event (see
// CheckInstallation). The staged route without --installation reads
// DefaultSelectionPath unless --selection names a file. Like Run, it writes
// one reply and exits 0 unless a checked launcher deliberately blocked or
// --check failed.
func RunArgs(ctx context.Context, args []string, input io.Reader, out, diagnostic io.Writer) int {
	start := time.Now()
	flags := flag.NewFlagSet("hook", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	id := flags.String("installation", "", "")
	check := flags.Bool("check", false, "")
	harness := flags.String("harness", "", "")
	event := flags.String("event", "", "")
	path := flags.String("selection", "", "")
	set := map[string]bool{}
	err := flags.Parse(args)
	flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
	problem := ""
	switch {
	case err != nil || flags.NArg() != 0:
		problem = "usage: hook --installation ID --event EVENT [--check], or hook --harness NAME --event EVENT [--selection PATH]"
	case set["installation"] && (set["harness"] || set["selection"]):
		problem = "--installation takes the harness and launchers from the record; it cannot be combined with --harness or --selection"
	case *check && !set["installation"]:
		problem = "--check needs --installation ID"
	}
	if *check {
		if problem != "" {
			fmt.Fprintf(diagnostic, "Cairn hook check: %s\n", problem)
			return 1
		}
		return CheckInstallation(ctx, nil, *id, *event, out, diagnostic)
	}
	if problem != "" {
		fmt.Fprintf(diagnostic, "Cairn hook: %s\n", problem)
		return replyEmpty(input, out, start)
	}
	if set["installation"] {
		rec, err := LoadInstallation(nil, *id)
		if err != nil {
			fmt.Fprintf(diagnostic, "Cairn hook: %v; recall and inbox are off for this harness\n", err)
			return replyEmpty(input, out, start)
		}
		return Run(ctx, Options{Event: *event, Installation: &rec, Start: start}, input, out, diagnostic)
	}
	if *path == "" {
		*path = DefaultSelectionPath(*harness, os.Getenv)
	}
	selection, err := ReadSelection(*path)
	if err != nil {
		fmt.Fprintf(diagnostic, "Cairn hook: selection: %v\n", err)
		selection = nil
	}
	opts := Options{Harness: *harness, Event: *event, Selection: selection, Start: start}
	if *harness == "muse" && *path != "" {
		opts.Sessions = filepath.Join(filepath.Dir(*path), "sessions")
	}
	return Run(ctx, opts, input, out, diagnostic)
}

// replyEmpty drains the host event briefly, so the harness is not left
// writing to a closed pipe, and answers with an empty reply.
func replyEmpty(input io.Reader, out io.Writer, start time.Time) int {
	_, _ = readWithin(input, start.Add(time.Second))
	_, _ = io.WriteString(out, "{}\n")
	return 0
}
