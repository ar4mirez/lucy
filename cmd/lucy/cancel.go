package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/runner"
)

const cancelUsage = `Usage:
  lucy cancel [--socket <path>] <org>/<flight>[#<run>]
  lucy --remote <name> cancel <org>/<flight>[#<run>]

Cancels, as you, a flight that has a Pilot working, queued, asking you something or about to
start. Its live run is stopped: a queued run ends at once, and a run a runner holds is told on the
runner's next heartbeat (every 20 seconds with the default lease), which kills its Pilot. The flight
is grounded as cancelled, so no replacement Pilot starts, and the audit log records who cancelled it
and when. The run's worktree slot lands or is quarantined as for any stopped run: lucy worktree ls
shows it, and its commits stay on its branch.

<run>, when given, is the run's number, as lucy flights shows it: the flight's current one, or
nothing is cancelled. A flight whose pull request is in review or holding for you has no run to
stop, and a flight that ended has nothing to cancel: lucy refuses both.

Requires decide scope, as lucy answer and lucy approve do.
`

// parseFlightRef splits <org>/<flight>[#<run>]; run is 0 when none is named.
func parseFlightRef(ref string) (org, flight string, run int, ok bool) {
	org, rest, found := strings.Cut(ref, "/")
	if !found || org == "" || rest == "" {
		return "", "", 0, false
	}
	flight, n, hasRun := strings.Cut(runner.NormalizeRunSeparator(rest), "#")
	if flight == "" || strings.Contains(flight, "/") {
		return "", "", 0, false
	}
	if hasRun {
		v, err := strconv.Atoi(n)
		if err != nil || v < 1 || v > 100000 {
			return "", "", 0, false
		}
		run = v
	}
	return org, flight, run, true
}

func runCancel(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cancel", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args, cancelUsage, "lucy cancel --help", stdout, stderr); !ok {
		return code
	}
	org, flight, run, ok := parseFlightRef(fs.Arg(0))
	if fs.NArg() != 1 || !ok {
		fmt.Fprint(stderr, "error: lucy cancel takes one flight, as <org>/<flight> or <org>/<flight>#<run>, for example acme/f1\nhelp: run `lucy cancel --help`; `lucy flights` lists them\n")
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	var res api.CancelResult
	if err := c.Call(ctx, api.MethodCancel, api.CancelParams{Org: org, Flight: flight, Run: run}, &res); err != nil {
		return callFailed(err, c, stderr)
	}
	writeCancel(stdout, res)
	return 0
}

// writeCancel prints what a cancel did.
func writeCancel(w io.Writer, res api.CancelResult) {
	fmt.Fprintf(w, "cancelled: %s/%s\nstate: %s\nby: %s\n", untrusted(res.Org), untrusted(res.Flight), res.State, untrusted(res.By))
	if res.Stopped {
		fmt.Fprintf(w, "run: %s (told to stop; its runner kills the Pilot on its next heartbeat)\n", untrusted(res.Run))
	} else {
		fmt.Fprint(w, "run: none was live\n")
	}
}
