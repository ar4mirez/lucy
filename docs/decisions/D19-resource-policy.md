---
id: D19
title: "D19: the daemon budgets dispatch and bounds sessions"
status: accepted
version: 1
owner: ar4mirez
requirements: [LUCY-ORG-002, LUCY-ORG-003, LUCY-ORG-008, LUCY-RUN-011]
decided: 2026-12-28
---

# D19: the daemon budgets dispatch and bounds sessions

## Context

Issue 135 needs repeatable limits across runners and restarts. The event store already owns the
queue, leases and model usage. Session replacement already fences the earlier generation (D5).

## Decision

- The owner's resource directory can hold one `ResourcePolicy`, named `policy` in namespace
  `machine`. Its `machine` fields set ceilings. Its `defaults` supply org defaults.
  `orgs.<airspace>.limits` and `orgs.<airspace>.projects.<runway>` replace individual inherited
  fields. Effective values respect the machine ceiling. A supplied limit is positive. An omitted
  value inherits, or has no bound when there is no ancestor value. Refuse invalid policy at
  startup and retain the last good policy on a refused reload.
- Admission is part of the transaction granting a lease. A live lease occupies one slot at
  every applicable scope. Each runner takes the oldest admissible entry it can serve. An entry
  which cannot start stays in queue with its original sequence number. The normal runner poll
  tries it again. Lost, expired, replaced and finished leases release their slots via the
  existing projection. The container and takeover gates still apply.
- Use the event log's UTC timestamps. Days start at midnight UTC and weeks start Monday at
  midnight UTC. Sum recorded Pilot input, output, cache read and cache write tokens, review
  tokens and supervisor input and output tokens once each. A project can set a different
  dispatch threshold against its org's shared usage. The review and supervisor daily
  limits continue to gate their own calls using their shared org-day model tally.
- Project runway from elapsed time and reported tokens in each calendar window. If usage is
  projected to exhaust the allowance before reset, defer work without the owner's urgent
  label. As runway shortens, cap concurrency and record the cheaper-class inquiry, which has no
  candidates until proven routing exists. A spent allowance defers every new applicable lease
  until the reset. Existing leases may finish. Record changes of deferral or pacing state with
  the reason, including when a hold clears.
- Class defaults choose `full` or `light`. An unclassified Flight or a recognized high-risk
  label uses full. Light can omit advisory checks and reuse an exact-input review verdict.
  Required stages, scans, review gates, clearances and forge requirements still apply.
- The lease carries seconds of wall time, harness turns and context tokens for a Pilot session.
  A bounded handoff interval lets the worker leave a short handoff and checkpoint its work.
  The next generation uses the existing retry checkout and its predecessor's handoff. If the
  handoff fails, keep the work for recovery and ask the owner. A configured maximum session
  count bounds automatic replacement and owner retries on the Flight. The event log retains
  the session outcome and its generation across restarts.

## Consequences

Policy needs no separate usage ledger, network request, credential or model change. With no
resource the daemon grants leases and runs the pipeline as before.
