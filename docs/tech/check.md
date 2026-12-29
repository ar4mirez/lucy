---
id: tech-check
title: lucy check
status: active
version: 37
owner: ar4mirez
requirements: [LUCY-VAL-001, LUCY-VAL-006, LUCY-SPEC-016, LUCY-VAL-002, LUCY-VAL-005, LUCY-VAL-003, LUCY-SEC-008, LUCY-VAL-004, LUCY-VAL-007, LUCY-VAL-011]
---

# lucy check

`lucy check <org>/<runway> [<dir>]` runs a Runway's build, test and lint, and any other stage its
config names, as plain processes in a git work tree: no agent drives them (LUCY-VAL-001, decision
record [D4](../decisions/D4-lean-validation.md)). The code is `internal/check`.

## Config

A Runway's checks are an ai-sdlc AdapterBinding (LUCY-SPEC-016) in its org's namespace, interface
`CodeAnalysis`, type `lucy-check`, version 1.x:

```yaml
apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: { name: web-checks, namespace: acme }
spec:
  interface: CodeAnalysis
  type: lucy-check
  version: 1.0.0
  config:
    runway: web
    stages:
      - { name: build, run: [go, build, ./...] }
      - { name: test, run: [go, test, ./...], timeout: 20m }
      - { name: lint, run: [golangci-lint, run], enforcement: soft }
```

| Field | Value |
|---|---|
| `runway` | the Runway, in the binding's namespace |
| `stages[].name` | `[a-z0-9][a-z0-9-]{0,31}`, once per binding |
| `stages[].run` | the program and its arguments: a list of 1 to 64 strings, never a shell string |
| `stages[].timeout` | a whole number of seconds, written as a duration (`90s`, `20m`), up to `1h`; `10m` when left out |
| `stages[].enforcement` | `hard` (a failure fails the check; the default) or `soft` (reported only; skipped at the [light check level](resource-policy.md#checks-and-sessions)) |
| `stages[].kind` | `sast` or `dependencies`: the project's SAST or dependency scan, always hard; the push gate needs one of each (LUCY-SEC-008) |

At most 16 stages. The config is read through an allowlist: any other key, a run that is a single
command line, a stage named twice or a value out of bounds (a timeout of `500ms` included) refuses
the binding, and the daemon logs why. A refused binding is not used. A Runway named by more than
one lucy-check binding, read or refused, uses none of them. A Runway with no checks has none to
pass, so its pull requests wait for the owner rather than being pushed unchecked.

Each lucy-check binding gets a `Checks` condition in the config's statuses, recorded with the
resources at start and on each applied reload, and shown by `lucy config status`: `True`,
`Applied` for a binding in use; `False`, `Refused` with the reason for a refused one; `False`,
`Conflict` naming the other bindings for each binding of a Runway with more than one.

## Run

Each stage runs in the work tree, in its own process group, stopped with all its processes when
its timeout runs out. It gets only `PATH`, `HOME`, `USER`, `LOGNAME`, `LANG`, `LC_ALL`, `LC_CTYPE`,
`TERM`, `TZ` and `TMPDIR` from its caller's environment: no token, no gateway socket, no SSH agent,
no cloud or forge setting. A check in an org's container gets, in place of the container's, a
`HOME`, `TMPDIR` and caches of its own, new and empty, removed with its checkout. Container
checks keep the image's fixed berth egress proxy settings when present so downloads pass through
the same firewall as the Pilot. [Sandbox](sandbox.md)

Every stage runs, so one check shows every failure. Only failures are
shown: the stage, its exit status (or that it timed out or could not start) and its output as an
excerpt of at most 40 lines and 4096 bytes of valid UTF-8, with its tabs as spaces: the lines
that say what failed (go test's `--- FAIL` lines with their messages and `FAIL` lines, a panic and
its first frames, and other `FAIL`, `FAILED` and `fatal error:` lines), found as the output goes
by, then its end. The failing lines come first, under `[lucy check: the failing lines]`, only
when the end does not already show them, and the end follows under `[lucy check: the end of the
output]`, so a failure above the end is never hidden. The same excerpt goes to the Pilot in a fix
round; an event's text, which is shorter, keeps the first half for the failing lines and the rest
for the end. `lucy check` exits 1 when a hard stage
failed, and also when the daemon refuses to keep the results, after showing the failures. An
interrupt stops the running stage with all its processes.

## Cache

A stage's result is kept by its key, the SHA-256 of the work tree's git tree hash and the stage's
config hash (LUCY-VAL-006). The tree hash covers the whole work tree, whatever subdirectory
`lucy check` runs from: tracked and untracked files, ignored ones left out, but a tracked file kept
even when an ignore pattern matches it. It is computed from the top of the work tree through a
fresh, empty throwaway index: `git add -A`, then a forced add of the tracked files the work tree
still has, as the work tree's own index lists them, then `git write-tree`. With no stat data in that
index, git hashes every file's content, so a racy timestamp or an assume-unchanged or skip-worktree
flag cannot hide a change; the work tree's own index is only read, never written.

A nested repository is in the tree hash only by its gitlink, the commit it records. A registered
submodule (named in `.gitmodules`, its gitlink in the work tree's own index) that is clean is
covered by it, so caching stays as it is. Any other gitlink the hash holds is not covered: a dirty submodule (uncommitted or untracked changes,
or checked out at another commit than its gitlink, as `git status` reports it), or a nested
repository that is not a registered submodule, such as a dependency cloned into `./lib`, or one
named in `.gitmodules` whose gitlink is not in the index (after `git rm --cached`). While any
is uncovered the cache is bypassed for the whole run: nothing is looked up or kept, every stage
runs, and `lucy check` prints why, as `cache bypassed: dirty submodule <path>`,
`cache bypassed: nested repository <path> is not a registered submodule` or
`cache bypassed: nested repository <path> is a registered submodule not in the index`. `check.Uncovered` lists
them, so the push gate (PR 3) can refuse to push while any is uncovered. The
same stage on the same tree is not run again: its kept pass is reused. A fail is kept as the
record of what ran, but never reused: the stage runs again, so a flaky stage can pass on the same
tree, and its new result replaces the fail. A timeout or a stage that could not start is never kept. Results are recorded as
`check.stage_ran` on the org's `check/<org>` stream, by whoever ran them (`checks.record`); the
daemon keeps only a pass or a fail, for a stage the Runway's checks name with that exact config,
its key matching its tree and config. `checks.lookup` returns kept results with who recorded them,
so a later gate can trust only the results the runner recorded.

## After a Pilot's turn

The runner runs the same checks itself (LUCY-VAL-002). When a Pilot's session ends a turn well, the
runner runs its Runway's checks in the run's work tree, with the run's own environment scrubbed the
same way, and keeps the results through the daemon. When they pass, the session ends and the run is
done. When a hard stage fails, the runner sends each failing stage and the end of its output back
to the same warm session as a new turn, and checks again when that turn ends: at most two fix
rounds. When the checks still fail after the second, the session ends and the run finishes
`needs_owner` with the need `checks_failed`: nothing is pushed, and the Tower asks the owner, in
its own words, what next; the owner's answer starts a new Pilot on the flight, which gets two fix
rounds of its own and starts from the earlier run's last commit, told what the owner answered
([a retry continues the work](retry.md)). A Runway without checks, or a run whose work tree is not the top of its own
repository checkout (a scratch directory, even one inside some other work tree), ends as before,
with a note in the run's events.

When the checks cannot run at all (the Runway's checks unreachable through the daemon, a cache
lookup that fails, the tree not hashed, or the failures not sent back to the session), that is
never `checks_failed` and uses no fix round. The runner tries that step again with the same
backoff as a Pilot's start retries, at most five times, until the run is stopped. When it still
cannot, the session ends and the run finishes `needs_owner` with the need `checks_unavailable`
and the reason `checks could not run: <error>`; the Tower asks the owner, in its own words, and
the answer starts a new Pilot on the earlier run's work.

For either need the run's displayed reason is the need itself, never runner text. The Tower's
question points the owner at the run's events, with the exact command to read them:
`lucy events --run <org>/<run>`, for example `lucy events --run acme/f1#2`, which prints each
event's kind and text, escaped as untrusted. Each time the checks
fail, every failing hard stage is there as an output event: how it failed and the end of its output
(the event kept to 1 KiB, tool output, not instructions), next to lucy's note of the fix round. When the
checks could not run, lucy's note there says why.

## Push

A Pilot commits on the run's branch and ends its turn (LUCY-VAL-005). The host runner delivers
the push and the Tower opens the pull request. After the checks, the runner asks the daemon's push
gate to clear the work tree's HEAD (`push.request`), named as a full object id: anything but 40 or
64 lowercase hex digits is refused before git sees it. The daemon checks every gate itself, on the
run's own worktree slot and its own records, never on what a runner or Pilot says:

| Gate | Passes when |
|---|---|
| `checks-configured` | the Runway has a lucy-check binding |
| `scans-configured` | its stages hold one of kind `sast` and one of kind `dependencies`, so the scans cannot be configured away |
| `tree-exact` | the commit is the slot's HEAD, and the work tree's hash is exactly the commit's tree |
| `checks-passed` | every hard stage has a kept pass on that tree that a runner recorded under its lease (`checks.record` with runner, run and fence); a result `lucy check` recorded does not count |
| `tree-covered` | `check.Uncovered` is empty: no dirty submodule, unregistered nested repository or unstaged gitlink |
| `public-text` | the commit messages and the pull request's title and body pass the public-text lint ([public text](public-text.md)) |
| `review-passed` | a review the daemon recorded of the exact commit ran and found no blocker ([review](#review)) |
| `blocked-paths` | the diff from the run's base touches no path the worker role's AgentRole blocks, so a write made through the shell to a protected path fails |
| `own-branch` | the target is the run's own branch, never the base or the default branch |
| `fast-forward` | the commit descends from the run's base and, for GitHub, from the last fetched tip of the run's branch if it exists |
| `takeover-gate` | the [takeover gate](takeover-gate.md) allows the Runway's remote for the run's flight (a local fixture always; a real remote only in a class lucy holds or has suspended, at the recorded remote), and a container run's Pilot proved its placement |
| `proof-signable` | the org's gateway can sign the push's proof with a key the owner has not revoked ([proof](proof.md)) |

The push policy decision (kind `push`, only the daemon's) is recorded with every gate's result. A
cleared decision clears the push on the run (`run.push_cleared`) only once its signed proof is
recorded. For GitHub, the decision returns a one-shot capability and the expected remote tip
(or the null object ID for a new branch). A stale tip is refused by receive-pack upstream. The
runner pushes the cleared commit using an explicit refspec without force, then reports the result
to the broker. The broker accepts only the commit cleared under that lease. See [proofs](proof.md)
and [cleared Git pushes](gateway.md#cleared-git-pushes).

The Tower receives the sequence from `run.push_cleared` in the runtime's `PilotReport` and
passes it to the forge when opening the pull request. It polls the forge for the pull request's
checks. See [the forge client](forge.md).

When a gate fails or Git cannot confirm the push, the run ends `needs_owner` with the need
`push_held`. The run's events name each failing gate and its reason. The Tower asks
the owner in its own words; the owner's answer starts a new Pilot on the earlier run's work. The one exception is a
`public-text` finding only in the run's commit messages, which goes back to the Pilot within the fix
rounds first ([public text](public-text.md)). A run with no repository
checkout pushes nothing and ends done with no pull request. A run whose leased worktree is no longer
a top-level checkout (its `.git` damaged or deleted) is never done: it ends `push_held` with the
reason `worktree damaged: <what>`. A pull request a Pilot reports (`lucy:pr=<n>`) is never trusted:
the runner ignores it and notes it in the run's events, and `runner.finish` refuses any `pr`.

## Review

The daemon reviews a run's commit before it is pushed (LUCY-VAL-003, LUCY-SEC-008), never the runner
or the Pilot, so the result cannot be forged. A Runway's reviewer is a CodeAnalysis AdapterBinding of
type `lucy-review` (`internal/review`): the org's gateway route for model calls, the model and its
family, a daily token budget, security-sensitive path globs, a context cap and, optionally, its
[documented surfaces](#docs-check), read through the same allowlist as lucy-check. Once the checks pass, the runner asks for the review (`review.request`)
and waits for it (`review.status`), asking again when a daemon restart lost it; a refused request
is not retried. The daemon reviews in the background and records `review.completed`.
A refresh can get a narrower scope, or reuse a recorded verdict; see
[what the model reviews](refresh.md#what-the-model-reviews).

- **Context pack.** The reviewer judges the commit against the flight's full goal and acceptance
  criteria, which appear before the code. After those sections, the daemon spends the context
  budget (200,000 bytes by default) on complete diff hunks, linked passages at the commit, full
  changed files or regions of those that do not fit, then referenced unchanged files. Changed
  paths are processed in lexical order.
  `review.completed` records full changed paths, diff paths without a full copy, paths with
  linked passages (`linked`), and referenced unchanged paths, at most 100 per list with a count of
  the rest. A bench replay links to that record. Repository agent instructions and omission notices
  use any space left. If the task sections alone exceed a custom cap, they stay intact and take all
  the space.
  - A repository-relative path in the redacted goal or acceptance can link to a short passage. Use
    `path:line` or `path#Lline` for up to 12 lines on either side. A range (`path:start-end` or
    `path#Lstart-Lend`) starts at its first line and runs to its last, up to 13 lines;
    `path:line:column` starts at the cited line and runs up to 12 lines past it.
    Use `path.md#heading-slug` for a Markdown section starting at a hash-prefixed heading, or a
    bare path for its first 25 lines. A bare path to a changed file adds no passage, since the
    pack holds that file in full or as diff hunks; located links to changed files are kept.
    Located links come first, followed by bare paths, with acceptance before goal in each group.
    Passages use up to 2,400 text bytes each, eight passages, and 12,000 rendered bytes total
    from the space left after diff hunks. The scan reads at most 32 Git blobs or 2,000,000 bytes.
    Unknown paths or locators, symlinks, binary and secret-like files are skipped.
  - A changed source file that does not fit whole still shows regions with their line numbers:
    for Go, the declarations holding a change, the file's functions they name, and the functions
    that build the file's own types which those take; for other files, or Go that does not parse,
    20 lines around each change. A function too large to fit is shown that way too. Room for
    regions is held before any whole file takes it, up to 16,000 rendered bytes per file and
    96,000 in total, shared when files want more. Documents, tests and lock files get none. The
    region scan reads at most 2,000,000 bytes.
  - References are limited to eight files and 32,000 rendered bytes within the shared budget.
    The daemon looks for repository-relative and document-relative paths in changed documents,
    Go functions and methods named in the retained hunks within the same directory or an imported
    package in the root Go module, and other files in the changed Go packages, in that order.
    Paths within each group are ordered lexically. The reference scan reads up to 128 additional
    Git blobs or 2,000,000 bytes, whichever limit it reaches first.
  - Every section is fenced as untrusted data and uses the same redaction as policy records.
    Secret-like files (`.env*`, `*.pem`, `*.key`, `id_*` and the like) stay out of the pack's code.
    The omission notice names them when it fits.
- **Security lens.** When the diff touches a security-sensitive path (built-in: auth, crypto, secrets,
  CI workflows, dependency manifests and lockfiles, Dockerfiles, policies; plus the binding's; and
  every secret-like file, though its text stays out of the pack), the
  prompt adds injection, secrets in code, authorisation, unsafe deserialisation, weakened
  cryptography and supply-chain risks, each a blocker.
- **Model call.** Only through the org's credential gateway, with a short-lived capability bound to
  the review route; the daemon holds no key. Its tokens count with the supervisor's under the org's
  daily budget; a spent budget fails the review, to the owner, and never skips it.
- **Failure trace.** Before rating severity, the reviewer maps mandatory acceptance criteria to
  changed behavior and traces a concrete failure through a caller or sibling entry point to its
  observable result. When relevant, it checks failures right after a reservation, clocks or error
  mappings across boundaries, and behavior that contradicts docs. Each blocker or major names the
  violated rule or cites the contract site and gives the consequence in one or two sentences. It
  sets `line` to the changed line in the head commit, or the nearest verified causal line, and cites
  the contract site in `detail`.
- **Severity.** The review prompt and the findings schema share one rubric. A `blocker` is a
  source-supported, reachable regression in a required path, a violation of an explicit acceptance
  or scope rule, or a published contract materially contradicted by behavior. A security or policy
  boundary mismatch also blocks when a check, allowlist, or guard evaluates one representation of
  an input but the system uses or forwards another, such as after normalization or decoding,
  letting a disallowed action through. That includes a guard that inspects the incoming or
  worker-side value while the system forwards a rewritten, prefixed, joined, or route-mapped value,
  such as a path under a configured upstream base; it blocks even when reaching it depends on an
  ordinary supported configuration. Dropping or cutting short output, data, or events that a
  feature's published contract or documented field semantics promise also blocks when it happens on
  a reachable normal path, not only a crash or error path, even when a later fix is possible.
  Blocker findings state the violated rule and concrete consequence. A `major` issue is material and
  can safely be fixed after delivery. A `minor` issue is localized and low impact. The choice of remedy has no
  bearing on whether a defect blocks. Optional tradeoffs remain judgment calls.
- **Findings.** The reviewer model must support Anthropic Messages JSON-schema output. The daemon
  validates the returned `{"findings": [{severity, file, line, title, detail}]}` object locally:
  every field present, no others, a `blocker`, `major` or `minor` severity, a nonnegative line and
  at most 50 findings. An empty `findings` array is valid. Each finding needs a nonblank `file`,
  `title` and `detail` within their size limits. The schema pattern `^[\s\S]+$` requires at least
  one character per field, and the parser rejects whitespace-only text after truncating to those
  limits. It also rejects a title or detail that consists solely of `placeholder`, `todo`, `tbd`,
  `n/a`, `x`, `lorem ipsum`, `...` or `…` after trimming and ignoring case. The file is trimmed
  and cleaned first, so `./a.go`, `dir/` and `a//b.go` are accepted. It is rejected when it is
  absolute, escapes the repository through `..`, or is a one-character path the
  review pack does not list as changed or referenced. An invalid answer gets one retry if budget
  remains, and the retry prompt names the rule the first answer broke. Both calls count toward the budget, and a
  second invalid answer is recorded as a failed review. A reviewer of the implementer's family
  (Claude Code's: `anthropic`) is allowed and recorded as same-family. The run stores reviewer text
  as data in its events and gives it to the Pilot only inside a fix-round message.
- **Outcome.** No blocker: the push gate's `review-passed` passes. Blockers go back to the same warm
  session within the same two fix rounds as check failures; after them the run ends `needs_owner`
  with `review_failed`, and nothing is pushed. When the review could not run (a spent token
  budget, a failed call, a review that did not finish), the work passed `lucy check` and nothing
  says it is wrong, so the run ends `needs_owner` with `review_unavailable` instead, and the work
  is kept ([a retry continues the work](retry.md)). A Runway without
  a reviewer fails the gate, and its work waits for the owner.

## A retry continues the work

The owner's answer after a run ends `needs_owner` starts the next run from the earlier run's last
commit, told what the owner said; after `review_unavailable` it starts a review-only run, with no
new Pilot. [A retry continues the work](retry.md) has the details.

## Docs check

The docs check (LUCY-VAL-004) is part of the review: it asks whether the change made a documented
surface's documents wrong or incomplete. A Runway declares its surfaces on its `lucy-review`
binding, under `docs`:

| Key | Meaning |
|---|---|
| `docs.model` | a cheaper model, on the binding's gateway route |
| `docs.surfaces[].name` | the surface's short name, unique in the binding |
| `docs.surfaces[].paths` | globs, from the repository's root, of the code the surface's documents describe |
| `docs.surfaces[].docs` | globs of those documents |
| `docs.surfaces[].enforcement` | `hard` (the default): stale documents are blockers; `soft`: recorded as minor findings, never blocking |

- **When it runs.** Only when the diff touches a surface's `paths`, after the review's own call
  succeeded. A [refresh review](refresh.md#what-the-model-reviews) checks only the surfaces the
  refresh itself changed. Otherwise the review's record says it was skipped, and why.
- **What it sees.** For each touched surface, the diff of its code and its documents' text at the
  commit (so a change that also updated them is still checked), redacted, secret-like files only
  named, fenced as untrusted data, within the binding's context cap.
- **What it answers.** One JSON object, `{"stale": [{surface, doc, section, why}]}`, each naming a
  checked surface and one of its documents; anything else fails the review.
- **Outcome.** Each stale document becomes a finding of the same review record (`review.completed`):
  a blocker for a hard surface, which goes back to the Pilot within the same two fix rounds, and a
  minor finding for a soft one. Its tokens count under the org's daily budget (tier `docs`); a
  budget spent before it fails the review to the owner, as a failed docs call does.
