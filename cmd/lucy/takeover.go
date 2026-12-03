package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

const takeoverUsage = `Usage:
  lucy takeover [--socket <path>] <org> <class> --repo <runway>... --reason <text> [--posture <posture>] [--shape <shape>]
  lucy takeover ls [--socket <path>] [--org <org>] [--json]

lucy takes over one ship task class of an org at a time, on evidence the daemon checks itself, and
only on your word (D17). The record is kept in lucy's event log, and the takeover gate reads it: a
Flight on a real repository is dispatched only when its spec.class is held for its Runway at the
recorded remote, under a posture no looser than the record's. A suspended class gets no new
dispatch and no merge, but its flights in flight go on; a handed-back class gets nothing.

  takeover  records that lucy holds <class> of <org> on the Runways named by --repo (repeat it for
            each Runway), with --reason saying why. --posture is the ceiling a flight of the
            class merges under (owner when absent; green or client); --shape is the class's shape
            (ship when absent). It is refused, with every failing check listed and nothing
            recorded, when: the org has no admitted Airspace; the shape is not ship (research and
            holder classes are not taken over); lucy holds the class already; the shadow class is
            blocked or has no task (lucy shadow report); the bench gate is shut or has no case of
            the class (lucy bench report); the org has no Sandbox binding that opens; a Runway is
            not configured, names no repository (a local fixture) or its remote does not resolve;
            the posture is looser than a Runway's; or a Runway's forge reports no required checks
            on its branch. A suspended or handed-back class may be taken again, which checks the
            evidence again. It needs the admin scope, which no paired device holds.
  ls        lists the records: each org and class, its state (held, suspended or handed_back),
            posture, Runways, who took it and when. --json writes the record as its versioned
            contract, which the existing supervisor reads before it queues a task: it skips a class
            that is held or suspended.
`

// repoFlag collects each --repo.
type repoFlag []string

func (r *repoFlag) String() string { return strings.Join(*r, ",") }

func (r *repoFlag) Set(v string) error {
	*r = append(*r, v)
	return nil
}

// parseInterleaved parses fs's flags wherever they stand among args, and returns the other
// arguments in order. "--" ends the flags.
func parseInterleaved(fs *flag.FlagSet, args []string, usage, helpCmd string, stdout, stderr io.Writer) ([]string, int, bool) {
	var pos []string
	for {
		if code, ok := parseFlagsAllowingArgs(fs, args, usage, helpCmd, stdout, stderr); !ok {
			return nil, code, false
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos, 0, true
		}
		if len(args) > len(rest) && args[len(args)-len(rest)-1] == "--" {
			return append(pos, rest...), 0, true
		}
		pos, args = append(pos, rest[0]), rest[1:]
	}
}

func runTakeover(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprint(stdout, takeoverUsage)
		return 0
	}
	if len(args) > 0 && args[0] == "ls" {
		return runTakeoverList(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("takeover", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	var repos repoFlag
	fs.Var(&repos, "repo", "")
	reason := fs.String("reason", "", "")
	posture := fs.String("posture", "", "")
	shape := fs.String("shape", "", "")
	pos, code, ok := parseInterleaved(fs, args, takeoverUsage, "lucy takeover --help", stdout, stderr)
	if !ok {
		return code
	}
	if len(pos) != 2 || len(repos) == 0 || strings.TrimSpace(*reason) == "" {
		fmt.Fprint(stderr, "error: lucy takeover needs an org, a class, at least one --repo <runway> and --reason <text>\nhelp: run `lucy takeover --help`\n")
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	res, err := c.Takeover(ctx, api.TakeoverParams{Org: pos[0], Class: pos[1], Runways: repos, Reason: *reason, Posture: *posture, Shape: *shape})
	if err != nil {
		return callFailed(err, c, stderr)
	}
	if !res.Taken || res.Takeover == nil {
		fmt.Fprintf(stdout, "taken: false\nrefused[%d]{check,runway,why}:\n", len(res.Refused))
		for _, r := range res.Refused {
			fmt.Fprintf(stdout, "  %s,%s,%s\n", csv(r.Check), untrusted(r.Runway), untrusted(r.Why))
		}
		fmt.Fprint(stderr, "error: the takeover is refused; nothing was recorded\nhelp: fix each reason listed, then run lucy takeover again\n")
		return 1
	}
	t := res.Takeover
	fmt.Fprintf(stdout, "taken: %s/%s\nstate: %s\nshape: %s\nposture: %s\ntaken_by: %s\ntaken_at: %s\n", untrusted(t.Org), untrusted(t.Class),
		csv(t.State), csv(t.Shape), csv(t.Posture), untrusted(t.TakenBy), t.TakenAt.UTC().Format(time.RFC3339))
	writeTakeoverRunways(stdout, t.Runways)
	return 0
}

func writeTakeoverRunways(w io.Writer, rws []api.TakeoverRunway) {
	fmt.Fprintf(w, "runways[%d]{name,repository,remote,branch,posture,required_checks}:\n", len(rws))
	for _, rw := range rws {
		fmt.Fprintf(w, "  %s,%s,%s,%s,%s,%s\n", untrusted(rw.Name), untrusted(rw.Repository), untrusted(rw.Remote), untrusted(rw.Branch),
			csv(rw.Posture), untrusted(strings.Join(rw.RequiredChecks, " ")))
	}
}

func runTakeoverList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("takeover ls", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	org := fs.String("org", "", "")
	asJSON := fs.Bool("json", false, "")
	pos, code, ok := parseInterleaved(fs, args, takeoverUsage, "lucy takeover --help", stdout, stderr)
	if !ok {
		return code
	}
	if len(pos) != 0 {
		fmt.Fprint(stderr, "error: lucy takeover ls takes no arguments\nhelp: run `lucy takeover --help`\n")
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	list, err := c.Takeovers(ctx, *org)
	if err != nil {
		return callFailed(err, c, stderr)
	}
	if *asJSON {
		if list.Version != api.TakeoverListVersion {
			fmt.Fprintf(stderr, "error: the daemon answers takeover list version %d; this lucy writes version %d\nhelp: run the same lucy version as the daemon\n",
				list.Version, api.TakeoverListVersion)
			return 1
		}
		if err := json.NewEncoder(stdout).Encode(list); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	}
	if len(list.Takeovers) == 0 {
		fmt.Fprint(stdout, "takeovers[0]: none\n")
		return 0
	}
	fmt.Fprintf(stdout, "takeovers[%d]{org,class,state,posture,runways,taken_by,taken_at,why}:\n", len(list.Takeovers))
	for _, t := range list.Takeovers {
		names := make([]string, 0, len(t.Runways))
		for _, rw := range t.Runways {
			names = append(names, rw.Name)
		}
		fmt.Fprintf(stdout, "  %s,%s,%s,%s,%s,%s,%s,%s\n", untrusted(t.Org), untrusted(t.Class), csv(t.State), csv(t.Posture),
			untrusted(strings.Join(names, " ")), untrusted(t.TakenBy), t.TakenAt.UTC().Format(time.RFC3339), untrusted(t.Why))
	}
	return 0
}
