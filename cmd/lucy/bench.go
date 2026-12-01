package main

import (
	"context"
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

The validation benchmark (LUCY-VAL-008): past pull requests, with the findings no-mistakes made on
them, replayed through lucy's own pipeline before lucy takes a task class over. You produce the
file (docs/tech/bench.md); lucy fetches nothing for it, pushes nothing, opens no pull request and
touches no working copy. It reads each case's commits only from its own bare clone of the Runway's
repository, and refuses a case whose commits that clone does not hold.

  import   checks the file and records each case once: the same case again changes nothing, and
           a case id imported before with other contents is refused.
  ls       lists the imported cases, with their findings and how many blocked.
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
	case "import", "ls":
	default:
		fmt.Fprintf(stderr, "error: unknown bench command %q\nhelp: run `lucy bench --help`\n", args[0])
		return 2
	}
	fs := flag.NewFlagSet("bench "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	org := fs.String("org", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args[1:], benchUsage, "lucy bench --help", stdout, stderr); !ok {
		return code
	}
	if args[0] == "import" && (fs.NArg() != 1 || *org != "") || args[0] == "ls" && fs.NArg() != 0 {
		fmt.Fprintf(stderr, "error: lucy bench %s takes %s\nhelp: run `lucy bench --help`\n", args[0],
			map[string]string{"import": "one file", "ls": "no arguments"}[args[0]])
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
		fmt.Fprintf(stdout, "cases[%d]{org,class,case,runway,head,catches,blocking}:\n", len(list.Cases))
		for _, k := range list.Cases {
			fmt.Fprintf(stdout, "  %s,%s,%s,%s,%s,%d,%d\n", csv(k.Org), csv(k.Class), csv(k.Case), csv(k.Runway), k.Head[:12], k.Catches, k.Blocking)
		}
		return 0
	}
	counts := map[string]int{}
	blocking := 0
	for i, k := range cases {
		p := api.BenchCase{Org: k.Org, Case: k.ID, Class: k.Class, Runway: k.Runway, Base: k.Base, Head: k.Head, Catches: []api.BenchCatch{}}
		for _, x := range k.Catches {
			p.Catches = append(p.Catches, api.BenchCatch{File: x.File, Line: x.Line, Severity: x.Severity, Title: x.Title, Blocking: x.Blocking})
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
