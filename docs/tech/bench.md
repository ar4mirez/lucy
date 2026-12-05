---
id: tech-bench
title: The validation benchmark
status: active
version: 10
owner: ar4mirez
requirements: [LUCY-VAL-008]
---

# The validation benchmark

Before lucy takes a task class over, its own pipeline is measured against no-mistakes' blocking
catches on past pull requests (LUCY-VAL-008, D4: "same quality is measured, not assumed"). The code
is `internal/bench`. It is shaped like shadow mode ([shadow](shadow.md)): an offline file, recorded
cases, replays, and a per-class report that gates takeover.

**Never acts.** The benchmark never pushes, opens a pull request, writes to a remote or touches a
repository's working copies. It reads commits only from lucy's own bare clone of the Runway's
repository, which it never fetches into for the benchmark (a fixture clone, or the pool's own fetch
through the gateway once takeover allows it).

## The file

The owner produces the file; lucy contains no exporter and fetches nothing. It is JSON Lines,
version 1, read through an allowlist (every field named and bounded; anything else, and any value
that looks like a credential, refuses the whole file, naming the line), at most 8 MiB, 1000 cases
and 50 catches a case. Each encoded line must fit within the 4 KiB scanner limit. A case line comes
before its catches:

```json
{"v":1,"type":"case","org":"acme","case":"pr-12","class":"bugfix","runway":"web","base":"<40 or 64 hex>","head":"<40 or 64 hex>","goal":"Handle failed logins","acceptance":"A failed login returns an error without panicking."}
{"v":1,"type":"catch","case":"pr-12","file":"internal/auth/login.go","line":42,"severity":"error","title":"nil deref on a failed login","blocking":true}
```

| Field | Meaning |
|---|---|
| `case` | the case's id: lower-case letters, digits, `.`, `_`, `-`, at most 64 |
| `class` | the task class takeover is decided by |
| `runway` | the Runway whose repository holds the commits |
| `base`, `head` | the pull request's base and head commits, in full |
| `goal`, `acceptance` | optional strings on the case line for the original task's goal and acceptance criteria, at most 1600 UTF-8 bytes each |
| `file`, `line` | where no-mistakes found it: a clean relative path, and a line (0 or absent for none) |
| `severity`, `title` | as no-mistakes named it (lower-case letters; at most 200 bytes) |
| `blocking` | whether it blocked the pull request: only blocking catches are matched |
| `kind` | optional, `correctness` (the default) or `judgment` |
| `check` | optional, `true` for a catch no-mistakes found by running the code (a failing build, test or lint); see below |

A **correctness** catch identifies a defect against the task's intent, acceptance criteria,
or a documented contract, or identifies an evident bug. A **judgment** catch asks the owner
to choose between acceptable alternatives, such as keeping a documented design limit or
accepting a simplification. A no-mistakes `ask-user` finding answered as a tradeoff is a
judgment catch. Apply the rubric to what the finding establishes, since an `ask-user`
finding can also establish a defect and ask the owner how to fix it.

A check catch is recorded with its case, but lucy measures it only by running the Runway's
lucy-check stages on the case, which a bench run does not do yet. Until it does, a blocking check
catch is listed as missed with `(not measurable until check stages run in bench)`. A blocking
correctness catch that needs check stages closes its class's takeover gate at any caught share.

## Import

`lucy bench import <file>` checks the file and sends each case to the daemon (`bench.import`,
admin scope), which checks it again and records it (`bench.imported` on `bench/<org>`). Re-importing
the same case can update its goal, acceptance criteria or catch kinds. Omitted and empty task
strings preserve previously recorded text. An omitted kind means `correctness` on each import.
An identical import changes nothing. Changes to an existing case's class, Runway, commits or
other catch fields require a new case id. New cases require an admitted Airspace, a configured
Runway and commits present in lucy's clone.
`lucy bench ls [--org <org>]` lists the cases (`bench.list`).

## Replay

`lucy bench run [--org <org>] [--class <class>] [--limit <n>] [--retry-failed]` (`bench.run`,
admin scope) queues each case this lucy has not replayed in its current contents, or whose replay
failed for a passing reason (at most 50 a call), and replays them in the daemon's background, one
at a time, since a model call outlasts an API call. A case already queued or under replay is not
queued again:

- **The review.** The Runway's `lucy-review` binding reviews the change from `base` to `head`, with
  the docs check when it has one ([check](check.md#review)): the same context pack, sanitized, the
  same gateway, the same daily token budget, recorded as a review of the run `bench/<case>`. The
  pack puts the imported goal and acceptance criteria first when supplied, before the diff, full
  changed files and bounded references to unchanged files. Without a goal it uses a generic
  request to review the change as it stands.
- **The public-text lint** of the case's commit messages ([public text](public-text.md)).
- **Where.** Only lucy's own bare clone of the Runway's repository, at the case's commits: nothing
  is fetched, pushed, opened or written to a working copy.

Each replay is recorded once (`bench.replayed`): the review's findings, the lint's, the model and
whether it is of the implementer's family, or why it failed. A replay that cannot run is recorded
as failed, so the case is not comparable, with its failure's kind:

- **transient**: the org's daily model token budget is spent; the gateway or the model was
  unavailable (the call could not connect or timed out, or it answered 5xx or 429); the Runway's
  clone is not ready yet. The next `lucy bench run` replays the case again; a spent budget only
  records another transient failure, without a model call.
- **deterministic**: the case itself does not replay: no `lucy-review` binding for the Runway, a
  commit the clone does not hold, a context pack that cannot be built, a model answer still invalid
  after a retry, or commit messages that cannot be read. Only `lucy bench run --retry-failed`
  replays it again.

An update to the goal or acceptance criteria makes a case pending again. A kind-only update
rescores any current replay. A new replay engine, a transient failure on the next run, or
`--retry-failed` also makes a case eligible to replay.
`lucy bench ls` shows each case's replay status and the reason for any failure.

## Report

`lucy bench report [--org <org>] [--json]` (`bench.report`) matches each replayed case's blocking catches
with the blockers lucy reported (`internal/bench/match.go`):

- **Caught.** A blocking catch is caught by a blocker lucy reported on the same file within 10
  lines of it, or anywhere in the file when either names no line. Majors and minors never catch.
  lucy's path is cleaned first: a leading `./`, or a diff header's `a/` or `b/` when the rest names
  the catch's file, does not count.
- **Extra.** Each of lucy's blockers that caught no catch is an extra, never a miss: counted, and
  listed (up to 20, as `case file:line title`).
- **Per org and task class.** The report shows case counts, correctness blockers caught and
  missed, extras, and replays by a reviewer of the implementer's family. It lists up to 20
  correctness misses as `case file:line title` and counts how many of those misses are check
  catches (`unmeasurable`, see [the file](#the-file)). Blocking judgments have separate
  caught and missed counts and lists (up to 20 entries per list).
- **Matching.** A class matches only when every case replayed (none failed, none pending), its
  replayed cases hold at least one correctness blocker, and every correctness blocker was caught.

## Takeover gate

A task class may be taken over only when its org's takeover gate is open for it
(`internal/bench/gate.go`):

- **Every case replayed:** none of the class's cases failed to replay or is pending.
- **Caught share:** at least `caughtPercent` of its correctness blockers were caught (100 by default).
- **Minimum caught:** at least `minCaught` correctness blockers were caught (3 by default).

Judgment catches are informational. A missed judgment leaves the gate verdict unchanged, and
a caught judgment contributes zero toward the minimum.

Each org sets its gate in its Airspace, as `spec.bench`:

```yaml
spec:
  bench:
    caughtPercent: 100
    minCaught: 3
```

The daemon records the gate in force for each org (`bench.gate_set`, the default included) when it
starts and on each reload that changes it. `lucy bench report` lists each org's recorded gate and,
per class, whether the gate is open and why not. `bench.Open` gives the same verdict from the
recorded cases, replays and gate; `lucy takeover` checks the same before it takes a class over
([takeover](takeover.md)).

## Not yet

- TODO(LUCY-VAL-008): lucy-check stages in a bench run. Running past pull requests' code needs runs
  with an OS boundary of their own, which m1 slice 18 built for container runs; this is m1 step 12b,
  scheduled right after it. It is planned as a runner task of its own: the case's head in a worktree
  slot, the same placement and scrubbed environment as a real run, no Pilot. It runs only for a case whose line
  says `"checks": true` and only when `lucy bench run --checks` asks, so a file alone never starts
  code. A blocking check catch then counts as caught when a hard stage failed at the case's head.
