---
id: tech-takeover
title: The takeover record
status: active
version: 2
owner: ar4mirez
requirements: [LUCY-RUN-012]
---

# The takeover record

lucy takes over one ship task class of an org at a time, on evidence the daemon checks itself, and
only on the owner's word ([D17](../decisions/D17-takeover-by-task-class.md), LUCY-RUN-012, second
half). The takeover record says which classes lucy holds. The code is `internal/takeover`; the
API methods are `takeover.take` and `takeover.list`; the command is `lucy takeover`.

The [takeover gate](takeover-gate.md) reads the record at a Flight's dispatch, a run's checkout,
push and proof, a merge and every forge call, and suspends a class whose evidence regressed.
`lucy handback` is a later step of [m1 step 13](../milestones/m1.md#step-13s-pull-requests).

## The record

There is one record per org and class, kept as events on the stream `takeover/<org>/<class>` and a
projection, `takeover_records`, rebuilt from the log whenever the store needs it. A restart or a
rebuild gives the same projection.

| Event | Records | State after |
|---|---|---|
| `takeover.taken` | a takeover: the record whole | `held` |
| `takeover.suspended` | a held class's evidence regressed, with `why` | `suspended` |
| `takeover.handed_back` | the owner handed the class back, with an optional reason | `handed_back` |

A suspension applies only to a held record, and a handback only to a held or suspended one; the
projection ignores any other. `takeover.taken` replaces the record whole, so taking a suspended or
handed-back class again is a new takeover. The takeover gate records a suspension, with the
evidence that failed, when it finds the evidence regressed at a dispatch; nothing records a
handback yet.

A record holds the org, the class, its shape (`ship`), the posture ceiling, each Runway as resolved
at take time (its repository, remote, the branch changes land on, the posture its own config sets
and the checks the forge requires on that branch), a snapshot of the evidence, the reason, who took
it (the event's actor, the caller) and when (the event's time).

## Taking a class

```sh
lucy takeover <org> <class> --repo <runway>... --reason <text> [--posture owner|green|client] [--shape ship]
```

`takeover.take` needs the `admin` scope, which no paired device holds, so only the local owner
takes a class over. `--posture` defaults to `owner` and `--shape` to `ship`. The reason is recorded:
one that looks like a credential is refused.

The daemon checks every piece of evidence itself and records nothing when any check fails. It then
lists every failing check, in this order, never only the first:

| Check | Refused when |
|---|---|
| `host` | a run is live on the host: a host Pilot runs as the daemon's user, which the socket grants every scope, and could make this call |
| `org` | the daemon's config has no admitted Airspace for the org |
| `shape` | the shape is not `ship`: a research class (the benchmark measures validation and a research flight pushes nothing) or a holder class (the shadow replay does not compare holder flights faithfully) |
| `held` | lucy holds the class already |
| `shadow` | the shadow class is blocked: it has no imported task, or a task is looser, not replayed or failed ([shadow](shadow.md)) |
| `bench` | the org's bench gate is shut for the class, or the benchmark has no case of it ([bench](bench.md#takeover-gate)) |
| `sandbox` | the org has no Sandbox binding that opens, so no run's container placement can be proven ([sandbox](sandbox.md)) |
| `runway` | the org has no such Runway |
| `repository` | the Runway names no repository (a local fixture is never taken over), or its remote does not resolve |
| `posture` | the posture is looser than the one the Runway's AutonomyPolicy level sets, or that posture cannot be read |
| `required_checks` | the Runway's forge reports no required checks on its branch |

The required checks are read from the forge's branch rules through the org's daemon-only gateway
route ([forge](forge.md)), from the remote resolved at take time. The read only reads; it does not
pass the takeover gate, since it is the evidence for opening it. An org with no forge route, or
whose forge identity is not verified, has the stub forge, which reports no required checks, so its
classes are refused.

The evidence is read first and the takeover recorded after; if the record changed in between, the
call fails and is made again.

## Listing: the contract

`takeover.list` follows the `read` scope. `lucy takeover ls` shows one row per record;
`lucy takeover ls --json` writes `takeover.list`'s result as one JSON object. It is the contract the
existing supervisor reads before it queues a task: it skips a class that is `held` or `suspended`,
and never reads an unreachable lucy as a released class.

The contract is versioned. `version` is `1`; it changes only when a field is removed or changes
meaning, and `lucy takeover ls --json` refuses a daemon that answers another version. A test pins
every field name (`internal/api/takeover_test.go`).

| Field | Value |
|---|---|
| `version` | `1` |
| `takeovers` | every record by org and class; `[]` when there is none |
| `org`, `class` | the record's |
| `state` | `held`, `suspended` or `handed_back` |
| `why` | suspended: why; handed back: the reason given; absent otherwise |
| `shape` | `ship` |
| `posture` | the ceiling: `owner`, `green` or `client` |
| `runways[]` | `name`, `repository` (owner/name), `remote`, `branch`, `posture` (absent when the Runway sets none), `required_checks` |
| `evidence.shadow` | `tasks`, `matching`, `stricter`, `different`, `looser`, `not_replayed`, `failed`, `verdict` |
| `evidence.bench` | `cases`, `blocking`, `caught`, `caught_percent`, `min_caught`, `open` |
| `evidence.sandbox` | `binding` (namespace/kind/name), `type` |
| `reason` | the owner's |
| `taken_by`, `taken_at`, `taken_seq` | who took it, when (RFC 3339, UTC) and its `takeover.taken` event |
| `changed_by`, `changed_at`, `changed_seq` | the same for its latest event: the takeover itself while it is held |

```json
{"version":1,"takeovers":[{"org":"acme","class":"ship-lucy","state":"held","shape":"ship","posture":"owner",
 "runways":[{"name":"lucy","repository":"acme/lucy","remote":"https://github.com/acme/lucy.git","branch":"main",
 "posture":"owner","required_checks":["ci"]}],"evidence":{...},"reason":"...","taken_by":"local/uid/1000",
 "taken_at":"2026-12-03T10:04:05Z","taken_seq":41,"changed_by":"local/uid/1000","changed_at":"2026-12-03T10:04:05Z",
 "changed_seq":41}]}
```

## Not yet

- `lucy handback` (step 13.4), which records `takeover.handed_back`.
