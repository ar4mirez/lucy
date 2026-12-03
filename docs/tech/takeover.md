---
id: tech-takeover
title: The takeover record
status: active
version: 4
owner: ar4mirez
requirements: [LUCY-RUN-012]
---

# The takeover record

lucy takes over one ship task class of an org at a time, on evidence the daemon checks itself, and
only on the owner's word ([D17](../decisions/D17-takeover-by-task-class.md), LUCY-RUN-012, second
half). The takeover record says which classes lucy holds. The code is `internal/takeover`; the
API methods are `takeover.take`, `takeover.list` and `takeover.handback`.

The [takeover gate](takeover-gate.md) reads the record at a Flight's dispatch, a run's checkout,
push and proof, a merge and every forge call, and suspends a class whose evidence regressed.
`lucy handback` closes the gate and grounds the class. No class is taken over by default.
See the [runbook](../runbooks/takeover.md) for setup, refusals and recovery.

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
evidence that failed, when it finds the evidence regressed at a dispatch.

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
| `held` | lucy holds the class already, or grounding for its previous handback is incomplete |
| `shadow` | the shadow class is blocked: it has no imported task, or a task is looser, not replayed or failed ([shadow](shadow.md)) |
| `bench` | the org's bench gate is shut for the class, or the benchmark has no case of it. Case replay needs the case's Runway to have a `lucy-review` binding ([bench](bench.md#takeover-gate)) |
| `sandbox` | the org has no Sandbox binding that opens, so no run's container placement can be proven ([sandbox](sandbox.md)) |
| `runway` | the org has no such Runway |
| `repository` | the Runway names no repository (a local fixture is never taken over), or its remote does not resolve |
| `posture` | the posture is looser than the one the Runway's AutonomyPolicy level sets, or that posture cannot be read |
| `required_checks` | the forge read fails or reports no required checks on the Runway's branch |

The required checks are read from the forge's branch rules through the org's daemon-only gateway
route ([forge](forge.md)), from the remote resolved at take time. This read supplies evidence
for opening the gate. A missing forge route, an unverifiable forge identity or a failed branch
rules read prevents the daemon from obtaining the required checks.

The evidence is read first and the takeover recorded after; if the record changed in between, the
call fails and is made again.

## Listing: the contract

`takeover.list` requires `read` scope. `lucy takeover ls` shows one row per record.
`lucy takeover ls --json [--org <org>]` writes the API result as one JSON object on stdout.
Without `--org` the result includes every org. The existing supervisor reads it before each
queue decision and matches the task's `org` and `class`.

| Result for the matching org and class | Queue decision |
|---|---|
| `held` or `suspended` | Skip new tasks in that class. |
| `handed_back` or no matching record in a successful, in-scope response | The existing supervisor may queue tasks in the class. |
| Unreachable daemon, failed command, malformed output or unsupported version | Retain the last known ownership answer. If there is no last answer, ownership is unknown. An error cannot release a class. |

The contract version is `1`. Removing a field or changing its meaning requires a version bump.
Readers should tolerate additional fields and treat unknown states as unknown ownership.
The CLI exits with an error if the daemon answers with a different version.
`TestTakeoverListContract` in `internal/api/takeover_test.go` pins the serialized field names,
state and timestamp representation, and the empty array.

| Field | Value |
|---|---|
| `version` | `1` |
| `takeovers` | one record per org and class in scope, sorted by `org` and then `class`. Empty is `[]` |
| `org`, `class` | the Airspace namespace and task class, both strings |
| `state` | `held`, `suspended` or `handed_back` |
| `why` | optional string with the suspension explanation or a recorded handback reason. The CLI handback supplies no reason |
| `shape` | `ship` |
| `posture` | the ceiling: `owner`, `green` or `client` |
| `runways[]` | `name`, `repository` (owner/name), `remote`, `branch`, `posture` (absent when the Runway sets none), `required_checks` |
| `evidence.shadow` | `tasks`, `matching`, `stricter`, `different`, `looser`, `not_replayed`, `failed`, `verdict` |
| `evidence.bench` | `cases`, `blocking`, `caught`, `caught_percent` (required share), `min_caught` (required count), `open` |
| `evidence.sandbox` | `binding` (namespace/kind/name), `type` |
| `reason` | the owner's |
| `taken_by`, `taken_at`, `taken_seq` | who took it, when (RFC 3339, UTC) and its `takeover.taken` event |
| `changed_by`, `changed_at`, `changed_seq` | the same for the last ownership change. Grounding completion does not advance these fields |

The evidence fields are a snapshot from take time, even after suspension or handback. Counts,
thresholds and sequences are JSON integers, `open` is boolean, and `required_checks` is an array
of check names. Other scalar fields are strings. A successful empty reply is
`{"version":1,"takeovers":[]}`. A handback becomes visible at the ownership change, before
grounding finishes. Use the handback command to obtain the completed hand-off table.

## Handing a class back

```sh
lucy handback <org> <class> [--json]
lucy --remote <name> handback <org> <class> [--json]
```

`takeover.handback` accepts `decide` or `admin` scope. The daemon records
`takeover.handed_back` in its own transaction, closing the gate before any flight is grounded.
The run and Flight logs guide the remaining work. A queued run is stopped immediately and a
leased run is told to stop on its next heartbeat. The Tower grounds active flights, releases
holder flights from its care, withdraws pending merge decisions and push clearances, and
records why Ready Flights of the class are withheld. A restart finishes the work before the
Tower steps. Taking a class again requires its handback to have finished.

Handback makes no forge writes and sends no push. It keeps slots with unlanded or uncertain
work in quarantine until the owner discards them. If the daemon cannot start, leave it stopped
as the fallback.

The table is saved as `takeover.handback_flight` events with `takeover.handback_completed`.
Repeated calls for that handback return the saved table, even after a slot is discarded. A
class lucy never held is refused. The JSON result contains `org`, `class` and `flights`. Each
flight has `flight`, `state`, `branch`, `pushed_head`, `pull_request` and `unpushed_slots`.
Branch, pushed head and pull request are shown as recorded, with empty strings for unknown
values. The slots are identified by `repo` and `slot` within the org.
