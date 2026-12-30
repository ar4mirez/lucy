---
id: D16
title: "D16: Pilots for real work run only inside their org's berth container"
status: accepted
version: 10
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

lucy pins berth v0.18.0 for preflight and the contract excerpt. The pin was raised from v0.17.0
for [held egress](../tech/egress.md) with the matching container image, from v0.16.0 for managed
checkouts, which let a container run's checkouts stand under berth's default
`REPO_POLICY=enforce` ([#224](https://github.com/ar4mirez/lucy/issues/224)), from v0.15.0 for
mediated credentials, under which the runner sends a run's variables over its I/O socket
([sandbox-pilots](../tech/sandbox-pilots.md)), and from v0.14.0 for
the container inspect operation (LUCY-CRED-005); v0.14.0 introduced the Sandbox API operations of
berth#216. The throwaway acceptance job (CI's
`pilot-isolation`) pins the same release.

## Consequences

- m1 gains slice 18. It was first sized at 8 to 10 PRs. It is restated at about 12 (11 to 13), 0.25-0.65B,
  for lucy check of a container run in the org's container and placement split in two: the daemon
  verifying each process's token (`runner.placed`), and the run's gateway socket with its peer
  check. m1 is restated at 162-238 PRs, about 4.1-13.1B, and m0 to m3 at 279-424 PRs, about
  7.0-23.3B (about 8.1-27.4B with supervision). Slices 12b and 13 follow it.
- **Placement is proven per process, by the daemon.** A runner placed in a container stays on the
  host and proves nothing at its lease: the lease-time placement proof, built when a runner was
  expected inside the container, is gone. Because a lease proves nothing, it hands out nothing
  sensitive: the run's goal and worktree slot come with the proof, as its capability does, and
  the runner starts a probe process in the container to get them before it starts the Pilot. Each of a run's processes in the org's container (the
  Pilot, and each check process) proves its placement with `runner.placed`. The daemon verifies
  the token with the org's own Sandbox binding and records `run.placed`. A container run's
  gateway capability is issued only once its Pilot is placed, so the org's gateway has no token of
  an unplaced container run to accept.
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
