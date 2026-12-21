package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

const respecUsage = `Usage:
  lucy respec [--socket <path>] <org>/<flight>
  lucy --remote <name> respec <org>/<flight>

Re-specifies, as you, a flight in flight: its goal and acceptance test become those its Flight
file states now. Edit the file in the config directory, run lucy config reload (which validates
it and applies it to nothing in flight by itself), then lucy respec. The call is recorded as
task.respecified with your name and the time, so the audit log shows who changed what a flight is
for.

It applies from the next run: a Pilot working now keeps the goal it started with. The next run, the
review of what it pushes (its acceptance, LUCY-VAL-003) and the pull request's text use the new
spec. lucy flights shows the goal and acceptance a flight flies on, and who last re-specified it.

Only the goal and the acceptance change. lucy refuses, naming each difference and changing nothing,
when the Flight file's runway, class, closes, delivery, autonomy or shape is not the flight's: no
autonomy, posture, pipeline or merge gate is ever loosened through it. It also refuses a flight
that ended, a holder flight, and a Flight file that is not admitted and Ready. A flight that already
has the file's goal and acceptance records nothing.

Requires decide scope, as lucy answer, lucy approve and lucy cancel do.
`

func runRespec(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("respec", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args, respecUsage, "lucy respec --help", stdout, stderr); !ok {
		return code
	}
	org, flight, run, ok := parseFlightRef(fs.Arg(0))
	if fs.NArg() != 1 || !ok || run != 0 {
		fmt.Fprint(stderr, "error: lucy respec takes one flight, as <org>/<flight>, for example acme/f1\nhelp: run `lucy respec --help`; `lucy flights` lists them\n")
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	var res api.RespecResult
	if err := c.Call(ctx, api.MethodRespec, api.RespecParams{Org: org, Flight: flight}, &res); err != nil {
		return callFailed(err, c, stderr)
	}
	writeRespec(stdout, res)
	return 0
}

// writeRespec prints what a respec did. The goal and acceptance are the owner's own text, escaped as
// every printed config text is.
func writeRespec(w io.Writer, res api.RespecResult) {
	if res.Changed {
		fmt.Fprintf(w, "respecified: %s/%s\nstate: %s\nby: %s\napplies: from the next run\n", untrusted(res.Org), untrusted(res.Flight), res.State, untrusted(res.By))
	} else {
		fmt.Fprintf(w, "unchanged: %s/%s\nstate: %s\nnote: the flight already has its Flight file's goal and acceptance; nothing was recorded\n",
			untrusted(res.Org), untrusted(res.Flight), res.State)
	}
	writeText(w, "goal", res.Goal)
	writeText(w, "acceptance", res.Acceptance)
}

// writeText prints owner-written text under label, line by line, each line escaped, so a multi-line
// acceptance stays readable and cannot move the cursor.
func writeText(w io.Writer, label, text string) {
	fmt.Fprintf(w, "%s:\n", label)
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		fmt.Fprintf(w, "  %s\n", escaped(line))
	}
}

// oneLine is owner-written text on one line: its lines escaped and joined by " / ".
func oneLine(text string) string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, escaped(line))
		}
	}
	return strings.Join(lines, " / ")
}
