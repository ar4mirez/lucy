---
id: D16
title: "D16: Pilots for real work run only inside their org's berth container"
status: accepted
version: 1
owner: ar4mirez
requirements: [LUCY-SBX-001, LUCY-SBX-002]
decided: 2026-12-02
---

# D16: Pilots for real work run only inside their org's berth container

## Context

A Pilot on the host runs as the daemon's user ([#36](https://github.com/ar4mirez/lucy/issues/36)).
The daemon's socket admits that user only and grants it every scope. So a host Pilot can call
`runner.lease`, decide, steer and admin, and it can read lucy's event database and the daemon
user's git and SSH credentials. Until now only policy holds that back: the takeover gate (no real
repository) and one host org. It is not an OS boundary.

Two boundaries were weighed:

- **A separate uid on the host.** This needs root setup on the owner's machine: a user per org, a
  sudoers rule, and shared-group file modes on every slot. The Pilot would still see the host's
  world-readable files and network.
- **The org's berth container.** berth#216 gave berth supervised processes in an org's container,
  host Unix sockets mounted into it, signed placement tokens and pinned tools. A supervised
  process has no stdin, and berth mounts only sockets, not directories.

## Decision

Pilots for real work run only inside their org's berth container. A Pilot never holds the daemon's
API authority:

1. **The runner stays on the host,** as the daemon's user. No daemon socket, state directory,
   database or host home is ever mounted into a container.
2. **One socket mount per org,** made once: a host directory of lucy's, mounted under
   `/run/berth-mounts/`. For each run it holds that run's sockets only, which are removed when the
   run ends.
3. **The Pilot is a berth supervised process** (restart never, with a placement token). Its argv is
   a lucy shim that relays the harness's stdin, stdout and stderr over the run's I/O socket. lucy
   is pinned in the container as an org tool.
4. **Placement comes first.** The shim's first message is its berth placement token, which the
   daemon verifies against berth's published keys. No I/O or gateway traffic of the run is served
   before it.
5. **One live run per org container,** so a Pilot finds no other run's socket.
6. **The code comes from a git socket of lucy's.** It serves fetch (`upload-pack`) of the run's
   base only, and refuses every other ref and every other git service. The Pilot's push is
   received into a quarantine and becomes the run's branch only when lucy's existing push gate
   clears it, never as a raw receive into the real repository.
7. **Host placement is for local fixtures only** (tests, shadow mode, the corpus). The host-org
   rule stays as a backstop.
8. **A separate uid on the host is not built now.**

berth's latest release, v0.13.0, does not carry #216. Until a berth release that does is cut,
lucy's berth contract excerpt and the throwaway CI job pin a named berth main commit. That pin is
temporary: real use, and lucy preflight's berth pin, need a berth release carrying #216, and lucy
switches to it once it is cut.

## Consequences

- m1 gains slice 18, about 8 to 10 PRs. m1 is restated at 159-235 PRs, about 4.0-13.0B, and m0 to
  m3 at 276-421 PRs, about 6.9-23.2B (about 8.0-27.3B with supervision). Slices 12b and 13 follow
  it.
- The owner's one-time setup per org is: the socket mount, the pinned lucy tool, the org's
  container restarted (under lucy's existing confirmation of its live sessions), and berth served
  with `--allow-writes`. lucy itself never runs sudo, restarts a container on its own, or touches
  an org container in its tests.
- The acceptance test is a real probe process started exactly as a Pilot is, in a throwaway
  container. It must be refused each of these:
  - `runner.lease`, decide and admin calls over every path it can find;
  - lucy's state and database, and the host's credentials;
  - another run's or org's gateway routes, and an expired or revoked token;
  - any git service but fetch of its base: no other ref, no push past the gate, no other run's
    socket.
  It must find no lucy token, state path or host home in its environment or filesystem. A control
  run of the same probe as the daemon's user succeeds, which proves the probe works.
- Throughput per org is one live run per container until a later decision.
