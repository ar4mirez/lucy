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
  lucy check-stages --root <dir> --fresh

Runs inside an org's berth container, as the program lucy pilot-checkout starts in a fresh
checkout of the commit to check (D16): the runner names it, never by hand. The checkout is named
src, in the check's own directory, which must be a real directory, not a symlink, holding only the
checkout; otherwise nothing runs. There it makes the check's own home, temporary and cache
directories, each new and empty, beside the checkout. It reads a run's check stages as JSON on
stdin, runs each in the checkout with only PATH, USER, LOGNAME, the locale, TERM and TZ from its
environment, and HOME, TMPDIR, the XDG base directories and the Go, npm and pip caches pointing
into those fresh directories, never the container's own. It writes their results as JSON on
stdout. The runner on the host hashes its own work tree, keys and keeps the results.

Then it removes the check's directory, its checkout and fresh directories with it. --root is the
container's working directory: the check's directory goes only if it is a real directory strictly
inside it, named as the runner names a check's, and holds neither / nor the home directory.
Otherwise it stays and why is on stderr; either way the results and the exit status are the
stages'.

--fresh is required: a lucy too old to give a check fresh directories refuses it, so the runner
never takes results from a check that ran in the container's own.
`

func runCheckStages(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stdout, checkStagesUsage)
		return 0
	}
	if len(args) != 3 || args[0] != "--root" || args[2] != "--fresh" {
		fmt.Fprint(stderr, "error: lucy check-stages takes --root <dir> --fresh only: its stages come on stdin\nhelp: run `lucy check-stages --help`\n")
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
	err, kept := check.ServeCheck(ctx, root, dir, check.Scrubbed(os.Environ()), os.Stdin, stdout)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		code = 1
	}
	if kept != nil {
		fmt.Fprintf(stderr, "lucy check-stages: the check's directory holding %s is kept: %v\n", dir, kept)
	}
	return code
}
