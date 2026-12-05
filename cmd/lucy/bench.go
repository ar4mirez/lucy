package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/bench"
)

const benchUsage = `Usage:
  lucy bench import [--socket <path>] <file>
  lucy bench ls [--socket <path>] [--org <org>]
  lucy bench run [--socket <path>] [--org <org>] [--class <class>] [--limit <n>] [--retry-failed]
  lucy bench report [--socket <path>] [--org <org>] [--json]

The validation benchmark compares lucy's replay findings with recorded baseline findings from
past pull requests. You provide the import file. lucy reads the commits from its bare clone of
the Runway's repository and refuses cases with missing commits. Replay runs locally without
fetching commits, pushing, opening pull requests or changing working copies.

  import   checks the file and records each case: the same case again changes nothing, a case
           imported again can update its goal, acceptance criteria or catch kinds. Changes to task
           text queue it for replay again. Other changes to an existing case id are refused.
  ls       lists the imported cases, with their findings and how many blocked, and each case's
           replay: pending, replayed (with how many findings lucy's review made; the public-text
           lint's are separate) or failed (transient or deterministic, and why).
  run      replays, in the daemon's background, each case not yet replayed by this lucy in its
           current contents, or whose replay failed transiently (at most --limit, 50 at most): the
           Runway's lucy-review binding reviews it (the docs check among it) through the org's
           gateway within its daily budget, and its commit messages are linted, all on lucy's own
           clone at the case's commits. A case already queued or under replay is not queued again.
           A replay that cannot run is recorded as failed, and the case is not comparable: a
           transient failure (a spent budget, an unavailable gateway or model, a clone not ready
           yet) is replayed by the next run; a deterministic one only with --retry-failed. lucy
           bench ls shows the progress.
  report   matches each replayed case's blocking catches with lucy's blockers (same file, within
           10 lines, or anywhere in it when either names no line) and reports per org and task class:
           caught, each miss, separately reported judgment catches and misses, each of lucy's
           extra blockers, failed and pending cases, and whether the class matches: every case
           replayed, some correctness blocker to measure, and every one caught.
           The gate_open field reports whether a class meets the benchmark criteria. Every case
           must replay and every correctness blocker must be measurable. The replay must
           catch the required share of those findings (100% by default) and reach the minimum
           count (3 by default). The org's Airspace sets these thresholds
           (spec.bench.caughtPercent and spec.bench.minCaught). An open gate alone flies nothing:
           a real repository is dispatched only for a class lucy holds (lucy takeover), and each
           dispatch of a held class checks this gate again, suspending the class when it is shut.
`

func runBench(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, "error: lucy bench needs import or ls\nhelp: run `lucy bench --help`\n")
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, benchUsage)
		return 0
	case "import", "ls", "run", "report":
	default:
		fmt.Fprintf(stderr, "error: unknown bench command %q\nhelp: run `lucy bench --help`\n", args[0])
		return 2
	}
	fs := flag.NewFlagSet("bench "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	org := fs.String("org", "", "")
	class := classFlag(fs)
	limit := fs.Int("limit", 0, "")
	retryFailed := fs.Bool("retry-failed", false, "")
	asJSON := fs.Bool("json", false, "")
	if code, ok := parseFlagsAllowingArgs(fs, args[1:], benchUsage, "lucy bench --help", stdout, stderr); !ok {
		return code
	}
	if *asJSON && args[0] != "report" {
		fmt.Fprint(stderr, "error: --json is only available for bench report\nhelp: run `lucy bench --help`\n")
		return 2
	}
	if args[0] == "import" && (fs.NArg() != 1 || *org != "" || *class != "" || *limit != 0 || *retryFailed) ||
		(args[0] == "ls" || args[0] == "report") && (fs.NArg() != 0 || *class != "" || *limit != 0 || *retryFailed) ||
		args[0] == "run" && (fs.NArg() != 0 || *limit < 0) {
		fmt.Fprintf(stderr, "error: lucy bench %s takes %s\nhelp: run `lucy bench --help`\n", args[0],
			map[string]string{"import": "one file", "ls": "no arguments", "report": "no arguments", "run": "no arguments, and a limit of 0 or more"}[args[0]])
		return 2
	}
	var cases []bench.Case
	if args[0] == "import" {
		f, err := os.Open(fs.Arg(0)) // #nosec G703 -- the benchmark file the owner named on the command line; only read and parsed
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		cases, err = bench.Parse(f)
		_ = f.Close() // read-only
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\nhelp: nothing was imported; fix the file (docs/tech/bench.md) and import it again\n", err)
			return 1
		}
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	if args[0] == "report" {
		ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
		defer cancel()
		var rep api.BenchReport
		if err := c.Call(ctx, api.MethodBenchReport, api.ShadowListParams{Org: *org}, &rep); err != nil {
			return callFailed(err, c, stderr)
		}
		if *asJSON {
			if err := json.NewEncoder(stdout).Encode(rep); err != nil {
				fmt.Fprintf(stderr, "error: %v\n", err)
				return 1
			}
			return 0
		}
		writeBenchReport(stdout, rep)
		return 0
	}
	if args[0] == "run" {
		ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
		defer cancel()
		var res api.BenchRun
		if err := c.Call(ctx, api.MethodBenchRun, api.BenchRunParams{Org: *org, Class: *class, Limit: *limit, RetryFailed: *retryFailed}, &res); err != nil {
			return callFailed(err, c, stderr)
		}
		fmt.Fprintf(stdout, "queued: %d\nwaiting: %d\nrunning: %t\nhelp: run `lucy bench ls` to follow each case's replay\n", res.Queued, res.Waiting, res.Running)
		return 0
	}
	if args[0] == "ls" {
		ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
		defer cancel()
		var list api.BenchList
		if err := c.Call(ctx, api.MethodBenchList, api.ShadowListParams{Org: *org}, &list); err != nil {
			return callFailed(err, c, stderr)
		}
		if len(list.Cases) == 0 {
			fmt.Fprint(stdout, "cases[0]: none\n")
			return 0
		}
		fmt.Fprintf(stdout, "cases[%d]{org,class,case,runway,head,catches,blocking,replay,findings,failure,error}:\n", len(list.Cases))
		for _, k := range list.Cases {
			fmt.Fprintf(stdout, "  %s,%s,%s,%s,%s,%d,%d,%s,%d,%s,%s\n", csv(k.Org), csv(k.Class), csv(k.Case), csv(k.Runway), k.Head[:12], k.Catches, k.Blocking,
				k.Replay, k.Findings, csv(k.Failure), csv(untrusted(k.Error)))
		}
		return 0
	}
	counts := map[string]int{}
	blocking := 0
	for i, k := range cases {
		p := api.BenchCase{Org: k.Org, Case: k.ID, Class: k.Class, Runway: k.Runway, Base: k.Base, Head: k.Head,
			Goal: k.Goal, Acceptance: k.Acceptance, Catches: []api.BenchCatch{}}
		for _, x := range k.Catches {
			p.Catches = append(p.Catches, api.BenchCatch{File: x.File, Line: x.Line, Severity: x.Severity, Title: x.Title,
				Blocking: x.Blocking, Check: x.Check, Kind: x.Kind})
		}
		ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
		var res api.BenchImported
		err := c.Call(ctx, api.MethodBenchImport, p, &res)
		cancel()
		if err != nil {
			fmt.Fprintf(stdout, "imported: %d\nunchanged: %d\nstopped_at: case %s (%d of %d)\n", counts["recorded"], counts["unchanged"], csv(k.ID), i+1, len(cases))
			code := callFailed(err, c, stderr)
			fmt.Fprintf(stderr, "help: the %d cases before it stay recorded; fix the file and import it again, which leaves them unchanged\n", i)
			return code
		}
		counts[res.Outcome]++
		blocking += res.Blocking
	}
	fmt.Fprintf(stdout, "imported: %d\nunchanged: %d\nblocking_catches: %d\n", counts["recorded"], counts["unchanged"], blocking)
	return 0
}

// writeBenchReport prints the benchmark's report: each org's gate, then each class, its misses and
// its extras.
func writeBenchReport(stdout io.Writer, rep api.BenchReport) {
	if len(rep.Gates) > 0 {
		fmt.Fprintf(stdout, "gates[%d]{org,caught_percent,min_caught,recorded_seq}:\n", len(rep.Gates))
		for _, g := range rep.Gates {
			fmt.Fprintf(stdout, "  %s,%d,%d,%d\n", csv(g.Org), g.CaughtPercent, g.MinCaught, g.Seq)
		}
	}
	if len(rep.Classes) == 0 {
		fmt.Fprint(stdout, "classes[0]: none\n")
		return
	}
	fmt.Fprintf(stdout, "classes[%d]{org,class,gate_open,matching,cases,replayed,failed,pending,blocking,caught,missed,unmeasurable,extra,same_family,gate_why,why,judgment_caught,judgment_missed}:\n", len(rep.Classes))
	for _, k := range rep.Classes {
		fmt.Fprintf(stdout, "  %s,%s,%t,%t,%d,%d,%d,%d,%d,%d,%d,%d,%d,%d,%s,%s,%d,%d\n", csv(k.Org), csv(k.Class), k.GateOpen, k.Matching, k.Cases, k.Replayed,
			k.Failed, k.Pending, k.Blocking, k.Caught, k.Missed, k.Unmeasurable, k.Extra, k.SameFamily, csv(k.GateWhy), csv(k.Why), k.JudgmentCaught, k.JudgmentMissed)
	}
	for _, k := range rep.Classes {
		for _, m := range k.Misses {
			fmt.Fprintf(stdout, "missed: %s/%s %s\n", untrusted(k.Org), untrusted(k.Class), untrusted(m))
		}
		for _, c := range k.JudgmentCatches {
			fmt.Fprintf(stdout, "judgment caught: %s/%s %s\n", untrusted(k.Org), untrusted(k.Class), untrusted(c))
		}
		for _, m := range k.JudgmentMisses {
			fmt.Fprintf(stdout, "judgment missed: %s/%s %s\n", untrusted(k.Org), untrusted(k.Class), untrusted(m))
		}
	}
	for _, k := range rep.Classes {
		for _, x := range k.Extras {
			fmt.Fprintf(stdout, "extra: %s/%s %s\n", untrusted(k.Org), untrusted(k.Class), untrusted(x))
		}
	}
}
