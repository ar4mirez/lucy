---
id: D17
title: "D17: lucy takes over one task class at a time, on checked evidence, and hands it back in one command"
status: accepted
version: 1
owner: ar4mirez
requirements: [LUCY-RUN-012]
decided: 2026-12-02
---

# D17: lucy takes over one task class at a time, on checked evidence, and hands it back in one command

## Context

m1 step 13 opens the takeover gate, which is closed to every real repository, for one task class
at a time, and gives the class back with `lucy handback` (LUCY-RUN-012,
[D2](D2-first-milestone.md)). When this was designed:

- the daemon's forge is a stub: it opens no pull request and merges nothing, and no m1 slice owned
  a real client, so a ship flight past the gate would stop at its pushed branch;
- a Flight carries no class; only shadow tasks and bench cases have one;
- the gate is keyed by remote alone, and no merge rule reads it;
- Pilot isolation leaves risks open ([SECURITY.md](../../SECURITY.md#pilot-isolation)).

## Decision

1. **A forge slice (11c) comes before any takeover.** It is the real GitHub client behind the
   Tower's forge interface, reached through the org's gateway. It is security-sensitive, about 3
   to 5 pull requests.
2. **A Flight's class is `spec.class`** on the Flight schema, with the pattern shadow uses
   (`[a-z0-9][a-z0-9-]{0,31}`). A metadata label was rejected: no schema validates it.
3. **Evidence is re-checked at every dispatch** of a held class: the shadow report and the bench
   gate. A class whose evidence regresses is **suspended**: no new dispatch, in-flight work
   continues, and the owner is asked. There is no automatic handback.
4. **Takeover is the local owner's; handback is wider.** `lucy takeover` needs `admin` scope,
   which no paired device has. `lucy handback` also accepts `decide` scope, so the owner can hand
   back from a paired device. A handback only narrows what lucy does.
5. **The existing supervisor reads ownership before it queues a task**, from
   `lucy takeover ls --json`. When lucy is unreachable it uses its last answer, and never reads
   unreachable as released. So handback is one command; a flag kept by that supervisor and flipped
   by hand would make it two.
6. **Residual risks.** Checks running in the Pilot's container are accepted for the first class
   only (`ship-lucy`, this repository, under the `owner` posture), with fresh per-check HOME,
   TMPDIR and tool caches, and required green forge checks. This must be fixed, by checks in a
   fresh container or only after the Pilot's process tree has ended, before an autonomous posture
   or any second class. A Pilot's checkout left in the container
   ([#129](https://github.com/ar4mirez/lucy/issues/129)) is fixed during step 13. The daemon
   enforces one live run per org container before any takeover.
7. **Ship only.** Step 13 refuses research classes and holder (bot pull request) classes, and says
   why; their gates are designed later. The bench measures validation and a research flight pushes
   nothing, and the shadow replay does not compare holder flights faithfully.

## Design

### The takeover record

One record per org and class, event-sourced (`takeover.taken`, `takeover.suspended`,
`takeover.handed_back`) with a projection rebuilt from the log. It holds the org, class, shape,
Runways with each remote as resolved at take time, posture ceiling, a snapshot of the evidence
(shadow, bench, Sandbox binding), who, why and when, and the state: `held`, `suspended` (with why)
or `handed_back`. Taking a suspended or handed-back class again is a new `lucy takeover`, which
checks the evidence again.

`lucy takeover <org> <class> --repo <runway>... --reason <text>` is refused, every reason listed,
when the shadow class is blocked; the bench gate is shut or has no cases; the org has no Sandbox
binding that opens; the shape is not ship; the posture is looser than a Runway's; a Runway names
no repository; or a Runway's forge reports no required checks.

### The gate

The gate is asked by org, Runway and class. A local fixture passes, as today. A real remote passes
only for a class on record for that Runway, whose current remote equals the recorded one, so a
config change cannot carry a class to another repository:

| State | New dispatch | Checkout, push and proof of a flight in flight | Merge |
|---|---|---|---|
| `held` | yes | yes | under the posture |
| `suspended` | no | yes | no |
| `handed_back`, or no record | no | no | no |

The merge check is new (a `merge.takeover` fact), so a pull request that already carries lucy's
proof cannot merge after a handback. A Flight with no class, or one lucy does not hold, is not
flown on a real repository. A Flight's posture may be stricter than the record's, never looser.
Host placement stays for fixtures only ([D16](D16-pilots-in-berth-containers.md)).

### Handback

`lucy handback <org> <class>` records `takeover.handed_back` first, which closes the gate. It then
grounds every flight of the class from the log, so a crash in between finishes on restart: live
runs are stopped, queued runs end, Ready Flights show why they are not dispatched, pending merge
and push decisions are withdrawn and recorded, and holder flights are released. It closes no pull
request, deletes no branch and pushes nothing; a slot with unlanded work is quarantined until the
owner discards it. It prints each flight's state, branch, pushed head, pull request and any
unpushed slot, for whoever picks the work up. A second call changes nothing and prints the same;
handing back a class lucy never held is an error. If the daemon cannot start, stopping it is the
fallback, and the existing supervisor's last answer is then overridden by the owner there.

### Ownership

lucy flies only Flights the owner writes into lucy's config, and the existing supervisor skips a
class that is `held` or `suspended`. Tasks it already has in flight at takeover finish there. Both
sides must name classes by the shadow converter's rules. Other classes in the same repository stay
where they are, at the cost of rebases.

## Consequences

- m1 gains slice 11c, and slice 13 gains three pull requests that harden Pilot runs: one live run
  per container in the daemon, fresh per-check directories, and #129. The [plan](../milestones/m1.md)
  restates the totals.
- Slice 11c has an open design point: how a daemon that holds no credential reaches the forge
  through the org's gateway.
- The existing supervisor needs a change in its own repository to read `lucy takeover ls --json`.
- This record takes over no class. Each takeover is the owner's own `lucy takeover`, and the first
  live one also needs slice 11c, the review binding of its Runway, an open bench gate and the
  org's container running.
