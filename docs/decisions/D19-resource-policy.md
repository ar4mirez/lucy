---
id: D19
title: "D19: the daemon budgets dispatch and bounds sessions"
status: accepted
version: 3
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
  label. As runway shortens, cap concurrency. Moving classes to cheaper settings comes with issue
  133. A spent allowance defers every new applicable lease
  until the reset. Existing leases may finish. Record changes of deferral or pacing state with
  the reason, including when a hold clears.
- Read Pilot usage from the event log through a partial index of its usage records. There is no
  second total that could drift from the log.
- Class defaults choose `full` or `light`. A recognized high-risk label uses full. Once
  `checksByClass` is set at a level that applies, so does an unclassified Flight or a class with no
  entry. A policy that sets no class default leaves checks and review reuse as they are without a
  policy. A risk name that is not recognized is a warning, never a silent miss. Light can omit advisory checks and reuse an exact-input review verdict.
  Required stages, scans, review gates, clearances and forge requirements still apply.
- The lease carries seconds of wall time, harness turns and context tokens for a Pilot session.
  Wall time counts only while the Pilot works, not while lucy or the owner has the next step. A
  turn that ended well before the Pilot knew of a limit goes through the gates.
- A bounded handoff interval lets the worker leave a short handoff and checkpoint its work. Only
  whole `git add`, `git commit` and own-branch `git push` commands are still decided then, by the same
  policy as before.
- The next generation uses the existing retry checkout and its predecessor's handoff, and starts
  only when the checkpoint matches the Pilot's last work. If the handoff fails, keep the work for
  recovery and ask the owner. A container checkout is removed once lucy has its work, and kept, with
  its location in the run's events, when it does not or cannot tell. A stop recorded
  before the handoff is finished wins: the run ends stopped and no successor starts.
- `maxHandoffs`, eight by default, bounds the sessions a handoff starts in a row on one Flight. Only
  those count, and the owner's answer or retry starts the count again. At the bound the Flight waits
  for the owner with its work kept; it does not fail. The event log retains the session outcome and
  its generation across restarts.

## Consequences

Policy needs no separate usage ledger, network request, credential or model change. With no
resource the daemon grants leases and runs the pipeline as before.
