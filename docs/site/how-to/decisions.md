---
id: site-how-to-decisions
title: Answer questions and handle approvals
status: active
version: 1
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

## Approve a held merge

```sh
lucy decisions
lucy approve example-flight
```

Use the Flight name shown for the [held](../concepts.md#clearance-and-holding) merge. The command
prints `approved:` and the Flight's state. Approval is bound to the current pull request head
and base. If either changes, inspect the new state before approving again. To keep a decision on
hold, leave it open. A timeout never approves it. The merge command here applies when a Flight
already has a held merge. The [takeover gate](gateway.md#configure-the-github-forge-route) prevents
the normal 0.17.0 workflow from reaching that point on a real repository.
