---
id: site-how-to-decisions
title: Answer questions and handle approvals
status: active
version: 7
owner: ar4mirez
requirements: []
---

# Answer questions and handle approvals

## Answer a Pilot

```sh
lucy questions
lucy decisions
lucy answer example-flight "Use the short title"
```

Use the Flight name from `lucy questions`. The list shows the question and its org. A successful
answer prints `answered: example-flight` and the new state, usually `flying`. The Tower relays
the answer to the [Pilot](../concepts.md#the-terms) and records its digest. Keep secrets out of
answers and use the [vault](vault.md) for credentials.

When a Flight stops for you (its checks failed, its review found blockers, its review could not
run, its push was held) and you answer, for example `retry`, the next run does not start over. It
starts from the last commit the earlier run made, and its Pilot is told your answer, so say what
you want done differently. If only the review could not run, lucy runs just the check, the review
and the push on the work that passed, with no new Pilot. Your words are kept in the daemon's
memory, not in the log; a daemon restart before the next run starts keeps the work but not the
words.

When a Pilot's tool calls were refused five times in a row, or one tool five times without
being allowed once, lucy ends its session instead of letting it spend tokens, and asks you
(`tools_refused`). The run's events (`lucy events --run '<org>/<flight>#<n>'`) name the tool and
the rule that refused it. Change the policy or the goal if the Pilot needs that tool, then answer
`retry` with what it should do instead.

## Cancel a Flight

```sh
lucy cancel example-org/example-flight
```

This stops the Flight's live run and grounds the Flight as `cancelled`; no new Pilot starts. A run
waiting for a runner ends at once. A run a runner holds is told on the runner's next heartbeat
(up to 20 seconds with the default lease) and its Pilot is killed. The audit log records who
cancelled it and when. The run's checkout is kept as for any stopped run: `lucy worktree ls`
shows it, and its commits stay on their branch. `lucy cancel example-org/example-flight#2` cancels
only if run 2 is the current one. A Flight whose pull request is in review or held for you has no
run to stop: decide its merge instead. It needs decide scope, as answering does.

## Approve a held merge

Use this command when a Flight has a merge waiting for approval. Merging on a real repository
also requires a held class on the Flight's Runway and remote.
[Work on a real repository](takeover.md)

```sh
lucy decisions
lucy approve example-flight
```

Use the Flight name shown for the [held](../concepts.md#clearance-and-holding) merge. The command
prints `approved:` and the Flight's state. Approval is bound to the current pull request head
and base. If either changes, inspect the new state before approving again. To keep a decision on
hold, leave it open. A timeout never approves it.

## Recover a pull request lucy cannot merge

`lucy decisions` shows a merge as `waiting on lucy` when its head has no lucy proof, for example
after someone pushed to the branch. No approval clears that, so `lucy approve` refuses it. Run:

```sh
lucy refresh example-flight
```

If the branch is behind its base or conflicts with it, lucy starts a run that merges the base in,
resolves the conflicts and pushes through its push gate. Otherwise it checks and reviews the head
as it is and, when both pass, signs its proof. lucy also starts the first kind of run on its own
when the base moves past a head it pushed or proved. If a run cannot bring the branch up to date,
lucy asks you; answer to try again, or cancel the Flight.
