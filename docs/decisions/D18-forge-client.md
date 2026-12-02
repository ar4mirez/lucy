---
id: D18
title: "D18: the daemon reaches the forge through the org's gateway, with its own capability, and every write rests on a cleared decision"
status: accepted
version: 2
owner: ar4mirez
requirements: [LUCY-CRED-001, LUCY-CRED-003, LUCY-VAL-009]
decided: 2026-12-02
---

# D18: the daemon reaches the forge through the org's gateway, with its own capability, and every write rests on a cleared decision

## Context

[D17](D17-takeover-by-task-class.md) puts slice 11c, the real GitHub client behind the Tower's
forge interface, before any takeover, and left open how a daemon that holds no credential reaches
the forge. When this was designed:

- the daemon already reaches the org's model and its proof key through the org's gateway, with
  capabilities it mints for itself ([capabilities](../tech/capability.md));
- the [gateway](../tech/gateway.md) refuses every merge and every git push, from every caller;
- a ship run's token covers every one of the org's routes, so a forge route that allowed writes
  would let a Pilot update a branch, reopen an issue or open a pull request;
- only a merge carries its policy decision to the forge: opening a pull request, updating a branch
  and reopening an issue do not;
- the Tower's forge identity is one value for every org;
- a cleared push cannot reach a real remote: the runner's git holds no credential and the gateway
  refuses `git-receive-pack`. So a ship flight would stop before its branch is pushed, earlier
  than D17 assumed.

## Decision

1. **lucy authenticates to GitHub as a GitHub App** installed only on the repositories it serves.
2. **GitHub attributes lucy's merges to the App's bot identity.** A person's account is never
   used to merge on lucy's behalf.
3. **The daemon uses a `forge/<org>` capability it mints in-process.** It is bound to the org's
   forge route, lives 2 minutes and is reused per org until 30 seconds before it expires. It is
   recorded and revocable, never returned over the API and never given to a runner.
4. **The gateway's merge refusal is lifted only for `forge/<org>` carrying a matching cleared merge
   decision**, named in `X-Lucy-Decision`. Every other caller is refused a merge as before.
5. **The forge route is daemon-only.** A run's token never covers it: it is left out when the token
   is issued, and refused again when a token is checked. A Pilot that later needs forge reads gets
   its own read-only route with its own read-only credential.
6. **Required checks come only from repository rulesets, each pinned to an app.** Classic branch
   protection is refused at takeover, and so is a required check with no pinned source. Reading
   classic protection needs administration access, and a check known by name only can be satisfied
   by a status from any workflow.
7. **The merge method is the Runway's `mergeMethod`, default `squash`.** `rebase` is refused,
   because it rewrites the proven commits.
8. **The cleared push to a real remote is part of slice 11c** (11c.5).
9. **One opt-in live test against GitHub**, behind a build tag, run by the owner by hand against a
   throwaway repository. It never runs in CI.

## Design

### GitHub App authentication (11c.6)

The App's private key is stored only in lucy's encrypted vault. The gateway reads it to sign a
short-lived JWT, then exchanges the JWT for a GitHub App installation token scoped to the target
repository. Installation tokens live for at most one hour. The gateway caches each token for its
repository and stops reusing it before expiry. It refuses the request if it cannot obtain a valid
token. Installation tokens are never logged, included in a run token, or placed in a Pilot's
process.

The App must have only these repository permissions (LUCY-CRED-001):

| Permission | Access |
|---|---|
| Contents | Write |
| Pull requests | Write |
| Issues | Write |
| Workflows | Write |
| Checks | Read |
| Commit statuses | Read |
| Metadata | Read |

A flight whose change touches `.github/workflows` is held for explicit owner approval in every
merge posture. This prevents lucy from merging changes to its own CI unattended.

### Requests and decisions

Each forge write names the policy decision that cleared it in `X-Lucy-Decision`. The daemon checks
it when the gateway records the use: the decision is cleared, is this org's, and its kind and
target match the request. The decision is recorded on `gateway.forwarded`.

| Request on the forge route | Cleared decision of kind | Must match |
|---|---|---|
| `POST /repos/{o}/{r}/pulls` | `push` | the run's branch and commit |
| `PUT .../pulls/{n}/merge` | `merge` | `pr/{n}`; the body's `sha` is the decision's head |
| `PUT .../pulls/{n}/update-branch` | `update_branch` | `pr/{n}`; `expected_head_sha` is the decision's head |
| `PATCH .../issues/{n}` | `reopen` | `#{n}` |
| `POST /graphql` | none | a query only: the body has no mutation |
| any other request but GET and HEAD | refused | |

`update-branch` is refused for every other kind of capability.

A decision is not limited to one use: the Tower retries an errored merge on the same decision, and
recovers a lost reply by reading the pull request. The client never retries a write itself; each
write first reads the state it would change. Reads are retried within a step, and an org whose rate
limit is spent is refused until the reset.

### The client and the daemon

The client speaks REST and GraphQL over the org's gateway socket and accepts only remotes of the
form `https://github.com/<owner>/<name>.git`; the route's allow rules pin the same repository
paths. A list too long to read whole is an error, so nothing is decided on part of it. The org's
binding names the forge route, the expected App bot identity and the merge method. At start the
daemon checks the identity through the route, and a mismatch fails closed for that org. An org
with no forge route keeps the stub forge.

### The cleared push (11c.5)

The daemon mints a one-shot `push/<org>` capability bound to one cleared push decision: the
repository, the run's branch, and the old and new commit. It is returned to the runner only with
that decision, and a container Pilot never sees it. The gateway lets `git-receive-pack` through for
that kind alone, after reading the ref updates ahead of the pack: exactly one, of that ref, from
that old commit to that new one, and no delete.

### Tests

One contract suite runs against the simulation's forge and the GitHub client. The client is tested
against a fake GitHub that replays recorded answers, behind a real gateway, so each test passes
through the capability, the decision check, credential injection and scrubbing. The fake forge
also exercises App authentication, repository scoping, cache reuse before expiry and refusal on
failure. The live test's answers become the recorded fixtures, and its steps are a runbook.

## Consequences

- Slice 11c has six security-sensitive pull requests, including GitHub App authentication. The
  [plan](../milestones/m1.md#slice-11cs-pull-requests) lists them and restates the totals.
- The merge refusal and the push refusal each gain one narrow exception. The pull requests that
  build them update the gateway and capability docs and SECURITY.md.
- A compromised daemon can mint `forge/<org>`. The decision check limits it to writes the policy
  log shows as cleared while that log remains trusted. GitHub enforces the ruleset at merge when
  the App has no bypass permission.
- Nothing here opens the takeover gate. No real repository is touched before step 13.
