---
id: tech-proof
title: Signed proofs
status: active
version: 4
owner: ar4mirez
requirements: [LUCY-VAL-007, LUCY-CRED-003]
---

# Signed proofs

Each push lucy clears has a signed proof (LUCY-VAL-007): an in-toto statement about the commit, made
from the daemon's own records, signed with the org's key, packaged as a Sigstore bundle. The code is
`internal/proof`; the gateway's side is in `internal/gateway/proof.go`; the daemon's in
`internal/daemon/proof.go`.

## When it is made

A proof has a kind, which the predicate names (`kind`): `push`, made as below for a run's commit
lucy pushed, or `validation`, made for a holder flight's pull request head that a validation run
checked and reviewed and lucy pushed nothing of ([merge](merge.md#holder-flights)). A proof made
before kinds were named is a push proof. The merge gates take either; one is never shown as the
other.

The push gate ([check](check.md#push)) checks, last, that a proof can be signed (`proof-signable`):
the org's gateway answers with its key and the key is not revoked. Once the push decision is
cleared and recorded, the daemon makes the statement, has the org's gateway sign it, checks the
signature, and records the proof (`proof.signed`) before it clears the push on the run. If any of
that fails, the failure is recorded (`proof.failed`) and nothing is cleared: the run ends
`push_held` with the reason. So no commit is pushed without a proof.

## What it attests

An in-toto Statement v1, subject the commit (`{"name": "<org>/<runway>", "digest": {"gitCommit":
"<id>"}}`), predicate type `https://lucy.dev/proof/v1`:

- the org, Runway, flight, run, branch, the run's base commit and the commit's tree;
- the id of the key that signs it;
- each lucy-check stage's name, kind, enforcement, config hash and outcome, as a runner recorded it
  under its lease;
- the review's record: its event's seq, model and family, same-family, the security lens, the counts
  of blockers, majors and minors, and the docs check's part;
- its kind;
- the policy decision's seq (the push's, or the validation's `prove`), the digest of its facts, and
  each gate's result: every push gate, or for a validation proof the gates about the commit;
- when it was signed.

Facts only: no finding's text, no diff, no file content, no secret.

## The format

A DSSE envelope (`payloadType` `application/vnd.in-toto+json`), signed with Ed25519 over DSSE's
pre-authentication encoding, in a Sigstore bundle v0.3 (`mediaType`
`application/vnd.dev.sigstore.bundle.v0.3+json`) whose verification material is a public key hint,
the key's id: the hex SHA-256 of the raw public key. There is no certificate and no transparency log
entry, so nothing reaches the network; a bundle verifies offline with the org's public key, by lucy
or by a Sigstore verifier given the key and told to skip the log. Only the standard library's
crypto is used.

## The key

One Ed25519 key per org, made on first use and sealed in the org's vault under a name no credential
can take, so no gateway route can send it upstream and `lucy vault` never lists or removes it. Only
the org's gateway, the process that unlocked the vault, holds it: the daemon holds no key.

The gateway signs on two paths no route can be named, `/_lucy/proof/key` (GET, its key) and
`/_lucy/proof/sign` (POST, a signature), only for the daemon's proof capability (`proof/<org>`,
bound to the reserved route `_proof` and to no run, for two minutes, never given to a runner or a
Pilot), checked through `gateway.verify` like any capability; a refusal is recorded as
`gateway.denied`. It signs only a DSSE encoding of an in-toto statement, at most 64 KiB.

The daemon records a key (`proof.key`) the first time it signs, after it verifies the gateway's
signature, so the history holds exactly the keys that ever signed. The owner revokes one with `lucy proof key revoke <org> <id>` (`proof.revoke`, admin scope,
recorded as `proof.key_revoked`): it signs no new proof, the push gate holds every push while it is
the org's key, and every proof it signed fails verification from then on.

## Verified before merge

Before the Tower merges a pull request it asks for the merge gates (`tower.Proofs`, the daemon's
`proofs.MergeGates`), and the policy rule `merge.proof` holds the merge unless both pass, in every
posture and whatever the approvals:

| Gate | Passes when |
|---|---|
| `proof-verified` | lucy recorded a proof whose subject is the pull request's exact head, it verifies with a key the org recorded and has not revoked, and it is the proof of that org's Runway |
| `blocked-paths` | the diff the proof covers, from the run's base to the head, read again in the Runway's bare clone, touches no path the worker role blocks now |

So only the proof's head commit merges: a head that moved since the push has no proof and holds, a
pull request a Pilot or a person opened outside the push gate never merges through lucy, and a
revoked key's proofs hold every merge they would have allowed. The hold names the failed gate and
why, in lucy's words.

When the gates cannot be evaluated at all (a store read error, a missing Runway clone, or a final
diff git cannot read), the merge holds too, with the reason `merge gates unavailable: <error>` (the
error on one line), and the clearance records why (`task.clearance`'s `gates_unavailable`). An
earlier merge rule that decides first, such as red checks, keeps its own reason and schedules no
check. The Tower then checks the gates again on its own, without the owner: once one poll interval
after the first unavailable check, and once more two poll intervals after the second, timed from
the recorded events so a restart keeps the schedule. After `tower.MaxGateErrors` (3) unavailable
checks in a row it waits for new facts or the owner. Gates that ran and failed are never checked
again on their own: only new pull request facts or an approval decide the merge again.

## Commands

- `lucy proof show <org>/<run>`: the run's latest proof, and whether it verifies now.
- `lucy proof verify --org <org> <file>`: verifies a bundle offline against the org's recorded keys
  and prints what it proves.
- `lucy proof key ls <org>`: every key, and whether it is revoked.
- `lucy proof key revoke <org> <id> [<reason>]`: revokes one (owner only).

## Not yet

- TODO(LUCY-VAL-007): key rotation (m2). Until then a revoked key holds the org's pushes.
- TODO(LUCY-VAL-005): attaching the bundle to the pull request on a real forge.
