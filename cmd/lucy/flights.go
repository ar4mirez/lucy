package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/backlog"
	"github.com/ar4mirez/lucy/internal/spec"
)

const flightsUsage = `Usage:
  lucy flights [--socket <path>] [--json]
  lucy flights show [--socket <path>] [--json] <org>/<flight>
  lucy flights report [--socket <path>] <org>/<flight>
  lucy flights adopt [--socket <path>] [--class <class>] <org>/<runway> <pull-request>

Lists every Flight the daemon loaded, by org and name: its shape, whether it is ready, whether the
Tower flies it, the Tower's state of it and its task class, empty when it has none: the class its
dispatch recorded for a Flight the Tower flies, else its config's spec.class. runs is how many
runs, one per Pilot generation, the Flight has had; run is the newest one's id, as lucy attach takes
it, and run_state its state, both empty before the first run; tokens (every kind, cache included) and cost
(in US dollars, as each harness reported it: untrusted) are summed over all of those runs. --json
prints each as the spec's
BacklogTask document (the front matter of a backlog task), one JSON object per line, checked
against the vendored schema: id is org/name, title its goal, status the Tower's state or ready or
not ready, dispatchable whether it is ready, blocked why a ready one is not dispatched, class its
task class ("" when none), latestRun and runState the newest run and its state (absent before the first).

A Flight the owner re-specified with lucy respec shows, under its row, who did and when, and the
acceptance it is flown on now. The goal listed (the --json title) is the one in force: an edit of
the Flight file changes it only through lucy respec.

When a Flight's newest run was routed by its Runway's routing table, a Pilot: line under the row
gives the setting recorded for that run (harness, version, model and effort) and why it was chosen.
--json carries the same decision as routing, absent when that run was not routed.

show prints one Flight's row, then every run it has had, oldest first: its state, the harness,
version, model and effort recorded for it, the routing reason, and whether it ended with a retry
at the strongest setting. The setting and reason are empty for a run that was not routed. show
--json prints one JSON object instead: flight, the Flight as the daemon's API returns it (not a
BacklogTask document), and runs, the list of its runs.

report prints a reported research Flight's report: what its Pilot found. It is untrusted text an
agent wrote, at most 16 KiB, printed line by line with every control or invisible character
escaped (\uXXXX) and a backslash doubled, so it can neither move the cursor nor pass for lucy's
own output. Exits 1 when the Flight has no report.

adopt makes a pull request lucy did not open a holder flight, adopt-<org>-<runway>-<pull-request>: only
one a bot the Runway names under spec.bots opened onto the Runway's default branch, and only when
the daemon dispatches (--dispatch) and its takeover gate lets the Runway through. The flight has no
Pilot. The Tower watches the pull request as its own, under the Runway's posture, and merges it
only on a cleared decision of its exact head, lucy's proof included. lucy never adopts one on its
own. lucy flights lists it with shape hold. --class records its task class: a lower-case letter or
digit, then up to 31 lower-case letters, digits or '-'.
`

func runFlights(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "show" {
		return runFlightsShow(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "report" {
		return runFlightsReport(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "adopt" {
		return runFlightsAdopt(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("flights", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	asJSON := fs.Bool("json", false, "")
	if code, ok := parseFlags(fs, args, flightsUsage, "lucy flights --help", stdout, stderr); !ok {
		return code
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	var list api.FlightList
	if err := c.Call(ctx, api.MethodFlights, api.NoParams{}, &list); err != nil {
		return callFailed(err, c, stderr)
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		for _, f := range list.Flights {
			t := backlog.Task(f)
			if err := backlog.Validate(t); err != nil {
				fmt.Fprintf(stderr, "error: %v\n", err)
				return 1
			}
			if err := enc.Encode(t); err != nil {
				fmt.Fprintf(stderr, "error: %v\n", err)
				return 1
			}
		}
		return 0
	}
	writeFlights(stdout, list)
	return 0
}

// condText is a condition as status (reason), or - when there is none.
func condText(c api.ConditionInfo) string {
	if c.Type == "" {
		return "-"
	}
	if c.Reason == "" {
		return c.Status
	}
	return c.Status + " (" + c.Reason + ")"
}

// dollars shows a cost in millionths of a US dollar as dollars, to the cent's hundredth: $0.0412.
func dollars(micros int64) string {
	return fmt.Sprintf("$%d.%04d", micros/1_000_000, micros%1_000_000/100)
}

// writeFlights prints the loaded Flights, one row each.
func writeFlights(stdout io.Writer, list api.FlightList) {
	if len(list.Flights) == 0 {
		fmt.Fprint(stdout, "flights[0]: no Flight is loaded\n")
		return
	}
	fmt.Fprintf(stdout, "flights[%d]{flight,shape,ready,dispatched,state,runs,run,run_state,tokens,cost,class,goal}:\n", len(list.Flights))
	for _, f := range list.Flights {
		tokens := f.Tokens.Input + f.Tokens.Output + f.Tokens.CacheRead + f.Tokens.CacheWrite
		fmt.Fprintf(stdout, "  %s/%s,%s,%s,%s,%s,%d,%s,%s,%d,%s,%s,%s\n", f.Org, f.Name, f.Shape, condText(f.Ready), condText(f.Dispatched), f.State,
			f.Runs, untrusted(f.LatestRun), f.RunState, tokens, dollars(f.CostMicros), untrusted(f.Class), untrusted(f.Goal))
		if f.Routing.Reason != "" {
			fmt.Fprintf(stdout, "    Pilot: %s\n", untrusted(f.Routing.String()))
		}
		if f.Waiting != "" {
			fmt.Fprintf(stdout, "    %s\n", untrusted(f.Waiting))
		}
		for _, w := range f.Warnings {
			fmt.Fprintf(stdout, "    warning: %s\n", untrusted(w))
		}
		if f.RespecBy != "" { // its acceptance is not the one it was dispatched with
			fmt.Fprintf(stdout, "    respecified by %s at %s; acceptance: %s\n", untrusted(f.RespecBy), f.RespecAt.UTC().Format(time.RFC3339), oneLine(f.Acceptance))
		}
	}
}

// runFlightsReport prints one reported research Flight's report, escaped (LUCY-SPEC-012).
func runFlightsReport(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("flights report", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args, flightsUsage, "lucy flights --help", stdout, stderr); !ok {
		return code
	}
	rest := fs.Args()
	org, name, ok := strings.Cut(strings.Join(rest, ""), "/")
	if len(rest) != 1 || !ok || org == "" || name == "" {
		fmt.Fprint(stderr, "error: lucy flights report needs one Flight, as <org>/<flight>\nhelp: run `lucy flights --help`\n")
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	var list api.FlightList
	if err := c.Call(ctx, api.MethodFlights, api.NoParams{}, &list); err != nil {
		return callFailed(err, c, stderr)
	}
	for _, f := range list.Flights {
		if f.Org != org || f.Name != name {
			continue
		}
		if f.Report == "" {
			fmt.Fprintf(stderr, "error: Flight %s has no report (state %s)\nhelp: a research Flight has one once the Tower records it reported\n",
				untrusted(org+"/"+name), untrusted(cmp.Or(f.State, "not flown")))
			return 1
		}
		writeReport(stdout, f)
		return 0
	}
	fmt.Fprintf(stderr, "error: no Flight %s is loaded\nhelp: run `lucy flights`\n", untrusted(org+"/"+name))
	return 1
}

// writeReport prints a Flight's report, each line escaped and indented under a header that says
// whose text it is.
func writeReport(stdout io.Writer, f api.FlightInfo) {
	fmt.Fprintf(stdout, "report: %s/%s (%s)\nby: its research Pilot; untrusted text, escaped\n", untrusted(f.Org), untrusted(f.Name), untrusted(f.State))
	if f.Acceptance != "" {
		fmt.Fprintf(stdout, "acceptance: %s\n", oneLine(f.Acceptance)) // the one it is flown on now (lucy respec)
	}
	for _, line := range strings.Split(strings.TrimRight(f.Report, "\n"), "\n") {
		fmt.Fprintf(stdout, "  %s\n", escaped(line))
	}
}

// classFlag declares --class, refusing at parse time a value that is not a task class (D17), the
// empty one included.
func classFlag(fs *flag.FlagSet) *string {
	class := new(string)
	fs.Func("class", "", func(v string) error {
		if !spec.ValidClass(v) {
			return errors.New(spec.ClassRule)
		}
		*class = v
		return nil
	})
	return class
}

// runFlightsAdopt adopts, as the owner, a bot's pull request as a holder flight (D15).
func runFlightsAdopt(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("flights adopt", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	class := classFlag(fs)
	if code, ok := parseFlagsAllowingArgs(fs, args, flightsUsage, "lucy flights --help", stdout, stderr); !ok {
		return code
	}
	rest := fs.Args()
	var org, runway string
	ok := len(rest) == 2
	if ok {
		org, runway, ok = strings.Cut(rest[0], "/")
	}
	pr, err := 0, error(nil)
	if ok {
		pr, err = strconv.Atoi(rest[1])
	}
	if !ok || org == "" || runway == "" || err != nil || pr <= 0 {
		fmt.Fprint(stderr, "error: lucy flights adopt needs a Runway, as <org>/<runway>, and a pull request number\nhelp: run `lucy flights --help`\n")
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	var res api.AdoptResult
	if err := c.Call(ctx, api.MethodAdopt, api.AdoptParams{Org: org, Runway: runway, PR: pr, Class: *class}, &res); err != nil {
		return callFailed(err, c, stderr)
	}
	fmt.Fprintf(stdout, "adopted: %s/%s#%d\nflight: %s\nstate: %s\nauthor: %s\nhead: %s\n", untrusted(org), untrusted(runway), res.PR,
		untrusted(res.Flight), untrusted(res.State), untrusted(res.Author), untrusted(res.Head))
	if *class != "" {
		fmt.Fprintf(stdout, "class: %s\n", *class)
	}
	return 0
}
