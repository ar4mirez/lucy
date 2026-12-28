package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/bench"
)

const benchUsage = `Usage:
  lucy bench import [--socket <path>] <file>
  lucy bench ls [--socket <path>] [--org <org>]
  lucy bench run [--socket <path>] [--org <org>] [--class <class>] [--limit <n>] [--retry-failed] [--configs <file>]
  lucy bench report [--socket <path>] [--org <org>]

The validation benchmark compares lucy's replay findings with recorded baseline findings from
past pull requests. You provide the import file. lucy reads the commits from its bare clone of
the Runway's repository and refuses cases with missing commits. Replay runs locally without
fetching commits, pushing, opening pull requests or changing working copies.

  import   checks the file and records each case: the same case again changes nothing, a case
           imported again can update task text, blocking labels and scoring evidence. Changes to
           task text or blocking labels make it eligible for replay again. Other changes to an
           existing case id are refused.
  ls       lists the imported cases, with their findings and how many blocked, and each case's
           replay: pending, replayed (with how many findings lucy's review made; the public-text
           lint's are separate, and review_seq identifies the review event) or failed (transient
           or deterministic, and why).
  run      replays, in the daemon's background, each case not yet replayed by this lucy in its
           current contents, or whose replay failed transiently (at most --limit, 50 at most): the
           Runway's lucy-review binding reviews it (the docs check among it) through the org's
           gateway within its daily budget, and its commit messages are linted, all on lucy's own
           clone at the case's commits. A case already queued or under replay is not queued again.
           A replay that cannot run is recorded as failed, and the case is not comparable: a
           transient failure (a spent budget, an unavailable gateway or model, a clone not ready
           yet) is replayed by the next run; a deterministic one only with --retry-failed. lucy
           bench ls shows the progress. With --configs, replay each case under the named
           reviewer configurations in a JSON file. Each entry has name, model_family and
           harness (lucy-review). The limit counts replays across the whole comparison.
  report   gives each blocking catch credit for one adjudicated same-issue blocker near a scoring
           site. The class report includes misses, judgment catches and misses, same-issue
           findings below blocker, extra blockers, and replay status. Named configurations
           show token cost, catch rate and misses for each org and class.
           The gate_open field reports whether a class meets the benchmark criteria. Every case
           must replay and every correctness blocker must be measurable. The replay must
           catch the required share of those findings (70% by default) and reach the minimum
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
	configFile := fs.String("configs", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args[1:], benchUsage, "lucy bench --help", stdout, stderr); !ok {
		return code
	}
	var hasConfigs bool
	fs.Visit(func(f *flag.Flag) { hasConfigs = hasConfigs || f.Name == "configs" })
	if hasConfigs && (args[0] != "run" || *configFile == "") {
		fmt.Fprintln(stderr, "error: --configs needs a file and is available on lucy bench run")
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
	var configs []api.BenchConfiguration
	if hasConfigs {
		parsed, err := readBenchConfigurations(*configFile)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\nhelp: see docs/tech/bench.md for the configuration format\n", err)
			return 1
		}
		configs = parsed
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
		writeBenchReport(stdout, rep)
		return 0
	}
	if args[0] == "run" {
		ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
		defer cancel()
		var res api.BenchRun
		params := api.BenchRunParams{Org: *org, Class: *class, Limit: *limit, RetryFailed: *retryFailed, Configurations: configs}
		if err := c.Call(ctx, api.MethodBenchRun, params, &res); err != nil {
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
		fmt.Fprintf(stdout, "cases[%d]{org,class,case,runway,head,catches,blocking,replay,findings,failure,error,review_seq}:\n", len(list.Cases))
		for _, k := range list.Cases {
			fmt.Fprintf(stdout, "  %s,%s,%s,%s,%s,%d,%d,%s,%d,%s,%s,%d\n", csv(k.Org), csv(k.Class), csv(k.Case), csv(k.Runway), k.Head[:12], k.Catches, k.Blocking,
				k.Replay, k.Findings, csv(k.Failure), csv(untrusted(k.Error)), k.ReviewSeq)
		}
		writeBenchComparisonReplays(stdout, list.Cases)
		return 0
	}
	counts := map[string]int{}
	blocking := 0
	for i, k := range cases {
		p := api.BenchCase{Org: k.Org, Case: k.ID, Class: k.Class, Runway: k.Runway, Base: k.Base, Head: k.Head,
			Goal: k.Goal, Acceptance: k.Acceptance, Catches: []api.BenchCatch{}}
		for _, x := range k.Catches {
			catch := api.BenchCatch{File: x.File, Line: x.Line, Severity: x.Severity, Title: x.Title,
				Blocking: x.Blocking, Check: x.Check, Kind: x.Kind, Key: x.Key}
			for _, a := range x.Anchors {
				catch.Anchors = append(catch.Anchors, api.BenchAnchor(a))
			}
			p.Catches = append(p.Catches, catch)
		}
		for _, a := range k.Adjudications {
			p.Adjudications = append(p.Adjudications, api.BenchAdjudication(a))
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

func readBenchConfigurations(path string) ([]api.BenchConfiguration, error) {
	// Honor the owner's symlink, then restrict the open to the selected file's directory.
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		return nil, err
	}
	defer root.Close() //nolint:errcheck // read-only
	f, err := root.Open(filepath.Base(resolved))
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	parsed, err := bench.ParseConfigurations(f)
	if err != nil {
		return nil, err
	}
	configs := make([]api.BenchConfiguration, len(parsed))
	for i, config := range parsed {
		configs[i] = api.BenchConfiguration(config)
	}
	return configs, nil
}

func writeBenchComparisonReplays(stdout io.Writer, cases []api.BenchCaseInfo) {
	count := 0
	for _, c := range cases {
		count += len(c.Comparisons)
	}
	if count == 0 {
		return
	}
	fmt.Fprintf(stdout, "comparison_replays[%d]{org,case,configuration,model_family,harness,model,replay,cost_tokens,review_seq,failure,error}:\n", count)
	for _, c := range cases {
		for _, r := range c.Comparisons {
			k := r.Configuration
			fmt.Fprintf(stdout, "  %s,%s,%s,%s,%s,%s,%s,%d,%d,%s,%s\n", csv(c.Org), csv(c.Case), csv(k.Name), csv(k.ModelFamily), csv(k.Harness),
				csv(r.Model), r.Replay, r.CostTokens, r.ReviewSeq, csv(r.Failure), csv(untrusted(r.Error)))
		}
	}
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
	fmt.Fprintf(stdout, "classes[%d]{org,class,gate_open,matching,cases,replayed,failed,pending,blocking,caught,missed,unmeasurable,extra,same_family,gate_why,why,judgment_caught,judgment_missed,lower_severity}:\n", len(rep.Classes))
	for _, k := range rep.Classes {
		fmt.Fprintf(stdout, "  %s,%s,%t,%t,%d,%d,%d,%d,%d,%d,%d,%d,%d,%d,%s,%s,%d,%d,%d\n", csv(k.Org), csv(k.Class), k.GateOpen, k.Matching, k.Cases, k.Replayed,
			k.Failed, k.Pending, k.Blocking, k.Caught, k.Missed, k.Unmeasurable, k.Extra, k.SameFamily, csv(k.GateWhy), csv(k.Why), k.JudgmentCaught, k.JudgmentMissed, k.LowerSeverity)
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
		for _, f := range k.LowerSeverityFindings {
			fmt.Fprintf(stdout, "lower severity: %s/%s %s\n", untrusted(k.Org), untrusted(k.Class), untrusted(f))
		}
	}
	for _, k := range rep.Classes {
		for _, x := range k.Extras {
			fmt.Fprintf(stdout, "extra: %s/%s %s\n", untrusted(k.Org), untrusted(k.Class), untrusted(x))
		}
	}
	if len(rep.Comparisons) > 0 {
		fmt.Fprintf(stdout, "comparisons[%d]{org,class,configuration,model_family,harness,cases,replayed,failed,pending,blocking,caught,missed,catch_percent,cost_tokens}:\n", len(rep.Comparisons))
	}
	for _, r := range rep.Comparisons {
		k := r.Configuration
		rate := ""
		if r.CatchRateBPS != nil {
			rate = fmt.Sprintf("%d.%02d", *r.CatchRateBPS/100, *r.CatchRateBPS%100)
		}
		fmt.Fprintf(stdout, "  %s,%s,%s,%s,%s,%d,%d,%d,%d,%d,%d,%d,%s,%d\n", csv(r.Org), csv(r.Class), csv(k.Name), csv(k.ModelFamily), csv(k.Harness),
			r.Cases, r.Replayed, r.Failed, r.Pending, r.Blocking, r.Caught, r.Missed, rate, r.CostTokens)
	}
	for _, r := range rep.Comparisons {
		for _, miss := range r.Misses {
			fmt.Fprintf(stdout, "comparison missed: %s/%s %s/%s/%s %s\n", r.Org, r.Class, r.Configuration.Name, r.Configuration.ModelFamily, r.Configuration.Harness, untrusted(miss))
		}
	}
}
