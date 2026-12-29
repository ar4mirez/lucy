---
id: tech-policy
title: "lucy: the policy engine"
status: active
version: 18
owner: ar4mirez
requirements: [LUCY-POL-001, LUCY-POL-002, LUCY-POL-003, LUCY-POL-004, LUCY-POL-006, LUCY-POL-007, LUCY-SBX-003]
---

# lucy: the policy engine

Section 5 of the [technical specification](../../TECH.md), split out by area to keep TECH.md under
the size cap.

"LLM proposes, policy disposes" (LUCY-POL-001): models and agents only request; deterministic Go in
`internal/policy` decides every privileged action. No policy language is embedded: the rules are a
small Go table, and the spec model's `AutonomyPolicy` and `QualityGate` resources (m1,
LUCY-SPEC-010) feed them data, not code.

- **Request.** Actor (id, role, org: set by the daemon from the authenticated caller), kind (`read`,
  `write`, `merge`, `delete`, `force_push`, `branch_delete`, `history_rewrite`, `credential_use`,
  `exec`, `fetch`, `fixture_git`, `container`, `push`, `reopen`, `update_branch`, `prove`.
  The default rule denies `exec` and `fetch`. A `container` request names
  the operation on the org's container, `up`, `restart` or `down`, as its resource; a `push`, only
  the daemon's, names the run's own branch and is cleared only when every push gate the daemon
  checked passed, never onto the base or default branch: see [check](check.md#push), LUCY-VAL-005;
  a `reopen`, only the daemon's, names an issue, such as `#12`, its flight's merge closed: see
  [closing](closing.md); an `update_branch`, only the daemon's, names a holder flight's pull
  request, such as `pr/7`: see [merge](merge.md#holder-flights); a `prove`, only the daemon's, names
  a validation run's commit and is cleared only when every gate about the commit passed: see
  [proof](proof.md). The target names the org, project and resource. Inputs each have a source
  (`owner`, `config`, `daemon`,
  `task` are trusted; `agent`, `tool_output`, `repo_content`, `issue`, `pr_body`, `pr_comment`,
  `web`, `email` are not). The requester never sets trust (LUCY-POL-004).
- **Facts.** What the daemon knows from trusted sources: posture (owner by default; the
  project's, from the AutonomyPolicy level its Runway names, tightened by the Flight's: see
  `internal/autonomy`, LUCY-POL-005), check state,
  unreported required checks, fixed-list categories, a PR's head SHA, base ref and base SHA, the
  credential's scope, default branch, home, declared roots, the symlink-resolved delete target, the
  sessions live in an org's container (listed, sorted, and whether the daemon could list them), a
  push's gates (each named, passed or not, and why), the closing issues (for a merge, those it
  would close that its flight does not name; for a reopen, those the flight's merge closed that it
  did not name) and owner approvals. Approvals come only from decision records and name two digests: the action's
  (`action_sha256`, over actor, kind, target), so one cannot be reused for another action, and the
  bound facts' (`facts_sha256`, the SHA-256 of `{"kind":..., "facts":{...}}` holding a merge's head
  SHA, base ref and base SHA, a delete's resolved path, a credential use's scope, or the default
  branch for force-push, branch delete and history rewrite, or the live sessions for a container
  operation), so an approval lapses when those
  change: a matching approval made under other facts is a deny, not an escalation (LUCY-POL-002,
  rule set version 2; version 3 renamed the outcomes, roles and postures to the glossary's terms;
  version 4 only annotated two names for the static analyser; version 5 added `exec` and `fetch`; version 6 added `container`; version 7 added `role.blocked-paths`; version 8 added `push` and its rules `push.role`, `push.branch` and `push.gates`; version 9 added the push gates `scans-configured` and `review-passed`; version 10 added `proof-signable`; version 11 added `merge.proof`; version 12 added the push gate `public-text`; version 13 added `reopen` and its rule `reopen.daemon`, and names the closing issues in `merge.closing-refs`; version 14 added `push.delivery`: a research run, whose flight delivers a report, is never cleared to push, on the facts' `research`; version 15 added `update_branch` and its rule `update_branch.adopted`: only the daemon updates a pull request's branch, only a holder flight's (`adopted`), at a known head; version 16 added `prove` and its rule `prove.gates`: only the daemon signs a proof with no push, only of a validation run's commit, on every gate about the commit, and `push.delivery` refuses a validation run's push; version 17 added `fixture_git` and its rule `fixture.git`; version 18 added `merge.takeover` and the facts' `takeover`, the [takeover gate](takeover-gate.md)'s answer; version 19 added `exec.own-container` and the facts' `placed_org` and `ship`, and lets a shell command hold newlines and tabs).
- **Rules, in order; the first with an opinion decides:** `request.valid`, `facts.valid`,
  `org.isolation` (an org-bound role acts only in its org), `taint.trusted-basis` (a privileged
  request needs a trusted input), `role.blocked-paths` (a Pilot's file write or delete of a path
  the actor role's AgentRole blocks is denied: the facts' `blocked_paths` globs, relative to
  `work_root`, the run's checkout, matched ignoring case by `pathguard.MatchGlob`; `**` matches any
  number of segments; a shell command is an exec request, which `exec.own-container` decides, and is not
  checked against them), `read.in-org`, `write.worker-only`, `fixture.git`, `credential.gateway-only`,
  `merge.role`, `merge.head-known` (deny when the PR's head SHA is unknown), `merge.checks-green` (never red, pending, unknown or with a required check
  unreported), `merge.closing-refs` (denies a pull request that would close an issue its flight does not name, naming them: [closing](closing.md)), `merge.takeover` (denies a merge without the takeover gate's word that lucy holds the flight's class there: [takeover gate](takeover-gate.md)), `merge.proof` (holds without lucy's verified proof of the exact head and a diff with no blocked path), `merge.fixed-list` (needs the owner's approval, then lets
  the posture decide, so a client-posture fixed-list merge needs both the owner's approval and
  the relayed client confirmation), `merge.posture`, `destructive.role`, `delete.path-guard`,
  `delete.scratch` (cleared), `delete.project` (owner), `git.default-branch` (denied; the target
  must be a plain branch name by git check-ref-format rules and is compared case-insensitively),
  `git.owner`, `container.role` (only the owner and the daemon start, restart or stop an org's
  container), `container.live-sessions` (denied when the live sessions are unknown, cleared when
  there are none, else the owner's confirmation of exactly those sessions:
  [sandbox](sandbox.md), LUCY-SBX-003), `reopen.daemon` (only the daemon reopens an issue, and only one its flight's merge closed unintended), `update_branch.adopted` (only the daemon updates a pull request's branch, only a holder flight's, at a known head), `prove.gates` (only the daemon signs a proof with no push, only of a validation run's commit, on every gate about the commit), `exec.own-container` ([below](#shell-commands)) and `default.deny`.
- **Decision** (a clearance). `cleared`, `denied` or `holding` (waiting on the owner), with the
  rule, a reason, every approval it rested on (`approvals_used`, in the order the rules used them;
  empty unless cleared), whether any input was untrusted, and the rule set's version and SHA-256 (LUCY-POL-006). The hash
  covers every non-test source file of `internal/policy` (embedded, in sorted order) and the path
  guard's version;
  `internal/policy/testdata/ruleset.sum` records each version's hash and a test refuses a changed
  rule set under an old version. `Evaluate` is pure; a panic, an unknown outcome or facts the
  daemon could not gather are denied under `engine.error`.
- **Recording.** `policy.evaluate` appends a `policy.decision` event (stream `policy`) before it
  returns the decision; an unrecorded decision is never returned (LUCY-POL-003). An `exec` or
  `fetch` resource is recorded redacted (see SECURITY.md, Audit and log data). A `fixture_git`
  resource is recorded by digest only.
  `policy.decisions` pages them. TODO(LUCY-POL-001): the privileged executors of m1 (merge, delete,
  push, the gateway) call the engine and act only on a recorded clearance.
- **Path guard** (`internal/pathguard`, LUCY-POL-007): refuses `/`, `$HOME` and its ancestors, the
  roots themselves, relative paths, `.`, `..` and empty components, control, invisible and
  lookalike characters, and anything not strictly inside a declared root, checking both the
  requested spelling and the symlink-resolved path; roots that are `/`, home or contain home are
  refused when declared. A delete inside the task's scratch root is cleared; inside a project it
  needs the owner. Its delete executor, `Guard.RemoveAll`, takes every recursive delete lucy
  makes (LUCY-SEC-005); SECURITY.md (Deletes) owns how it deletes and the inventory of deletes.

The [resource policy](resource-policy.md) governs dispatch and session budgets with the lease transaction.

### Shell commands

`exec.own-container` clears an `exec` request only for a worker whose run is a ship flight's
(`ship`, never `research` or `validation`) and whose Pilot the daemon proved placed, under the
current lease, in the container of the org the request is on (`placed_org`, from `run.placed`:
[sandbox](sandbox.md)). The broker sets those facts from the run's own record. A missing or
different fact leaves the request to `default.deny`, so a host run, an unproven container run, a
research or holder run, the owner and every other actor are refused. No rule allows `fetch`. A
command may hold newlines and tabs; any other control or invisible character, such as a carriage
return, an escape or a bidirectional override, is `request.valid`'s deny. SECURITY.md (Pilot
isolation) says what such a shell reaches.

### Fixture staging and commits

Rule set version 17 adds `fixture.git`. The daemon clears a `fixture_git` request only for a
worker holding a ready host checkout of an explicit local fixture. The runner recognizes a single
literal file in `git add -- <relative file>` or a literal message in `git commit -m '<message>'`.
Staging respects the worker's blocked paths and refuses symlinks, Git metadata and paths outside
the checkout. The runner records a clearance before using fixed Git arguments to stage the file
or commit the index on the leased branch. Its staging and commit creation use a separate Git
configuration. Hooks, fsmonitor and signing are disabled. The harness receives the operation's
result and its original Bash call is denied. Delivery still requires the [push gate](check.md#push).
