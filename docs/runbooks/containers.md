---
id: runbook-containers
title: Start, restart and stop an org's container
status: active
version: 4
owner: ar4mirez
requirements: [LUCY-SBX-001, LUCY-SBX-003]
---

# Start, restart and stop an org's container

Use this runbook to change an org's berth container through lucy, or to see why lucy stopped one.
The daemon acts only on an org whose Sandbox binding it opened, and every change goes through its
policy engine ([sandbox](../tech/sandbox.md)): nothing reaches berth without a recorded clearance.

## Before you start

- The org has an `AdapterBinding` with `interface: Sandbox`, `type: berth`, `version: 1.0.0` and
  `config: {socket: <berth's socket>}`, one per org. `lucy config status` shows it admitted. The
  daemon logs a binding that does not open ("Sandbox binding not used") when it reads the config.
- berth serves its API with writes allowed (`berth serve`, not `--read-only`). Restart-class
  operations also need the caller to be allowed to restart orgs, as berth's `GET /v1` reports.
- Your user is the daemon's. `lucy sandbox` needs the admin scope, which no paired device holds.

## Steps

1. Ask for the operation: `lucy sandbox up acme`, `lucy sandbox restart acme` or
   `lucy sandbox down acme`. `up` starts the org, `restart` recreates the running container to
   apply pending changes (mounts, tool pins), and `down` stops the org and removes its container.
2. With no session live in the container, the daemon runs it and prints `acted:`.
3. With sessions live, it prints `holding:`, the sessions and the decision, runs nothing and exits 1.
   Read the sessions, then confirm stopping exactly those: `lucy sandbox confirm acme restart 41`.
   Ask again; it runs once, on that confirmation.
4. If a session started or ended since you confirmed, the confirmation lapsed and the request
   prints `denied:` or holds again. Run `lucy sandbox held` and confirm the decision it shows.
5. `failed:` means berth failed after the clearance. The decision stands and nothing changed
   that lucy can tell; fix what the reason says and ask again.

## Let container runs' checkouts stand

berth's default `REPO_POLICY=enforce` quarantines any workspace folder it does not know. lucy
registers its runs' folders itself ([sandbox-pilots](../tech/sandbox-pilots.md)); leave the policy
as it is. Once for each org:

1. Serve berth 0.17.0 or newer: run `lucy preflight`, restart `berth serve` with that berth, then
   recreate the container (`lucy sandbox restart <org>`).
2. Register each Runway's repository: `berth repo add <org> github.com/<owner>/<name> --no-clone`.
   lucy never registers a repository for you.
3. Upgrade the `lucy` in the container to the runner's version.
4. Run `lucy preflight --check`. A `checkouts/<org>/<runway>` result warns until the Runway's first
   run with a checkout, which registers it, and passes after. `berth repo checkouts <org>` lists
   the entries.

A run that fails with `would quarantine the checkouts` names what is missing.

## Enable held egress

Run `lucy preflight` to install berth 0.18.0. Restart `berth serve` with that binary. Keep
`BERTH_PUBLISHED_IMAGE=none` in the server's environment and keep the org's `CLAUDE_CODE_VERSION`
at the version lucy accepts, as described in [the container setup guide](../site/how-to/containers.md).
When an org has no active work, recreate it with the new image using `lucy sandbox restart <org>`. Check for
server or image warnings with `lucy preflight --check`. Until both support held egress, a runner
uses the existing org firewall or refuses the run under `--require-egress`.

The new image closes the host bridge and refuses DNS lookups outside the allowlist. Session
tools must use berth's `HTTPS_PROXY` for allowed HTTPS hosts. Review any tools that depend on
bridge services or direct network access before recreating an org.
[Berth upgrade notes](https://github.com/ar4mirez/berth/releases/tag/v0.18.0)

## What lucy does by itself

Every minute the daemon asks each org it holds a binding for whether its container has had no work
for 30 minutes, and stops it with a `down` the policy engine decides as the daemon's. It stops only
a container lucy started. That means lucy's own latest successful `up` (or `down`) of it was an `up`, and
berth reports a start no later than the end of lucy's latest `up` or `restart`. A container you or
someone else started or restarted by hand is left alone, as is one whose start berth does not
report, and one with a run queued or live. A stop that holds for your confirmation (a session
started since) waits in `lucy sandbox held` like any other.

## Check

- `lucy sandbox held` is empty, and `lucy events` shows `sandbox.requested` then `sandbox.acted` on
  `sandbox/acme`; a `restart` or `down` shows `container.held` then `container.released` on
  `container/acme`.
- The container is as berth reports it (`GET /v1/orgs/acme`). A daemon restart changes none of this: the held
  list, confirmations and which containers lucy started come from the log.

The opt-in test of these operations on a real berth is in [sandbox-live](sandbox-live.md).
