---
id: changes
title: Changes
status: active
version: 56
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- Shadow mode compares lucy with the existing supervisor. Each imported task is replayed through
  lucy's Tower in simulation only (a fake forge, Pilot and clock; no network), and lucy's decisions
  are compared with the existing supervisor's at each question and at the end. `lucy shadow report`
  shows each task class as matching, stricter, different or looser; a looser task, one not
  replayed, or one whose replay failed blocks takeover of its class. `lucy shadow replay` replays
  tasks imported before, in batches until none remain; stopped by an error, it keeps what it
  replayed and continues when run again. A task whose replay fails is recorded as failed and
  skipped; `lucy shadow replay --retry-failed` tries it again (OpenRPC revision 28). `lucy shadow
  import` lists each task it recorded but did not replay, with the reason and which of the two
  commands replays it.
- `lucy shadow import <file>` records the existing supervisor's tasks for shadow mode, from an
  offline JSON Lines file (`docs/tech/shadow.md`): each task's org, class, goal, repository, posture
  and actions. The file is checked through an allowlist and refused whole, naming the line, for an
  unknown field, a value out of bounds or anything that looks like a credential; tasks of an org
  with no admitted Airspace are refused. A task is recorded once. `lucy shadow ls` lists them
  (OpenRPC revision 27). lucy fetches nothing for it.
- The supervisor asks rules before any model. Built-in safety rules send a question about a secret,
  a credential, a payment or an irreversible or production change to you, never to a model. Your
  own ordered rules in the org's Airspace (`spec.supervisor.rules`, RE2 matches) either suggest a
  fixed answer or send the question to you. Rules call nothing and spend nothing, so they apply
  with the Airspace alone, without `--supervise`. The model settings are now optional, all four or
  none. A rule's suggested answer is at most 1024 bytes. A suggestion lucy cut short is marked
  "(cut short: type your answer)" and cannot be accepted. See the
  [supervisor runbook](docs/runbooks/supervisor.md) (OpenRPC revision 26).
- A model supervisor can suggest answers to Pilots' questions. An org opts in through its Airspace
  (`spec.supervisor`: a gateway route, a small and a large model, a daily token budget) and the
  daemon arms it with `lucy daemon --supervise`; both are needed, and it is off by default. Its model
  calls go only through the org's credential gateway, with a short-lived capability bound to that
  route, so the daemon holds no key. It suggests only: you answer. `lucy status` shows each org's
  tokens today against its budget (OpenRPC revision 25); a spent budget, a refusal or an error
  leaves the question to you, recorded as `supervisor.declined`.
- A supervisor can suggest an answer to a Pilot's question. The suggestion is recorded
  (`task.answer_proposed`, naming the supervisor) and shown beside the question in `lucy
  questions` and `lucy decisions`; it never reaches the Pilot and never closes the question, under
  any posture: only your words do. `lucy answer <flight> --accept-proposal <proposal>`, naming the
  proposal `lucy questions` shows, answers with the suggestion, recorded as your answer; it is
  refused when the question or its suggestion changed since you saw it (OpenRPC revision 24). With
  no supervisor configured, which is the default, nothing changes.

- lucy records what each Pilot costs: every step's tokens (input, output, and the prompt cache's
  reads and writes) as a `usage` event of the run, and each run's cost as its harness reports it.
  `runs.list` shows a run's totals, `flights.list` and `lucy flights` a flight's, summed over every
  Pilot generation, with how many runs that is (OpenRPC revision 23: `runner.heartbeat`'s usage
  events, `runner.finish`'s `cost_micros`).
