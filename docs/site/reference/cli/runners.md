---
id: site-cli-runners
title: Runners and worktrees
status: active
version: 6
owner: ar4mirez
requirements: []
generated: true
---

# Runners and worktrees

Usage captured from lucy {{ lucy_release }}. See the [release limits](../../limitations.md) before
using these commands.

## lucy runner

```text
Usage:
  lucy runner --org <org> [--socket <path>] [--id <name>] [--root <dir>]
              [--placement host|container] [--ttl <seconds>] [--gateway-dir <dir>]
              [--recorder-dir <dir>] -- <command> [<args>...]
  lucy runner --org <org> --placement container --harness claude-code --runs-dir <dir>
              [--resources <dir>] [--berth-socket <path>] [--mount-dir <dir>]
              [--container-work <dir>] [flags as above]
              [-- <harness program in the container> [<args>...]]
  lucy runner [flags as above] --harness claude-code [-- <harness program> [<args>...]]
  lucy runner host-org [--socket <path>] <org>
  lucy runner drain [--org <org>] [--id <name>] [--no-wait]

Runs a runner in the foreground: it leases runs from the daemon over the runner protocol,
runs <command> once per leased run, streams each line of its output into the daemon's event
log, renews the lease at a third of its life and reports the outcome (exit status 0 is done;
a line "lucy:pr=<n>" is ignored and noted because only lucy's push gate delivers work).
Every runner requires --org. A host runner (the default placement) leases that org's local
fixture runs, including validation, as well as runs that have no repository. The daemon serves
one host org because runs on the host share one user ID and can reach each other's sockets.
The first host lease sets the org. A runner for any other org is refused (host_org) and exits.
Use lucy runner host-org <org> to change the host org when no host runs are live.
With --placement container the runner stays on the host and runs each run's Pilot in its
org's berth container: lucy pilot-io there as a supervised process, started through berth's API
with a placement token the daemon verifies (runner.placed) before anything else. The runner opens
berth from the org's Sandbox binding, in the resources the daemon loads (--resources, the default
resources directory when empty); --berth-socket names berth's socket instead, as an explicit
override, and the daemon still verifies placement against the org's binding.
The run's I/O, git and gateway sockets are made in --runs-dir, a host directory the owner mounted
into the org's container at --mount-dir (/run/berth-mounts/lucy by default), and served only to
peers in the Pilot's own mount namespace, the org's container. That keeps out other host
processes that connect by accident or naively; a deliberate process of the daemon's own uid is not
stopped by it, and is inside the trust boundary already. The Pilot works in a checkout under --container-work (/workspace by default) in the
container. The harness there reaches its model only over the run's gateway socket, through the org's
gateway route named models, so the container needs no model key or login.
The Pilot there gets the run's LUCY_RUN_* variables (below) over the run's I/O socket, not from
berth, so a mediated org's berth never reads a flight's name or goal as a credential. The runner
itself refuses a run whose goal or names have the shape of a token or private key.
lucy is pinned in the container as an org tool, and the harness program there is claude
unless one follows --. It needs --harness and Linux, where a socket peer's mount namespace can be
read; elsewhere it refuses to start. --id defaults to a name built from the org, host name and
process ID. On the host, each run gets a fresh scratch directory under --root
($XDG_DATA_HOME/lucy/runner/<org> by default) as its TMPDIR. A run with a local repository works
in its leased checkout once it is ready. A run without a repository works in its scratch
directory. HOME is the org's home/ under --root (0700 and shared by the org's runs).
The environment contains only PATH, HOME, TMPDIR and
LUCY_RUN, LUCY_RUN_ORG, LUCY_RUN_PROJECT, LUCY_RUN_FLIGHT, LUCY_RUN_GENERATION, LUCY_RUN_GOAL
and LUCY_RUN_BASE. lucy removes the scratch directory when the command exits and keeps the org's
home. A --root is bound to the org of the first runner that uses it (.org in it), and a runner
for another org refuses it. A lease not renewed within --ttl (60 s by default) expires: the run
is lost and the daemon refuses anything sent under its fence afterwards.

SIGTERM drains the runner: it leases nothing more, lets each run it holds carry on to its end
and then exits 0, so a planned restart or upgrade loses no work. lucy runner drain sends that
SIGTERM to every live runner on this machine (only those of --org, or only --id) and waits until
each has exited (--no-wait returns at once); runners register in runners/ in lucy's runtime
directory while they run. Ctrl-C, a second SIGTERM or a closed terminal (SIGHUP) stops the
runner now: it stops its runs and reports them lost, and the Tower replaces each once; a runner
that crashes loses its runs the same way when their leases expire. A runner started under nohup
keeps ignoring SIGHUP and outlives its terminal.

Each leased run carries a capability token for its org's credential gateway. The runner keeps it
in memory and opens the run its own gateway socket, .lucy-gateway.sock in the run's directory and
named in LUCY_RUN_GATEWAY, which forwards to the org's gateway socket in --gateway-dir (gateway/
in lucy's runtime directory by default, where lucy gateway listens) with the token added and any
the run sent dropped. The runner never puts the token itself in the run's environment or files. A Unix socket
path is at most 107 bytes on Linux and 103 on macOS, so the runner refuses to start under a
--root too long for a run's socket, once symlinks in it are resolved, and names the longest it
can take.

Each run has a flight recorder: every line its program writes, its harness's protocol included,
redacted, in recorder/<org>/<run>.jsonl in lucy's state directory (--recorder-dir to choose
another), 0600, at most 16 MiB a run, kept 14 days and never in a backup. lucy replay shows it.

With --harness claude-code the runner drives Claude Code (lucy's bin/claude link when there is
one, else `claude` on PATH, unless a program follows --) over its stream-json protocol
instead of streaming lines: the harness must report version
2.1.332, the one this lucy supports, or the run fails without starting. Each session gets no
MCP servers, no settings file but lucy's own (so neither the user's nor a repository's committed
.claude settings apply: nothing is pre-allowed, no settings file can add a hook, and skills and
slash commands are off) and no saved transcript. Each lifecycle hook the session fires is recorded
as a hook event and never acted on. lucy reads the run directory's CLAUDE.md (or AGENTS.md) and the files it
imports with @path inside that directory, one level deep and size-capped, and appends them to the
system prompt as repository text, which grants no permission. Only the owner answers a Pilot's
questions through lucy.

The daemon checks and records permission requests for file tools, shell commands and web tools.
In a ready host fixture checkout, the runner can stage one literal file at a time or commit
with a literal message after policy approval. General shell commands, web fetches and web
searches are refused. Every other permission prompt is refused.
```

## lucy runner host-org

Shows the same help as [`lucy runner`](#lucy-runner).

## lucy runner drain

Shows the same help as [`lucy runner`](#lucy-runner).

## lucy sandbox

```text
Usage:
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
```

## lucy sandbox held

Shows the same help as [`lucy sandbox`](#lucy-sandbox).

## lucy sandbox confirm

Shows the same help as [`lucy sandbox`](#lucy-sandbox).

## lucy worktree

```text
Usage:
  lucy worktree ls [--socket <path>] [--org <org>]
  lucy worktree discard [--socket <path>] <org>/<repo>/<slot> --confirm <org>/<repo>/<slot>

The worktree pool holds each repository's slots: the checkouts runs work in. A run's slot is
given back when its work has landed (pushed to the remote, merged, or nothing beyond its base);
otherwise it is quarantined, its work kept, and the pool grows a new slot for the next run.

  ls       lists every slot (of --org only): its state, the run that holds or last held it, its
           branch, and why it is held when quarantined (uncommitted changes, commits on no remote
           ref, or its work could not be checked) or broken.
  discard  removes a quarantined or broken slot's directory, recorded first. --confirm repeats
           the slot exactly. Its branch stays in the repository's clone, so its commits are
           recoverable until git gc; work never committed is lost. A free or leased slot is
           refused.
```

## lucy worktree ls

Shows the same help as [`lucy worktree`](#lucy-worktree).

## lucy worktree discard

Shows the same help as [`lucy worktree`](#lucy-worktree).
