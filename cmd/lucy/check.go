package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/server"
)

const checkUsage = `Usage:
  lucy check [--socket <path>] <org>/<runway> [<dir>]

Runs a Runway's checks (build, test, lint, and any other stage its CodeAnalysis AdapterBinding of
type lucy-check names) in the git work tree <dir>, the current directory by default, as plain
processes: no agent drives them (LUCY-VAL-001). Each stage runs its argv with only PATH, HOME,
USER, LOGNAME, the locale, TERM, TZ and TMPDIR from your environment: no token and no socket of
lucy's reaches it. Only failures are shown: the failing stage, its exit status, the lines of its
output that say what failed (FAIL and panic lines, with their messages) and the end of its output,
in at most 40 lines and 4096 bytes.

Each stage's result is kept by the daemon, by the work tree's hash (tracked and untracked files,
not ignored ones) and the stage's own config, so a stage that passed on the same tree is not run
again (LUCY-VAL-006). A failure is never reused: the stage runs again, so a flaky one can pass. It exits 0 when no hard stage failed, 1 when one did, or when the daemon would not
keep the results (after showing the failures). A Runway without exactly one lucy-check binding in
use has no checks: lucy check says so, its pull requests wait for you, and lucy config status shows
each binding's Checks condition.
`

func runCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args, checkUsage, "lucy check --help", stdout, stderr); !ok {
		return code
	}
	org, runway, ok := strings.Cut(fs.Arg(0), "/")
	if fs.NArg() < 1 || fs.NArg() > 2 || !ok || org == "" || runway == "" {
		fmt.Fprint(stderr, "error: lucy check takes <org>/<runway> and, optionally, a work tree\nhelp: run `lucy check --help`\n")
		return 2
	}
	dir := "."
	if fs.NArg() == 2 {
		dir = fs.Arg(1)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	var cfg api.ChecksConfig
	err = c.Call(ctx, api.MethodChConfig, api.ChecksParams{Org: org, Runway: runway}, &cfg)
	cancel()
	if err != nil {
		return callFailed(err, c, stderr)
	}
	conf := check.Config{Org: org, Runway: runway}
	for _, s := range cfg.Stages {
		conf.Stages = append(conf.Stages, check.Stage{Name: s.Name, Run: s.Run, Timeout: time.Duration(s.TimeoutSeconds) * time.Second, Enforcement: s.Enforcement, Kind: s.Kind})
	}
	// An interrupt stops the running stage with all its processes, through its own process group.
	sctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	r := &check.Runner{Cache: apiCache{c: c, org: org, runway: runway}}
	results, err := r.Run(sctx, dir, conf)
	if err != nil {
		if len(results) > 0 {
			printCheck(results, stdout)
		}
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return printCheck(results, stdout)
}

// printCheck shows only what failed, then one line of totals.
func printCheck(results []check.Result, stdout io.Writer) int {
	failed, soft, reused := 0, 0, 0
	for _, r := range results {
		if r.Cached {
			reused++
		}
		if r.Outcome == check.Pass {
			continue
		}
		label := "FAIL"
		if r.Enforcement == check.Soft {
			label, soft = "soft fail", soft+1
		} else {
			failed++
		}
		why := fmt.Sprintf("exit %d", r.Exit)
		if r.Outcome == check.Timeout {
			why = "timed out"
		} else if r.Outcome == check.Error {
			why = "could not run"
		}
		fmt.Fprintf(stdout, "%s %s (%s)\n", label, r.Stage, why)
		for _, l := range strings.Split(r.Tail, "\n") {
			fmt.Fprintf(stdout, "  %s\n", untrusted(l))
		}
	}
	if len(results) > 0 && results[0].CacheBypassed != "" {
		fmt.Fprintf(stdout, "cache bypassed: %s\n", untrusted(results[0].CacheBypassed))
	}
	tree := ""
	if len(results) > 0 {
		tree = results[0].Tree
		if len(tree) > 12 {
			tree = tree[:12]
		}
	}
	fmt.Fprintf(stdout, "check: %d stages on tree %s: %d passed, %d failed, %d soft failures, %d reused\n",
		len(results), tree, len(results)-failed-soft, failed, soft, reused)
	if failed > 0 {
		return 1
	}
	return 0
}

// apiCache keeps results through the daemon.
type apiCache struct {
	c           *client.Client
	org, runway string
	lease       runner.LeaseRef // a runner's lease: its results count for the push gate; zero for lucy check
}

func (a apiCache) Lookup(ctx context.Context, keys []string) (map[string]check.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, client.DefaultTimeout)
	defer cancel()
	var res api.ChecksResults
	if err := a.c.Call(ctx, api.MethodChLookup, api.ChecksLookupParams{Org: a.org, Runway: a.runway, Keys: keys}, &res); err != nil {
		return nil, err
	}
	out := map[string]check.Result{}
	for _, r := range res.Results {
		out[r.Key] = server.ResultOf(r)
	}
	return out, nil
}

func (a apiCache) Record(ctx context.Context, rs []check.Result) error {
	ctx, cancel := context.WithTimeout(ctx, client.DefaultTimeout)
	defer cancel()
	p := api.ChecksRecordParams{Org: a.org, Runway: a.runway, Runner: a.lease.Runner, Run: a.lease.Run, Fence: a.lease.Fence}
	for _, r := range rs {
		p.Results = append(p.Results, server.CheckResultOf(r))
	}
	return a.c.Call(ctx, api.MethodChRecord, p, &api.ChecksRecorded{})
}

// apiChecks gives a runner each Runway's checks, and keeps their results, through the daemon.
type apiChecks struct{ c *client.Client }

func (a apiChecks) Config(ctx context.Context, org, runway string) (check.Config, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, client.DefaultTimeout)
	defer cancel()
	var cfg api.ChecksConfig
	err := a.c.Call(ctx, api.MethodChConfig, api.ChecksParams{Org: org, Runway: runway}, &cfg)
	var ae *api.Error
	if errors.As(err, &ae) && ae.Code == api.CodeInvalidParams {
		return check.Config{}, false, nil // the Runway has no checks
	}
	if err != nil {
		return check.Config{}, false, err
	}
	out := check.Config{Org: org, Runway: runway}
	for _, s := range cfg.Stages {
		out.Stages = append(out.Stages, check.Stage{Name: s.Name, Run: s.Run, Timeout: time.Duration(s.TimeoutSeconds) * time.Second, Enforcement: s.Enforcement, Kind: s.Kind})
	}
	return out, true, nil
}

func (a apiChecks) Cache(org, runway string, lease runner.LeaseRef) check.Cache {
	return apiCache{c: a.c, org: org, runway: runway, lease: lease}
}
