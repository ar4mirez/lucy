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
  lucy check-stages --root <dir>

Runs inside an org's berth container, as the program lucy pilot-checkout starts in a fresh
checkout of the commit to check (D16): the runner names it, never by hand. It reads a run's check
stages as JSON on stdin, runs each in the working directory with only PATH, HOME, USER, LOGNAME,
the locale, TERM, TZ and TMPDIR from its environment, and writes their results as JSON on stdout.
The runner on the host hashes its own work tree, keys and keeps the results.

Then it removes the checkout it ran in. --root is the container's working directory: the checkout
goes only if it is a real directory strictly inside it, named as the runner names a check's
checkout, and holds neither / nor the home directory. Otherwise it stays and why is on stderr;
either way the results and the exit status are the stages'.
`

func runCheckStages(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stdout, checkStagesUsage)
		return 0
	}
	if len(args) != 2 || args[0] != "--root" {
		fmt.Fprint(stderr, "error: lucy check-stages takes --root <dir> only: its stages come on stdin\nhelp: run `lucy check-stages --help`\n")
		return 2
	}
	root := args[1]
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	code := 0
	if err := check.ServeStages(ctx, dir, check.Scrubbed(os.Environ()), os.Stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		code = 1
	}
	if err := check.RemoveCheckout(root, dir); err != nil {
		fmt.Fprintf(stderr, "lucy check-stages: the checkout %s is kept: %v\n", dir, err)
	}
	return code
}
