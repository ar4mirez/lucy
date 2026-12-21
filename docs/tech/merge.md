---
id: tech-merge
title: The merge function
status: active
version: 11
owner: ar4mirez
requirements: [LUCY-VAL-009]
---

# The merge function

Every merge lucy makes goes through one typed function (LUCY-VAL-009): the Tower's `merge`, called
only on a cleared policy decision it recorded. Nothing else can merge.

- **One decision.** Before any merge the Tower decides through the policy engine on facts it
  gathered itself: never red, pending or unknown checks, never with a required check unreported
  (`merge.checks-green`); no issue closed that the flight does not name (`merge.closing-refs`,
  [closing](closing.md)), resolved against the forge repository; lucy's signed proof of the exact head and no blocked path in its diff
  (`merge.proof`, [proof](proof.md)); the fixed list and the posture, with the owner's approvals
  (`merge.fixed-list`, `merge.posture`); and the takeover gate's word that lucy holds the flight's
  class on its Runway, at the recorded remote, under a posture no looser than the record's
  (`merge.takeover`, [takeover gate](takeover-gate.md)), which no approval overrides. The Tower treats a forge-observed change under
  `.github/workflows` as a security exception that needs explicit owner approval in every
  posture ([D18](../decisions/D18-forge-client.md)). The decision is recorded before the merge.
- **One order.** The forge merges only on a `tower.MergeOrder`: the pull request, the head it may
  merge at, and the recorded decision that cleared it. Its fields are unexported, so only the
  Tower's merge function makes one; every forge refuses any other (`tower.ErrNoOrder`), and the
  forge refuses a head that moved since the decision (`tower.ErrHeadMoved`).
- **One command.** `lucy merge <flight>` (`flights.merge`, the owner, decide scope) asks the
  Tower to decide a flight's merge now, on facts it reads afresh from the forge, through the same
  function: it never merges what a step would refuse, it only decides sooner. A flight with no
  pull request in review or holding has nothing to merge.
- **No other path.** A Pilot never holds a forge credential, and the org's gateway refuses every
  way to ask the forge to merge, on the path it would forward ([gateway](gateway.md)): the REST
  pull request merge and auto-merge (a GET or HEAD only reads), the branch merge, and the GraphQL
  merge mutations (`mergePullRequest`, `enablePullRequestAutoMerge`, `mergeBranch`,
  `enqueuePullRequest`) as the JSON body decodes, each refusal recorded as
  `gateway.denied`. The one exception is the daemon's own REST merge on its `forge/<org>`
  capability, which needs a cleared `merge` decision for that pull request and head
  ([gateway](gateway.md)). So no shell pipeline can turn a refused merge into a landing.

The hosted Tower uses the [GitHub forge client](forge.md) over the org's gateway after verifying
the configured App bot identity. On a real repository it merges only a flight of a class lucy
holds ([takeover gate](takeover-gate.md)); a fixture needs no record.

The Tower retries an errored merge with the same decision. Rate-limit refusals back off as
transient step errors without spending a merge attempt. Permanent forge refusals (401, 403, 404,
410 or a configuration error) spend attempts like any errored merge and hold the flight after
three. If the forge merged and the reply
was lost, the Tower records takeoff on its next watch when the merged head matches the cleared
head and the merger matches the account returned by `Forge.Identity(repo)` for that org.

## A hold no approval clears

A `merge.proof` hold that fails only for want of lucy's verified proof of the head
(`proof-verified`, and `blocked-paths` when it fails only because no proof names the diff) is
cleared by a proof and by nothing else. `lucy approve` and the dashboard refuse it, naming the
gates, and `lucy decisions` shows it as waiting on lucy. [`lucy refresh`](refresh.md) recovers it.

## An approval for an older head or base

An approval binds to the digest of the facts it was given on: the pull request's head and base. A
push or a base move (a `lucy refresh` run, say) makes it stale. A stale approval is not a refusal
by the owner, and it never clears anything by itself. When the only approvals of a merge are stale,
`merge.posture` (or `merge.fixed-list`) holds for the owner with a reason that names the older head
or base, and one open decision appears in `lucy decisions` and the TUI. A single `lucy approve`
binds to the current facts and clears it. The other gates are unchanged: `merge.proof`,
`merge.checks-green` and the blocked paths still deny or hold as before. Approvals of other
actions (a delete, a force push, a credential use, a container stop) are still denied when their
facts changed. A flight an earlier lucy left in review on a stale-only denial is decided again on
its next step, after the upgrade, and ends with that one decision.

## Holder flights

A holder flight (`lucy flights adopt`) holds a pull request a bot opened, which lucy did not; it
merges through this same function, on a cleared decision of its exact head, lucy's proof included.
When the pull request falls behind its base, the Tower updates it with the base, the forge's
update-branch with the head it observed as the expected head, so a head that moved is refused.
Each update is a policy request of kind `update_branch`, cleared by `update_branch.adopted` only
for the daemon, only for a holder flight's pull request and only at a known head, whatever the
posture. The Tower passes the recorded decision sequence to `Forge.UpdateBranch` and records
the outcome in `task.branch_updated`. It asks once per head and base. The merge needs a new
proof for the updated head.

A holder flight's head that holds only for want of lucy's proof is validated once: the Tower starts
a validation-only run of it (delivery `validate`: lucy check and the review on that head, then lucy's
proof when they pass; no Pilot works in it and nothing is pushed). Proven, the merge is decided
again; otherwise it keeps holding for the owner, and that head is not validated again. The run gets
no gateway capability. Its slot is checked out at the remote's `refs/pull/<n>/head`, which must be
the head the Tower recorded, with the head's merge-base as its base, so the blocked-paths gate sees
every change the pull request makes. The runner runs lucy check and asks for the review, with no
fix round, then calls `proof.request`: the daemon checks every gate about the commit (policy kind
`prove`, rule `prove.gates`; not the run's branch, a fast-forward or the public-text lint, since
nothing is pushed and the messages are the bot's) and signs a validation proof.
