---
id: site-cli-index
title: CLI reference
status: active
version: 5
owner: ar4mirez
requirements: []
generated: true
---

# CLI reference

Usage captured from lucy {{ lucy_release }}. See the [release limits](../../limitations.md) before
using these commands.

## Commands by topic

- [Installation and daemon](setup.md)
- [Flights and decisions](flights.md)
- [Runners and worktrees](runners.md)
- [Gateway, vault and audit](security.md)
- [Sessions and remote devices](clients.md)
- [Checks, bench and shadow](validation.md)
- [Container runtime helpers](runtime.md)

## Global help

See the topic pages for each command's flags and subcommands.

```text
lucy: a headless supervisor for autonomous coding agents.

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
  lucy approve <flight>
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

Run `lucy <command> --help` for a command's flags.

Full command reference: https://ar4mirez.github.io/lucy/reference/cli/
```

## lucy help

Shows the same output as [`lucy --help`](#global-help).
