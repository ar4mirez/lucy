// Command lucy is a headless supervisor for autonomous coding agents.
//
// So far: version, help, self-update, the daemon, the first API clients (status, events),
// config validation, audit chain verification and the local runner.
// Everything else lands in the m1 slices (see docs/milestones/m1.md).
package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/gitsock"
	"github.com/ar4mirez/lucy/internal/selfupdate"
)

// Set at build time with -ldflags "-X main.version=<v>"; goreleaser sets it (.goreleaser.yaml).
var version = "dev"

const usage = `lucy: a headless supervisor for autonomous coding agents.

Usage:
  lucy [flags]
  lucy version
  lucy self-update [--to <version> | --check]
  lucy daemon [--socket <path>] [--db <path>] [--resources <dir>]
  lucy daemon stop
  lucy status
  lucy events [--after <seq>] [--limit <n>]
  lucy config validate [<dir>]
  lucy config status
  lucy config reload
  lucy audit verify
  lucy attach [--input] <org>/<run>
  lucy mcp
  lucy tui
  lucy devices ls | pair --name <n> | revoke <id>
  lucy backup [ls | --to <dir>]
  lucy preflight --check [--json] [--socket <path>]
  lucy replay <org>/<run> [--recorder-dir <dir>] [--json]
  lucy remote add <name> <url> --fingerprint <fp> --code <code> | ls
  lucy --remote <name> <command> ...
  lucy questions
  lucy answer <flight> <answer>...
  lucy decisions [--all] [--json]
  lucy flights [--json]
  lucy flight new --org <org> --runway <runway> [--name <n>] [--goal <g>] [--acceptance <a>] [--from-issue <n>] [--dry-run] ...
  lucy approve <flight>
  lucy refresh [--full-review] <flight>
  lucy cancel <org>/<flight>[#<run>]
  lucy respec <org>/<flight>
  lucy merge <flight>
  lucy sandbox up|restart|down <org> | held | confirm <org> <op> <decision>
  lucy gateway --org <org> [--listen <path>]
  lucy vault set|ls|rm --org <org> [<name>]
  lucy capability ls | revoke <id>
  lucy proof show <org>/<run> | verify --org <org> <file> | key ls <org> | key revoke <org> <id>
  lucy worktree ls | discard <org>/<repo>/<slot> --confirm <org>/<repo>/<slot>
  lucy shadow import <file> | ls [--org <org>]
  lucy bench import <file> | ls [--org <org>] | run [--org <org>] [--class <c>] | report [--org <org>]
  lucy handback <org> <class> [--json]
  lucy takeover <org> <class> --repo <runway>... --reason <text> | ls [--org <org>] [--json]
  lucy check <org>/<runway> [<dir>]
  lucy runner --org <org> [--socket <path>] [--id <name>] [--root <dir>] -- <command> [<args>...]

Flags:
  -h, --help       show this help
  -v, --version    print the version

Selected commands:
  version        print the version
  self-update    update lucy through mise, which installed it
  daemon         run the daemon: the API on a unix socket, over the event store
  status         show the running daemon's status, through its API
  events         list events from the daemon's log
  config         validate spec resources; show the daemon's view of them; reload them
  audit          verify the hash-chained audit log
  runner         run a runner on this machine: lease runs, run a command for each
  pilot-io       a run's Pilot process in its org's container: relays the program's streams
  pilot-checkout a run's checkout in its org's container, from the run's git socket
  git-relay      git's ext:: transport in an org's container: the run's git socket
  check-stages   a run's check stages in its org's container, in a checkout of the commit
  decisions      list the decisions that wait on you
  flights        list the Flights the daemon loaded; --json as the spec's BacklogTask;
                 report prints a research Flight's report; adopt holds a bot's pull request
  approve        approve, as the owner, the merge a flight holds for
  refresh        bring a flight's pull request up to date with its base, or prove its head
  respec         re-specify an in-flight flight's goal and acceptance from its reloaded Flight file, recorded under your name
  cancel         cancel a flight: stop its live run and ground it, recorded under your name
  flight         write a new Flight resource from flags (or a forge issue), checked, then reload
  merge          ask for a flight's merge to be decided now, through lucy's one merge function
  sandbox        start, restart or stop an org's container; list and confirm those that wait on you
  gateway        run an org's credential gateway
  vault          set, list and remove an org's credentials
  capability     list and revoke the runs' gateway capability tokens
  proof          show and verify the signed proofs of pushes; list and revoke an org's proof keys
  shadow         import the existing supervisor's tasks from an offline file, and list them
  bench          replay validation on past pull requests and compare with baseline findings
  handback       hand back a task class and show where to pick up its work
  takeover       take over one ship task class of an org on checked evidence; list the records
  check          run a Runway's build, test and lint as plain processes, showing only failures
  worktree       list the worktree pool's slots; discard a quarantined or broken one

Run ` + "`lucy <command> --help`" + ` for a command's flags.

Full command reference: https://ar4mirez.github.io/lucy/reference/cli/
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes lucy with args and returns the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "--remote" || strings.HasPrefix(args[0], "--remote=")) {
		name, ok := strings.CutPrefix(args[0], "--remote=")
		args = args[1:]
		if !ok {
			if len(args) == 0 {
				fmt.Fprint(stderr, "error: --remote needs a name\nhelp: run `lucy remote --help`\n")
				return 2
			}
			name, args = args[0], args[1:]
		}
		if cmd := localCommand(args); cmd != "" {
			fmt.Fprintf(stderr, "error: lucy %s runs on this machine, not through --remote\nhelp: run it without --remote; --remote runs only %s\n", cmd, strings.Join(remoteCommands, ", "))
			return 2
		}
		remoteTarget = name
		defer func() { remoteTarget = "" }()
	}
	if len(args) == 0 {
		fmt.Fprint(stdout, usage)
		return 0
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	case "-v", "--version", "version":
		fmt.Fprintln(stdout, "lucy "+version)
		return 0
	case "self-update":
		return selfupdate.New(version).Run(args[1:], stdout, stderr)
	case "daemon":
		return runDaemon(args[1:], stdout, stderr)
	case "status":
		return runStatus(args[1:], stdout, stderr)
	case "events":
		return runEvents(args[1:], stdout, stderr)
	case "config":
		return runConfig(args[1:], stdout, stderr)
	case "audit":
		return runAudit(args[1:], stdout, stderr)
	case "attach":
		return runAttach(args[1:], stdout, stderr)
	case "mcp":
		return runMCP(args[1:], stdout, stderr)
	case "tui":
		return runTUI(args[1:], stdout, stderr)
	case "preflight":
		return runPreflight(args[1:], stdout, stderr)
	case "replay":
		return runReplay(args[1:], stdout, stderr)
	case "pilot-io":
		return runPilotIO(args[1:], stdout, stderr)
	case check.StagesCommand:
		return runCheckStages(args[1:], stdout, stderr)
	case gitsock.CheckoutCommand:
		return runPilotCheckout(args[1:], stdout, stderr)
	case "git-relay":
		return runGitRelay(args[1:], stdout, stderr)
	case gitsock.LimitCommand:
		return runGitLimit(args[1:], stderr)
	case "backup":
		return runBackup(args[1:], stdout, stderr)
	case "remote":
		return runRemote(args[1:], stdout, stderr)
	case "devices":
		return runDevices(args[1:], stdout, stderr)
	case "questions":
		return runQuestions(args[1:], stdout, stderr)
	case "answer":
		return runAnswer(args[1:], stdout, stderr)
	case "decisions":
		return runDecisions(args[1:], stdout, stderr)
	case "flight":
		return runFlight(args[1:], stdout, stderr)
	case "flights":
		return runFlights(args[1:], stdout, stderr)
	case "approve":
		return runApprove(args[1:], stdout, stderr)
	case "refresh":
		return runRefresh(args[1:], stdout, stderr)
	case "cancel":
		return runCancel(args[1:], stdout, stderr)
	case "respec":
		return runRespec(args[1:], stdout, stderr)
	case "merge":
		return runMerge(args[1:], stdout, stderr)
	case "runner":
		return runRunner(args[1:], stdout, stderr)
	case "sandbox":
		return runSandbox(args[1:], stdout, stderr)
	case "gateway":
		return runGateway(args[1:], stdout, stderr)
	case "vault":
		return runVault(args[1:], stdout, stderr)
	case "capability":
		return runCapability(args[1:], stdout, stderr)
	case "proof":
		return runProof(args[1:], stdout, stderr)
	case "worktree":
		return runWorktree(args[1:], stdout, stderr)
	case "bench":
		return runBench(args[1:], stdout, stderr)
	case "shadow":
		return runShadow(args[1:], stdout, stderr)
	case "handback":
		return runHandback(args[1:], stdout, stderr)
	case "takeover":
		return runTakeover(args[1:], stdout, stderr)
	case "check":
		return runCheck(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "error: unknown command or flag %q\nhelp: run `lucy --help`\n", args[0])
		return 2
	}
}

// remoteCommands are the commands lucy --remote runs: each does nothing but call the daemon's API
// and print, so it acts on the remote daemon and nothing on this machine.
var remoteCommands = []string{"status", "events", "flights", "flight", "questions", "answer", "decisions", "approve", "refresh", "cancel", "respec", "merge", "attach", "mcp",
	"tui", "devices", "bench", "shadow", "takeover", "handback", "sandbox", "capability", "worktree", "audit", "proof"}

// localCommand names the command in args when lucy --remote refuses it, and returns "" for one of
// remoteCommands.
func localCommand(args []string) string {
	if len(args) == 0 {
		return "help"
	}
	if slices.Contains(remoteCommands, args[0]) {
		return ""
	}
	return args[0]
}
