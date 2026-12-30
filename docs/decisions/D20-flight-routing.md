---
id: D20
title: "D20: qualify Pilot settings per Runway and task class"
status: accepted
version: 1
owner: ar4mirez
requirements: [LUCY-ORG-009]
decided: 2026-12-29
---

# D20: qualify Pilot settings per Runway and task class

## Context

Issue 133 adds an optional owner policy for Pilot harness, model and effort. The benchmark
measures reviewer recall and the conformance corpus exercises Lucy's rules in simulation.
Qualification also needs a direct measurement of the Pilot that does the work.

## Decision

- A Runway's `spec.routing` declares named `settings` in strongest-first order, a `default`
  naming the first setting, and optional `classes` giving each class a setting and a
  definition revision. `raiseOnLabels` names Flight label keys that require the strongest
  setting. Without a table the runner follows its existing harness configuration. With a
  table the lease chooses the model and effort explicitly. An incompatible harness, version
  or effort is refused. The runner's command and adapter pin still apply.
- Start at the default for a class without a current configured mapping. Use the strongest
  setting for a risk label, design, ambiguity, refresh, or a Flight whose owner classification
  cannot be confirmed. Difficulty labels can only raise the setting. The resource-policy
  admission transaction applies routing after budgets and pacing decide that a run can lease.
  Checks, reviews, gates, clearances and permissions use their own configuration.
- Only the daemon's append-only log can hold proof. A proof binds the org, Runway, class
  definition, exact reference and candidate settings including adapter version, and pinned
  tasks to the current bench evidence and corpus version. The event time records the date.
  All three results must be present. Lookup failure, missing records, changed inputs and failed
  results all use the strongest setting. A failed benchmark observed after a pass records a
  regression. The same proof cannot reopen a route after regression. A newer passing proof
  can reopen it for new Flights.
- Qualify at least ten distinct pinned tasks with three repetitions at each setting. Each
  task pins the base, goal, acceptance and hidden check contents. Export only the base and
  reachable history without the answer, and use isolated Pilot placement with no forge access
  or delivery. Evaluate the candidate's final tree with the ordinary validation and deterministic
  hidden checks added after the Pilot exits. Editing those checks fails the trial. The
  candidate must match or exceed the reference's pass count on every task and the reference must
  pass each task at least once. Infrastructure or budget interruption leaves an incomplete result
  with no verdict. Require the existing benchmark gate and current conformance corpus to pass.
- Exhausting the existing fix rounds on deterministic check or review failures triggers one
  retry at the strongest setting. Record it per Flight and continue from the same checkout.
  Outages, budget and timeout outcomes do not count. A subsequent generation cannot return to
  a weaker setting after escalation or a strongest-setting fallback.
- Report usage per setting actually selected on merged pull requests. A pull request can
  contribute to multiple setting rows. Missing usage for any contributing Pilot run makes its
  usage for that row unknown. Unknown settings and classes have their own rows.

## Delivery

The first change implements routing, the proof reader, recording and reporting. Its production
code has no proof producer. The second adds the isolated proof replay and the owner confirmation
flow. No cheaper setting qualifies until then.
