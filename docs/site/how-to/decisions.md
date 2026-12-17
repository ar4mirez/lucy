---
id: site-how-to-decisions
title: Answer questions and handle approvals
status: active
version: 5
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
