---
id: security-pilot-isolation-proof
title: What CI's pilot-isolation job proves
status: active
version: 7
owner: ar4mirez
requirements: [LUCY-SBX-001]
---

# What CI's pilot-isolation job proves

The proof behind [Pilot isolation](../../SECURITY.md#pilot-isolation).

CI's `pilot-isolation` job (`TestPilotIsolation`, Linux) starts probes through the runner's
production path in throwaway berth 0.18.0 containers, with fixture data and credentials only, under
berth's default `REPO_POLICY=enforce`. A folder nothing registers is quarantined by berth's sweep
while a Pilot's checkout and the running check's directory, registered by the runner, stay: the
checks pass their work there after the sweep, the Pilot's checkout still pushes through the relay,
and berth's Claude hook allows a command there and refuses one naming the unregistered folder.
`lucy preflight --check` passes each org's managed checkout. The
Pilot's org has mediated credentials; its flight has a long name and its goal names `$VAR/path`,
which reach it over the run's socket, and `lucy preflight --check` passes its container. A
control run as the daemon's user gets `runner.lease` answered. From the container, `runner.lease`,
`decisions.list`, `flights.approve` and `config.reload` fail over the daemon's socket path, an
unauthenticated remote call and the run's gateway. The probe cannot read the database, the state
directory, the host home or the planted git and SSH credentials, or reach the daemon's, berth's,
another run's or unrelated Unix sockets. Another org's route, an unlisted route, a write its own route allows (its capability is read-only)
and a revoked capability are refused, as are gateway requests from the host's namespace. Its environment and
files hold no capability or host path. The git socket refuses another ref, a commit by id and a
push to the default branch; the push lands in quarantine, the push gate holds it for failing
checks and the remote's refs do not move. A check stage that dials the daemon's socket or reads
the host home fails, for a Pilot's commit and for a bot's head. The job does not try a container
escape, a deliberate process of the daemon's uid, or an expired capability.

The test requires both the server and image to support held egress. The two Runways declare
distinct sets, `registry.npmjs.org` and `github.com`. A shell in each placed Pilot reaches the
host in its set and gets a proxy CONNECT 403 for the other host, which the test first reaches
under the default allowlist. With both runs live, berth reports separate applied holds and the
peer container's HTTPS controls are repeated. The
Pilot and bot checks each fetch `is-number@7.0.0` under the registry hold with fresh caches.
When each Pilot exits, berth reports no hold for that org and its formerly excluded host is
reachable again. Contract tests cover older berth servers and images.
[Egress](../tech/egress.md)

`TestSandboxLifecycleLive` runs in the same job on its own throwaway berth, socket and org
([runbook](../runbooks/sandbox-live.md)). It inspects the running container as `lucy preflight --check` does, which
fails on berth's credential mounts. Through the daemon's API it starts, restarts and stops
the org's container on a real berth, sees the daemon's idle stop stop a container lucy started,
and sees it leave alone one restarted outside lucy.
