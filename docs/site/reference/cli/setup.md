---
id: site-cli-setup
title: Installation and daemon
status: active
version: 5
owner: ar4mirez
requirements: []
generated: true
---

# Installation and daemon

Usage captured from lucy {{ lucy_release }}. See the [release limits](../../limitations.md) before
using these commands.

## lucy version

`--help` prints the version banner.

```text
lucy {{ lucy_release }}
```

## lucy self-update

```text
Usage:
  lucy self-update               update lucy to the latest release through mise
  lucy self-update --to <ver>    install release <ver> instead (roll back or pin)
  lucy self-update --check       report whether a newer release exists; change nothing

lucy must have been installed by mise: mise use -g github:ar4mirez/lucy@latest
mise verifies the release's GitHub attestation before it installs it; lucy needs mise 2026.10.19 or newer.
```

## lucy preflight

```text
Usage:
  lucy preflight [--with <tool,...>] [--yes]
  lucy preflight --check [--json] [--socket <path>] [--resources <dir>]
  lucy preflight --repair [--yes] [--socket <path>]

lucy preflight installs the tools lucy runs (LUCY-OPS-001) from its embedded, pinned manifest,
through mise, in lucy's own space: mise's data, config, cache and state under lucy's data directory,
with each program linked into lucy's bin directory there. It never changes your mise config, your
shell files or your PATH, never runs sudo, and never installs mise, git or a container runtime
(lucy preflight --check checks those).

It shows its plan first: each tool, its pinned version, and whether lucy's space has it (install)
and links it in lucy's bin directory (link). It installs and links only after you say yes on a
terminal, or with --yes; without either it changes nothing. Each install
is recorded in preflight.log in lucy's state directory.

  --with <tool,...>   also install these optional tools (node, gh-axi, chrome-devtools-axi,
                      lavish-axi); an axi tool brings node with it
  --yes               install without asking

lucy preflight --check checks what lucy needs and how this machine is set up (LUCY-OPS-002, LUCY-SEC-007), reading only:
it never runs sudo, installs or changes anything, and never starts, stops or changes a container
(tools are checked by their binaries; containers are inspected through berth's read-only API).

  inventory    git, mise, a container runtime, berth, Claude Code at the version lucy runs, and the
               optional tools (herdr, tmux, tailscale, node)
  invariants   lucy's own directories and files closed to group and others and owned by you, the
               remote transport's addresses, and the audit chain
  incidents    the daemon answering (or a stale socket), the daemon's lock, no flight with two
               live runs, no lease past its expiry, and a recent backup
  containers   no token or credential in any org container lucy holds a Sandbox binding for
               (LUCY-CRED-005): variables by name and value kind, and mounts. No value is read.
               A container that is stopped, or anything berth could not see, is unknown.
  checkouts    one check per Runway with a repository in an org bound to a container: berth 0.17.0
               or newer serves it, the repository is registered for the org, and the managed
               checkout lucy runner registers for the Runway is there and valid
  host         disk encryption, a firewall, snapshots of /home, automatic OS updates

Each check is pass, warn, fail or unknown, with what to do. unknown means it could not be checked
without root or a running daemon; the fix names the command to run by hand. lucy preflight --check
exits 1 when any check fails. unknown is not a pass: a container is shown clean only by pass.

  --resources <dir>   the resources the daemon loads, when not lucy's default directory

lucy preflight --repair repairs only what lucy owns: the modes of lucy's own directories and files
(taking away group and other bits, on paths that are yours and not symlinks), a stale socket (removed
while holding the daemon's lock, only when no daemon answers on it), and the pinned tools in lucy's
space (installed or relinked). It shows its plan first, with what it leaves to you, and repairs only
after a yes on a terminal, or with --yes; each repair is recorded in preflight.log. It then checks
again and exits 1 when any check still fails.
```

## lucy daemon

```text
Usage:
  lucy daemon [--socket <path>] [--db <path>] [--resources <dir>] [--dispatch] [--supervise]   run the daemon in the foreground
  lucy daemon stop [--socket <path>]                                                           ask the running daemon to stop

By default, the daemon serves lucy's API on a Unix socket ($XDG_RUNTIME_DIR/lucy/lucy.sock,
0600 in a 0700 directory, refusing other users). It opens the event store at
$XDG_DATA_HOME/lucy/lucy.db unless --db names another file. At start it loads the spec
resources in $XDG_CONFIG_HOME/lucy/resources (or --resources) the way `lucy config validate`
does and records their status in the event store; refused resources are recorded, not
admitted. Stop it with Ctrl-C, SIGTERM or `lucy daemon stop`.

The daemon hosts the Tower and steps the flights in its log, but dispatches a Ready Flight only
when started with --dispatch. Without it, a Ready Flight that nothing flies shows Dispatched
False / DispatchDisabled, and a flight the Tower is already flying from its log shows InFlight.
When a Flight's Runway names a repository, --dispatch accepts a local fixture under lucy's data
directory or the system temp directory, as before. A real repository passes only through the
takeover gate (D17): the Flight's spec.class must be held for that Runway in `lucy takeover ls`,
at the remote recorded when it was taken, and the gate is read again at checkout, push, proof
and merge. At each dispatch of a held class the daemon re-checks its shadow and bench evidence
and suspends the class when it regresses. Only a local fixture runs on the host runner.

An org whose Airspace opts in with spec.supervisor gets lucy's built-in safety rules and its own
rules (spec.supervisor.rules) with no flag: they call nothing and spend nothing. --supervise arms
its models too, when it names them (its gateway route for model calls, a small and a large model,
and a daily token budget); off by default, and both are needed. It only suggests answers to a Pilot's questions, shown in
`lucy questions`; only you answer them. Its model calls go through the org's credential gateway
at $XDG_RUNTIME_DIR/lucy/gateway/<org>.sock. For example, start the gateway with
`lucy gateway --org example-org`. The gateway holds the key. A spent daily budget, a refused
call or an error leaves the question to you.
`lucy status` shows each org's tokens today against its budget.
```

## lucy daemon stop

Shows the same help as [`lucy daemon`](#lucy-daemon).

## lucy status

```text
Usage:
  lucy status [--socket <path>]

Shows the running daemon's version, API version, uptime and event log head, through the
daemon's API, and how lucy refers to you (the [you] section of config.toml). Exits 1 when no
daemon is running, 2 when config.toml is invalid.
```

## lucy events

```text
Usage:
  lucy events [--run <org>/<run>] [--after <seq>] [--limit <n>] [--socket <path>]

Lists events from the daemon's log with a sequence number greater than --after (default 0),
oldest first, at most --limit (default 100, at most 500). With --run, only that run's events, for
example lucy events --run 'example-org/example-flight#2'. Each event shows its kind and text
(a failing check stage and the end of its output, a note, the agent's output), escaped as untrusted.
```

## lucy config

```text
Usage:
  lucy config validate [<dir>]        validate the spec resources in a directory
  lucy config status [--socket <path>] show the resources the running daemon loaded, with status,
                                       and the documents it refused that name no resource
  lucy config reload [--socket <path>] make the running daemon load its config again, without a
                                       restart (as SIGHUP does)

validate reads every .yaml, .yml and .json file under <dir> ($XDG_CONFIG_HOME/lucy/resources
by default) the way the daemon does: each document must be an ai-sdlc.io/v1alpha1 or
lucy/v1alpha1 resource with metadata.namespace (its airspace), valid against its schema, and
without status, which lucy keeps in its database. It prints each resource's Valid condition and
every schema violation. It needs no daemon and changes no file. Exits 0 when every resource is
valid, 1 when any is refused, 2 when the directory cannot be read.

reload re-runs admission on the running daemon. A config with no refused resource replaces the
one it runs on: Ready Flights are dispatched (when it dispatches) and flights in flight move to a
stricter posture their config now asks for; a promotion applies only to later dispatches. A
config with refused resources is not applied: the daemon keeps its last good config, but still
tightens, and moves to owner every flight in flight whose Runway or AutonomyPolicy became
invalid or vanished. A config directory that cannot be read, or no longer exists, fails the
reload: the daemon keeps its last good config whole and changes no flight. Exits 0 when applied,
1 when refused (it lists why) or failed (it says why); config status shows the last reload that
was not applied.
```

## lucy config validate

Shows the same help as [`lucy config`](#lucy-config).

## lucy config status

Shows the same help as [`lucy config`](#lucy-config).

## lucy config reload

Shows the same help as [`lucy config`](#lucy-config).

## lucy backup

```text
Usage:
  lucy backup [--socket <path>]              take a backup now
  lucy backup ls [--socket <path>]           list the backups lucy keeps
  lucy backup --to <dir> [--socket <path>]   copy the newest backup to <dir>

lucy backs its database up once a day on its own (LUCY-OPS-003): a consistent copy taken while it
runs, into backups/ in lucy's state directory (0600 files in a 0700 directory), verified (SQLite's
integrity check and the audit chain, on the copy) and recorded. It keeps the newest 7.

--to copies the newest backup off the machine, to a directory you name: an existing directory that
only you can write, outside lucy's own directories, such as a mounted disk or share. The copy is a
new 0600 file, checked against the backup and verified there, and recorded. Paths only: lucy sends
nothing over a network.

A backup holds no credential: the vault, its keys and its passphrase are kept apart and are never in
it. Back the vault up separately (docs/runbooks/backup.md); it stays useless without its passphrase.
```

## lucy backup ls

Shows the same help as [`lucy backup`](#lucy-backup).
