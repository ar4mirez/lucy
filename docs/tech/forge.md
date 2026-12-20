---
id: tech-forge
title: The GitHub forge client
status: active
version: 6
owner: ar4mirez
requirements: [LUCY-CRED-001, LUCY-CRED-003, LUCY-VAL-009]
---

# The GitHub forge client

`internal/forge/github` implements the Tower's `Forge` interface for GitHub. The org's
[gateway binding](gateway.md#the-gateway-process-and-its-config) names the daemon-only `forge` route and
the expected GitHub App bot `identity`. At start the daemon queries the authenticated GitHub
GraphQL viewer through the gateway. It enables the real forge only when the login matches the
declared bot. A mismatch or a refused probe leaves that org's forge disabled until restart. A probe
that could not reach the gateway is retried on the org's next use, at most once per poll
interval. An org with no forge
route uses the stub. Changes to the binding take effect on daemon restart.

The adapter resolves the Runway's remote and accepts `https://github.com/<owner>/<name>.git`.
The Runway's `mergeMethod` defaults to `squash` and also allows `merge`. Admission refuses
`rebase`. Each time the adapter resolves a Runway's remote, the daemon asks the
[takeover gate](takeover-gate.md): the forge reaches a real repository only while some class of
the org, held or suspended, covers the Runway at the remote it resolves now. Each gateway request presents an org-scoped forge capability over the org's socket.
With [GitHub App authentication](gateway.md#github-app-authentication), the gateway obtains a
repository-scoped installation token and scrubs its echoes.

A takeover reads the checks the forge's rules require on each Runway's branch, from the remote it
resolved at take time, through the same route ([takeover](takeover.md)). That read does not pass
the takeover gate: it only reads, and it is the evidence for opening the gate.

## Reads

- Pull request facts come from the pull, the base-to-head comparison, the head's latest check
  runs and combined commit status, and the base branch's active rules. The comparison also
  reports changes under `.github/workflows/`, including renames from that directory. An
  incomplete comparison requires workflow approval. A dirty mergeability state reports a
  conflict once GitHub has computed mergeability.
- A successful, neutral or skipped check contributes green. Failed checks and failing or
  errored commit statuses contribute red. Unfinished checks contribute pending. Red wins over
  pending, and pending wins over green. A required context is reported only by a check run from
  its pinned integration. Branch rules are cached per repository and base for ten minutes.
- The client reads the pull request body and every commit message. GitHub caps the pull
  request commit list at 250. An incomplete list or a count over that cap fails the read.
- A paginated GraphQL query reads the pull request's closing issue references. An issue in
  the Runway's repository counts when its last close names the pull request or its merge
  commit as the closer.

REST reads with cached ETags are revalidated. Eligible read failures get at most three attempts
with backoff. The client respects `Retry-After`, including for GraphQL rate-limit responses: it
waits up to five seconds in place and returns a longer limit to the caller. It pauses requests for
the affected org through a secondary cooldown or a primary quota reset.
A rate-limit refusal on the merge path retries through the Tower's step backoff without spending
a merge attempt.

## Polling

The Tower asks for an open pull request on every step; the daemon answers from its last read until
the next one is due (`internal/daemon/forgepoll.go`). With the default one-minute Tower poll
interval:

The Tower also steps at least once a minute, so these are the soonest reads, not exact times.

| Pull request | Next read no sooner than |
|---|---|
| Just changed | 30s, then doubling while nothing changes |
| Checks unreported or running | at most 60s |
| Checks settled, including one held for the owner | at most 5m |
| Closed without a merge | 5m |
| Merged | none: the flight is final |

A read is delayed up to a tenth more as jitter. A failed read is backed off the same way, from 30s
to 5m. No read is due before the org's rate limit allows it: a `Retry-After`, secondary limit or
exhausted quota is waited out, and with less than a tenth of the primary quota left the time to
its reset is shared over the reads that remain. The Tower reads afresh before it decides a merge,
and a merge or branch update makes the next read due.

## Writes

Every write reads the current state and carries a cleared decision. The client sends each
write once. Pull request creation returns the existing open pull request for the branch,
including after a duplicate-creation response. Merge sends the cleared head and can recover
a lost reply when the same head was merged by the org's configured account. A head mismatch
and a conflict have distinct errors so the Tower can reconsider the clearance. A branch
update sends the expected head and polls for a new one for up to a minute. Reopening an
already open issue completes on the read.

The shared contract runs against the simulation and this client. The GitHub cases use
[fixtures](../../internal/forge/github/testdata/README.md) served behind a real gateway with
capability, decision, credential injection and scrubbing checks. The owner can capture real
responses with the [opt-in live test](../runbooks/github-forge-live.md).
