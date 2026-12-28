---
id: tech-preflight
title: "lucy: preflight"
status: active
version: 13
owner: ar4mirez
requirements: [LUCY-OPS-001, LUCY-OPS-002, LUCY-SEC-007, LUCY-CRED-005]
---

# lucy: preflight

`lucy preflight` sets up and checks what lucy needs ([D8](../decisions/D8-built-in-vs-external.md)).
This page covers `lucy preflight`, which installs lucy's pinned tools (LUCY-OPS-001), and
`lucy preflight --check` (LUCY-OPS-002, LUCY-SEC-007) and `lucy preflight --repair` (LUCY-OPS-002).
The code is `internal/preflight`.

## What lucy preflight installs

lucy's manifest is embedded in the binary, each tool at an exact version; raising a pin is a pull
request. mise itself, git and a container runtime are OS prerequisites: `--check` checks them, and
`lucy preflight` never installs them.

| Tool | Pin | Installed |
|---|---|---|
| berth | 0.17.0 ([D16](../decisions/D16-pilots-in-berth-containers.md)) | always |
| Claude Code | the adapter's pin, 2.1.332 (`claude`) | always |
| Node | 26.13.1 | with `--with node`, or with an axi tool |
| gh-axi, chrome-devtools-axi, lavish-axi | 0.1.52, 0.1.46, 0.1.98 (`npm:`) | with `--with <tool>` |

It installs them through mise in lucy's own space, `mise/` in lucy's data directory: mise runs
there with its data, cache, state and config directories, its global and system config files all
inside the space, and `MISE_CEILING_PATHS` set to the space, so it reads no config of yours and
looks for none above the space. It writes lucy's own `mise/config/config.toml` with the pins, and
links each tool's programs into `bin/` in lucy's data directory (both 0700). It never changes your
mise config, your shell files or your `PATH`, and it never runs sudo. A link in `bin/` is replaced
only when it is lucy's own link; anything else there is refused, never removed. lucy's own launches
use that link: `lucy runner --harness claude-code` with no command runs `bin/claude` when lucy's
link is there, else `claude` on `PATH`, and checks that same program's version.

It plans first: each tool, its pin, and `install`, `link` (lucy's space has that version but a
program of it in `bin/` is missing or is not lucy's link to that version's program) or `present`.
It installs and relinks only after a yes on a terminal, or with `--yes`; otherwise it changes
nothing, and with every tool present it says there is nothing to install. Tools are
installed one at a time, in manifest order, and each outcome is appended to `preflight.log` (0600)
in lucy's state directory; the first failure stops the run, with mise's reason.

## What --check reads

It only reads. It never runs sudo, never installs or changes anything, and never starts, stops or
changes a container; it reads org containers only through berth's API ([below](#containers)). A
container runtime is found by its binary on `PATH`, and berth's
pin is read from what mise lists in lucy's space, with a 10-second timeout (pinned there, with `bin/berth`
lucy's link to that version's program, the same rule the plan uses, passes; pinned but not so
linked, or a berth only on `PATH`, is a warning); neither is run.
Programs are looked for as lucy launches them: lucy's link in `bin/` first, then on `PATH`. Each check is **pass**, **warn**, **fail** or **unknown**, with what to do;
**unknown** means it could not be checked without root or a running daemon, and its fix names the
command to run by hand. `lucy preflight --check` exits 1 when any check fails; `--json` prints the
results as JSON.

| Area | Checks |
|---|---|
| inventory | git (2.38 or newer), mise (2024.12 or newer), a container runtime (docker, podman or Apple's container), berth, Claude Code at exactly the version lucy runs, and the optional tools (herdr, tmux, tailscale, node), as TECH.md section 7 lists them |
| invariants | lucy's data, state, runtime, vault and backups directories, its mise space and its bin directory (0700 or tighter) and its database and socket (0600 or tighter), each owned by you and not a symlink; the config directory, which holds settings only, is a warning (`chmod 700 <dir>`) when open to group or others; `remotes/` inside it is 0700 and each `remotes/*.json` 0600 and yours, or a fail, because they hold credentials; config.toml's `[remote] listen` (loopback or tailnet only); the audit chain, through the daemon |
| incidents | the daemon answering on its socket; the daemon's lock; no flight with two live runs; no lease a minute past its expiry; a backup under 26 hours old |
| containers | no token or credential in any org container lucy holds a Sandbox binding for ([below](#containers), LUCY-CRED-005) |
| egress | berth's support for held narrowings, any hold in place and whether the firewall is off, per org container ([below](#egress)) |
| host | disk encryption (a LUKS device under `/` and `/home`; FileVault on macOS), a firewall (ufw, firewalld or nftables active; the application firewall on macOS), snapshots of `/home` (btrfs or ZFS with snapper or timeshift; a Time Machine destination on macOS), and automatic OS updates (unattended-upgrades or dnf-automatic, a warning when apt's are off; macOS's scheduled checks) |

**The socket and the lock.** A socket on which the dial is refused (nothing listens) is a stale
socket, a fail. Any other `status.get` error, such as a timeout from a busy daemon or a refused
call, is unknown, with the error. `--check` never takes the daemon's lock (`lucy.lock` in the
runtime directory), not even briefly. The runtime directory and the lock are the ones beside the
socket checked, so `--socket <path>` checks that daemon's, as `lucy daemon --socket` keeps them. On
Linux it reads `/proc/locks` for a flock on the lock file's inode and checks that the holder's
`/proc/<pid>` exists: held while the daemon answers is a pass; held while nothing listens on the
socket (the dial is refused) is a fail (stop that process, then start `lucy daemon`); held while
`status.get` timed out or was refused for another reason is unknown, with the error; not held and
no daemon is unknown (not running); `/proc/locks` unreadable is unknown with the command to run. On
btrfs the lock file's device may not match the one `/proc/locks` prints, so the lock is not found
and the check reports unknown, never a wrong fail. On macOS it is a pass when the daemon answers
and otherwise unknown, with `lsof <lockfile>` to run by hand. With more runs than `--check` pages
through, the run checks are unknown, not pass.

The host baseline (LUCY-SEC-007, checklist 4.7) is advice: a baseline not met is a warning, never a
fail, because lucy still runs; it is the machine that is weaker. Probes run with no shell, a
scrubbed environment (`PATH`, `HOME`, `LANG=C`, `LC_ALL=C`) and a 10-second timeout; their standard
output is read, with standard error added only when a probe fails (mise shims warn on stderr).

## Containers

`--check` reads the Sandbox bindings the daemon would open from lucy's resources directory
(`--resources <dir>` names another, as for the daemon) and asks each org's berth what its running
container holds: `GET /v1/orgs/{org}/inspect` (berth 0.15.0 or newer) and the org's socket mounts.
Both only read, nothing runs in the container, and no value leaves berth. There is one result per
org, `containers/<org>`. A finding names the variable or mount and its kind, never a value.

It **fails** on any of these, with no allowlist, berth's own mounts included. The one exemption is the
variable `BERTH_CREDENTIALS`, berth's own credential-mode setting (0.16.0; its value is `mediated` or
`stored`): its exact name is not a credential-like name. berth's inspect gives names and value kinds,
never values, so the value is not checked; the variable still fails on a secret value kind or a
gateway-binding name, and no other name, nor another spelling of this one, is exempt:

- a variable whose value berth recognises as a secret (any kind but `none`);
- a variable named like a credential (`TOKEN`, `KEY`, `SECRET`, `PASSWORD`, `AUTH`, `COOKIE`, `PAT`,
  `DSN` and the like, as a part of the name or its ending), or like a vault entry the org's gateway
  binding names;
- a mount berth flags `credentials` (every berth org has some: the Claude login and the secrets
  folders among them), `daemon-socket` (a container engine's) or `host-root`;
- a socket mount whose directory holds lucy's daemon socket, database, data, state or config
  directory, or is in its vault, remote credentials or backups.

With no finding it is **unknown**, never a pass, when anything was not seen: the container is
stopped or could not be inspected, a source of variables or a value or a mount is unknown to berth,
a socket mount is not one berth lists, the gateway binding was refused, or berth is older or does not
answer. No Sandbox binding, or a refused resource, is unknown too. Unknown does not make `--check`
exit 1, so only a `containers/<org>` **pass** shows a container clean.

A pass covers what berth inspects and no more. berth reads no file contents, so a token written in a
repository, a login file outside the flagged mounts or a shell profile is not seen, nor a variable a
program set after it started. A value berth does not recognise, in a variable with an ordinary name,
is not seen either. `--repair` does not check containers.

A new berth org fails on two kinds of thing. Its token variables (`GH_TOKEN`,
`CLAUDE_CODE_OAUTH_TOKEN`, empty or not) go away: empty their values, then `berth env migrate <org>`
drops the empty lines and `berth restart <org>` applies it. A lucy workspace needs neither, since
its model and forge calls go through the org's [gateway](gateway.md). Its credential mounts (the
Claude login, `~/.config`, the SSH and `sshd` folders, `/config`) stay while its credentials are
stored. berth 0.16.0 leaves them out, with every credential variable, for an org with mediated
credentials: `berth org credentials <org> mediated`, then `berth restart <org>`.

## Egress

`egress/<org>` reads the state berth reports from `GET /v1/orgs/{org}/egress`. It warns when
the server or image lacks held narrowing support, or berth reports a held narrowing. It also
warns when the firewall is off, which leaves the container's outbound network unrestricted
(`berth fw on <org>` turns it on), and names any state lucy does not know. A warning
with a holder names its set and says when enforcement could not be confirmed. A hold still
enforced while the firewall is off is reported as held, not as unrestricted. A hold can outlast
its runner and stay configured while the org is down. Preflight makes no changes to it.
[Egress recovery](egress.md#the-runs-network)

## Managed checkouts

For each Runway with a `spec.repository` in an org bound to a container, one result,
`checkouts/<org>/<runway>`, says whether the container will leave that Runway's checkouts be under
berth's repo policy ([sandbox-pilots](sandbox-pilots.md)). It only reads: `GET /v1`, and the org's
repositories, managed checkouts and mounts.

- **fail:** berth is older than 0.17.0; the repository is not registered for the org (the fix is
  the exact `berth repo add <org> github.com/<owner>/<name> --no-clone`); or the entry is of another
  repository, inactive, or names a socket directory in none of the org's socket mounts.
- **warn:** there is no entry yet. `lucy runner` registers it before the Runway's next run with a
  checkout.
- **unknown:** berth did not answer, or reports no release version.
- **pass:** the entry is there and valid. It shows the relay, which is not checked inside the
  container.

## What --repair repairs

`lucy preflight --repair` repairs only what lucy owns, and nothing else:

- **Modes:** each of lucy's own directories and files that `--check` looks at (the data, state,
  runtime, vault, backups, remotes, tools, bin and config directories, the database, the socket,
  and each `remotes/*.json`) loses its group and other bits: a directory keeps its owner's bits up
  to 0700, a file up to 0600. Only a path that is yours, not a symlink and of the right kind; it
  checks again just before the chmod, and never changes `/` or your home directory. With
  `--socket <path>`, the socket's directory is one you named, not necessarily lucy's, so its mode
  is not repaired: it stays in the left list with a plain `chmod 0700 <dir>`, and a stale socket
  in it is left too until the directory is private.
- **A stale socket:** when the dial to the socket is refused (nothing listens) and the path is a
  socket directly in lucy's runtime directory, it is removed the way a starting daemon removes one:
  holding the runtime directory's lock, so a live daemon's socket is never removed (`ErrAlreadyRunning`).
  Only when that directory is private (yours, 0700), or --repair makes it so first; otherwise the
  socket is left, with a fix that says to make the directory private.
  A daemon that is slow or refuses for another reason is not stale, and its socket is left.
- **Pinned tools:** the install plan's `install` and `link` steps for the required tools and the
  optional ones lucy's space already has, as `lucy preflight` makes them.

Everything else is listed as left to you, with its fix: a path that is not yours or is a symlink,
the OS prerequisites, the audit chain, duplicate runs, expired leases, backups and the host
baseline. It shows its plan first and repairs only after a yes on a terminal, or with `--yes`;
each repair is appended to `preflight.log`, and the first failure stops it. It then checks again,
prints the summary, and exits 1 when any check still fails.
