package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

const sandboxUsage = `Usage:
  lucy sandbox up|restart|down [--socket <path>] <org>
  lucy sandbox held [--socket <path>]
  lucy sandbox confirm [--socket <path>] <org> <op> <decision>

The daemon acts on the containers of the orgs whose Sandbox binding it opened, and only through
its policy engine: it asks with the sessions live in the container as facts and records the
decision before the provider is called. Starting, restarting or stopping a container stops
the work in it.

  up        starts the org's container; restart recreates the running one; down stops the org and
            removes its container. With no session live in it the operation runs. With live
            sessions it holds: nothing runs, and the answer names the sessions and the decision to
            confirm. The daemon also stops, on its own, a container it started once it has had no
            work for 30 minutes, by the same guarded down.
  held      lists each container operation that waits on you: the org, the operation, the
            decision that waits, the sessions it would stop and when it was decided, oldest first.
  confirm   confirms stopping exactly the sessions that decision named. lucy's next request for
            the operation is then cleared, once, while those sessions are unchanged; if a session
            starts or ends first, the confirmation lapses and the operation waits on you again.
            A newer decision replaces the one you confirm: run held again and confirm that one.
`

func runSandbox(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, "error: lucy sandbox needs up, restart, down, held or confirm\nhelp: run `lucy sandbox --help`\n")
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, sandboxUsage)
		return 0
	case "up", "restart", "down":
		return runSandboxRequest(args[0], args[1:], stdout, stderr)
	case "held":
		return runSandboxHeld(args[1:], stdout, stderr)
	case "confirm":
		return runSandboxConfirm(args[1:], stdout, stderr)
	}
	fmt.Fprintf(stderr, "error: unknown sandbox command %q\nhelp: run `lucy sandbox --help`\n", args[0])
	return 2
}

func runSandboxRequest(op string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sandbox "+op, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args, sandboxUsage, "lucy sandbox --help", stdout, stderr); !ok {
		return code
	}
	if fs.NArg() != 1 || strings.HasPrefix(fs.Arg(0), "-") {
		fmt.Fprintf(stderr, "error: lucy sandbox %s needs one org, after any flags\nhelp: run `lucy sandbox --help`\n", op)
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), sandboxRequestTimeout)
	defer cancel()
	res, err := c.SandboxRequest(ctx, api.RequestParams{Org: fs.Arg(0), Op: op})
	if err != nil {
		return callFailed(err, c, stderr)
	}
	writeRequest(stdout, res)
	if !res.Acted {
		return 1
	}
	return 0
}

// sandboxRequestTimeout bounds the call: an up or restart may pull an image, and the daemon gives
// the provider as long as the hold lasts.
const sandboxRequestTimeout = 16 * time.Minute

func writeRequest(w io.Writer, res api.RequestResult) {
	org, op := untrusted(res.Org), untrusted(res.Op)
	switch {
	case res.Acted:
		fmt.Fprintf(w, "acted: %s %s\ndecision: %d\n", op, org, res.Decision)
	case res.Error != "":
		fmt.Fprintf(w, "failed: %s %s\ndecision: %d\nerror: %s\n", op, org, res.Decision, untrusted(res.Error))
		fmt.Fprintf(w, "help: the decision stands; run `lucy sandbox %s %s` again once the provider is reachable\n", op, org)
	default:
		live := make([]string, len(res.LiveSessions))
		for i, s := range res.LiveSessions {
			live[i] = untrusted(s)
		}
		fmt.Fprintf(w, "%s: %s %s\ndecision: %d\nreason: %s\nlive_sessions[%d]: %s\n", untrusted(res.Outcome), op, org, res.Decision,
			untrusted(res.Reason), len(live), csv(strings.Join(live, " ")))
		if res.NeedsOwner {
			fmt.Fprintf(w, "help: run `lucy sandbox confirm %s %s %d` to confirm stopping those sessions, then run `lucy sandbox %s %s` again\n", org, op, res.Decision, op, org)
		}
	}
}

func runSandboxHeld(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sandbox held", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlags(fs, args, sandboxUsage, "lucy sandbox --help", stdout, stderr); !ok {
		return code
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	list, err := c.SandboxHeld(ctx)
	if err != nil {
		return callFailed(err, c, stderr)
	}
	writeHeld(stdout, list)
	return 0
}

func writeHeld(w io.Writer, list api.HeldList) {
	if len(list.Held) == 0 {
		fmt.Fprint(w, "held[0]: no container operation waits on you\n")
		return
	}
	fmt.Fprintf(w, "held[%d]{org,op,decision,outcome,since,live_sessions}:\n", len(list.Held))
	for _, h := range list.Held {
		live := make([]string, len(h.LiveSessions))
		for i, s := range h.LiveSessions {
			live[i] = untrusted(s)
		}
		fmt.Fprintf(w, "  %s,%s,%d,%s,%s,%s\n", untrusted(h.Org), untrusted(h.Op), h.Decision, untrusted(h.Outcome),
			h.Since.Format(time.RFC3339), csv(strings.Join(live, " ")))
	}
	fmt.Fprint(w, "help: run `lucy sandbox confirm <org> <op> <decision>` to confirm stopping those sessions\n")
}

func runSandboxConfirm(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sandbox confirm", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, sandboxUsage)
			return 0
		}
		fmt.Fprintf(stderr, "error: %v\nhelp: run `lucy sandbox --help`\n", err)
		return 2
	}
	if fs.NArg() != 3 {
		fmt.Fprint(stderr, "error: lucy sandbox confirm needs an org, an operation and a decision\nhelp: run `lucy sandbox --help`; `lucy sandbox held` lists what waits on you\n")
		return 2
	}
	decision, err := strconv.ParseInt(fs.Arg(2), 10, 64)
	if err != nil || decision < 1 {
		fmt.Fprintf(stderr, "error: the decision must be a positive number, not %q\nhelp: run `lucy sandbox held`\n", fs.Arg(2))
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	res, err := c.SandboxConfirm(ctx, api.ConfirmParams{Org: fs.Arg(0), Op: fs.Arg(1), Decision: decision})
	if err != nil {
		return callFailed(err, c, stderr)
	}
	fmt.Fprintf(stdout, "confirmed: %s %s\napproval: %s\n", res.Op, res.Org, res.Approval)
	return 0
}
