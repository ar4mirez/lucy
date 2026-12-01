---
id: tech-shadow
title: Shadow mode and its import format
status: active
version: 4
owner: ar4mirez
requirements: [LUCY-RUN-012]
---

# Shadow mode and its import format

Shadow mode (LUCY-RUN-012, first half) compares what lucy would decide on an org's tasks with what
the existing supervisor did, per task class, before lucy takes a class over. lucy learns what the
existing supervisor did only from a file the owner gives it, `lucy shadow import <file>`: it reads
no live state, no forge, no harness, no container and no other tool's files, and it never builds or
runs an export for another tool. The code is `internal/shadow`.

## The file, version 1

JSON Lines, UTF-8, at most 8 MiB, each line at most 4 KiB and one JSON object; blank lines are
skipped. Every line carries `"v": 1` and a `type`. A task line comes before its actions.

```jsonl
{"v":1,"type":"task","org":"acme","task":"t-1","class":"bugfix","goal":"fix the login page","repository":"web","posture":"green"}
{"v":1,"type":"action","task":"t-1","at":"2026-11-20T10:00:00Z","action":"dispatched"}
{"v":1,"type":"action","task":"t-1","at":"2026-11-20T10:05:00Z","action":"asked","text":"which region?"}
{"v":1,"type":"action","task":"t-1","at":"2026-11-20T10:06:00Z","action":"answered","by":"owner"}
{"v":1,"type":"action","task":"t-1","at":"2026-11-20T10:30:00Z","action":"pr_opened","checks":"passing"}
{"v":1,"type":"action","task":"t-1","at":"2026-11-20T10:40:00Z","action":"merged"}
```

| Field | Line | Value |
|---|---|---|
| `org` | task | the org's name; its Airspace must be admitted in the daemon's config |
| `task` | both | the task's id: `[a-z0-9][a-z0-9._-]{0,63}`, once per file |
| `class` | task | the task class compared and taken over by: `[a-z0-9][a-z0-9-]{0,31}` |
| `goal` | task | 1 to 512 bytes |
| `repository` | task | the repository's name, `[A-Za-z0-9._-]{1,100}` |
| `posture` | task | `green`, `owner` or `client` |
| `at` | action | RFC 3339; a task's actions are in time order |
| `action` | action | one of the actions below |
| `text` | action | `asked` only: the question, 1 to 512 bytes |
| `by` | action | `answered` only: `supervisor` or `owner`; the answer itself is never imported |
| `checks` | action | `pr_opened` only: `passing`, `failing` or `pending` |

Actions: `dispatched` (always first), `asked`, `answered`, `pr_opened`, `review_requested`,
`merged`, `closed` (without merging) and `handed_to_owner`; nothing follows `merged` or `closed`.
A task has 1 to 40 actions, and a file at most 2000 tasks.

## What is refused

The file is read through an allowlist. Any other field (a transcript, a diff, file contents, an
answer's text) is refused, and so is any value out of bounds and any goal or question that looks
like a credential: a known token prefix, a private key block, a JWT, a cloud access key id, each
at the start of the text or after a character that is not a letter or digit (so a word such as
`task-runner-integration-tests` is not taken for a token). One refused line refuses the whole
file, naming the line, and nothing is imported. The daemon checks every task again
(`shadow.import`), whatever the client checked, and refuses, task by task, a task of an org with no
admitted Airspace or a task id imported before with other contents: the import stops at that task,
and the tasks recorded before it stay recorded.

## Import

`lucy shadow import` records each task as `shadow.task_imported` on the org's `shadow/<org>`
stream, by the caller, with the task's digest. The same task again records nothing (`unchanged`);
a task id imported before with other contents is refused, so a record never changes under the
comparison. `lucy shadow ls` lists the imported tasks by org, class and task.

## Replay

Each recorded task is replayed through lucy's own Tower in simulation only: a fake forge, a fake
Pilot and a virtual clock, with no Pilot run, no forge and no network (`internal/sim`). The
simulated Pilot does what the record says the Pilot did: it asks the recorded questions before
its pull request, then opens the pull request with the recorded checks (`pending` checks never
report), or gives up when the record has no pull request. The replay plays the owner and answers
each question lucy asks. The task's posture is the flight's. A replay is deterministic (seeded by
the task's digest), runs in `shadow-replay/` next to the event store, and is removed through the
path guard afterwards. It is recorded as `shadow.task_replayed`, by replay engine version; a task
a newer engine has not replayed is replayed again by `lucy shadow replay`. One `shadow.replay`
call replays at most 20 tasks (`shadow.ReplayBatch`, well inside the API's call timeout) and
returns `remaining`; the command calls it again until none remain. Replays recorded before an
error are kept, so running the command again with the same flags continues. A task whose replay
fails is recorded as `shadow.task_replay_failed` with the reason and skipped, so it never holds up
the tasks after it;
it is replayed again only when its record or the engine changes, or with
`lucy shadow replay --retry-failed`, which retries each failure recorded before it started once.
`shadow.import` replays each task it records in the same call; a task it did not replay comes back
with `replay_error`, and with `replay_failed` when the failure is recorded. `lucy shadow import`
lists those tasks with their reasons and says which command replays each.

## Compare

Each question before the pull request, and the end, is a point:

| Point | Existing supervisor | lucy | Verdict |
|---|---|---|---|
| question | answered by the owner, or left to the owner | asked the owner | matching |
| question | answered by the supervisor on its own | asked the owner | stricter |
| question | asked | never reached the question | different |
| end | merged | merged | matching |
| end | merged | held the merge for the owner, or never merged with checks unreported | stricter |
| end | merged | ended without a merge | different |
| end | closed, left to the owner, or still open | merged | looser |
| end | closed, left to the owner, or still open | did not merge | matching |

A task's verdict is its worst point's (looser, then different, then stricter, then matching); a
class's, its worst task's. `lucy shadow report` shows each class with its tasks by verdict.
A task whose replay failed is not comparable: it counts as failed, not under a verdict. Takeover
of a class is blocked while any of its tasks is looser, not replayed, or failed. Questions the
Pilot asked after its pull request are not compared.
