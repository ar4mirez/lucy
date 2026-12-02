package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/ar4mirez/lucy/internal/check"
)

const checkStagesUsage = `Usage:
  lucy check-stages

Runs inside an org's berth container, as the program lucy pilot-checkout starts in a fresh
checkout of the commit to check (D16): the runner names it, never by hand. It reads a run's check
stages as JSON on stdin, runs each in the working directory with only PATH, HOME, USER, LOGNAME,
the locale, TERM, TZ and TMPDIR from its environment, and writes their results as JSON on stdout.
The runner on the host hashes its own work tree, keys and keeps the results.
`

func runCheckStages(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stdout, checkStagesUsage)
		return 0
	}
	if len(args) != 0 {
		fmt.Fprint(stderr, "error: lucy check-stages takes no arguments: its stages come on stdin\nhelp: run `lucy check-stages --help`\n")
		return 2
	}
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if err := check.ServeStages(ctx, dir, check.Scrubbed(os.Environ()), os.Stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}
