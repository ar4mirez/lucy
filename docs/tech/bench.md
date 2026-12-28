---
id: tech-bench
title: The validation benchmark
status: active
version: 12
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
and 50 catches a case. Each encoded line must fit within the 4 KiB scanner limit, and each
assembled case must fit within 60 KiB. A case line comes before its catches and adjudications.

```json
{"v":1,"type":"case","org":"acme","case":"pr-12","class":"bugfix","runway":"web","base":"<40 or 64 hex>","head":"<40 or 64 hex>","goal":"Handle failed logins","acceptance":"A failed login returns an error without panicking."}
{"v":1,"type":"catch","case":"pr-12","file":"internal/auth/login.go","line":42,"severity":"error","title":"nil deref on a failed login","blocking":true,"key":"failed-login","anchors":[{"file":"internal/auth/login.go","line":40,"end_line":44},{"file":"internal/auth/handler.go","line":36}]}
{"v":1,"type":"adjudication","case":"pr-12","head":"<same full head>","catch_key":"failed-login","review_seq":73,"finding":2,"verdict":"same-issue","reason":"Both identify the nil session dereference after failed authentication."}
```

| Field | Meaning |
|---|---|
| `case` | the case's id: lower-case letters, digits, `.`, `_`, `-`, at most 64 |
| `class` | the task class takeover is decided by |
| `runway` | the Runway whose repository holds the commits |
| `base`, `head` | the pull request's base and head commits, in full |
| `goal`, `acceptance` | optional strings on the case line for the original task's goal and acceptance criteria, at most 1600 UTF-8 bytes each |
| `file`, `line` | native no-mistakes anchor, kept as provenance: a clean relative path and a line (0 or absent for none) |
| `severity`, `title` | as no-mistakes named it (lower-case letters; at most 200 bytes) |
| `blocking` | whether the source pipeline gated delivery on the catch |
| `kind` | optional, `correctness` (the default) or `judgment` |
| `check` | optional, `true` for a catch no-mistakes found by running the code (a failing build, test or lint); see below |
| `key` | optional stable issue identifier, unique within the case and following the case ID syntax |
| `anchors` | optional list of up to four verified scoring sites on the reviewed head, primary first. Each has a clean relative `file`, a positive `line` and an optional inclusive `end_line`. Supply the complete list when overriding the native anchor. |

Set `blocking` from the source pipeline's gate. For a no-mistakes review catch, verify the
native error or blocker label and the recorded decision to require a fix. Keep warnings and
informational findings as non-gating evidence, including warnings selected for a fix or answered
at an ask-user step. Use `check` for a source build, test or lint failure that gated delivery.

An adjudication compares the native finding with the full detail in a recorded `review.completed`
event and the actual source at the reviewed head. Use one catch key per baseline issue. Record
`same-issue` when both descriptions identify the same violated contract and failure mechanism,
or `different-issue` when they concern different behavior. Each record names the case, its full
`head`, the `catch_key`, the event's `review_seq`, and the one-based `finding` ordinal in that
event's findings array. Supply a short `reason` (up to 240 UTF-8 bytes). There may be up to 100
records per case with one verdict per catch and finding pair. Event sequences identify reviews in
the store that recorded them. `lucy bench ls` shows the event sequence for each recorded replay
when available. Existing version 1 files without these optional fields still import.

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
the same case can update its goal, acceptance criteria, blocking labels, catch kinds, keys and
verified anchors, and replaces its adjudication list. Omitted and empty task strings preserve
previously recorded text. Other optional fields use their defaults when omitted. An identical
import changes nothing. Changes to an existing case's class, Runway, commits or other native
catch fields require a new case id. New cases require an admitted Airspace, a configured Runway
and commits present in lucy's clone.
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

An update to task text or blocking labels makes a case pending again. Updates limited to kinds,
keys, anchors or adjudications rescore any current replay. A new replay engine, a transient
failure on the next run, or `--retry-failed` also makes a case eligible to replay. Adjudications
for earlier reviews give no credit after a new review event.
`lucy bench ls` shows each case's replay status and the reason for any failure.

## Compare reviewer configurations

Pass `--configs <file>` to `lucy bench run` to replay the same imported cases under named
reviewer configurations. The file is a JSON array with a unique lowercase name, model family,
and harness per entry.

```json
[
  {"name": "openai-review", "model_family": "openai", "harness": "lucy-review"},
  {"name": "anthropic-review", "model_family": "anthropic", "harness": "lucy-review"}
]
```

`lucy-review` is the supported reviewer harness. For each selected case, Lucy uses the model
from its Runway's binding when the family matches. For another family, an admitted reviewer
binding in the same org on the same gateway route must identify a single model for that family.
Lucy refuses an unsupported harness, an unavailable or ambiguous model family, duplicate names,
and additional fields before queueing any replay. The case Runway supplies the route, daily
token budget, context limits, security paths, and docs check for every replay.

One `--limit` applies to the entire comparison, up to 50 replays per call. It must fit at least
one replay per configuration. Lucy queues a case only when all its due replays fit within the
remaining limit. To continue a comparison, supply the same configuration file again. A current
replay can be reused for the same name, family and harness. Changing the resolved model queues
a new replay. A retry of a failed replay follows the ordinary retry rules.

`lucy bench ls` shows each recorded comparison replay and its `review_seq` for adjudication.
`lucy bench report` shows a row per configuration, org and class with the same correctness
scoring as the ordinary report. Catch rate is caught correctness blockers divided by the
correctness blockers in successfully replayed cases. A row also shows pending and failed cases,
and leaves the rate empty when it has no blockers to score. Token cost sums the reported usage of
each case's latest current attempt, including failed attempts, review retries and the docs check.
Named results are recorded as `bench.replayed` and are informational for takeover.

## Report

`lucy bench report [--org <org>]` (`bench.report`) scores each replayed case
(`internal/bench/match.go`).

- **Candidate.** A finding qualifies for lookup on the same file within 10 lines of a scoring line
  or range, or anywhere in the file when either names no line. Lucy cleans paths and recognizes
  diff headers' `a/` and `b/` prefixes.
- **Caught.** A blocking catch earns credit for a candidate blocker with a `same-issue` verdict
  for the current case, head and recorded review. Unadjudicated candidates earn zero credit.
  Assignment covers as many correctness catches as possible before assigning judgment catches.
  It visits catches in import order and findings in review order. Each catch and finding is
  assigned at most once.
- **Lower severity.** A `same-issue` candidate rated major or minor can be assigned to a catch
  without credit, including a non-gating warning. This diagnostic counts those pairs separately
  and lists up to 20 as `case catch-key severity file:line title`.
- **Extra.** Each of lucy's blockers that caught no catch is an extra, never a miss: counted, and
  listed (up to 20, as `case file:line title`).
- **Per org and task class.** The report shows case counts, correctness blockers caught and
  missed, extras, and replays by a reviewer of the implementer's family. It lists up to 20
  correctness misses at their primary scoring sites as `case file:line title` (including the
  end line for a range) and counts how many of those misses are check
  catches (`unmeasurable`, see [the file](#the-file)). Blocking judgments have separate
  caught and missed counts and lists (up to 20 entries per list).
- **Matching.** A class matches only when every case replayed (none failed, none pending), its
  replayed cases hold at least one correctness blocker, and every correctness blocker was caught.

## Takeover gate

A task class may be taken over only when its org's takeover gate is open for it
(`internal/bench/gate.go`):

- **Every case replayed:** none of the class's cases failed to replay or is pending.
- **Caught share:** at least `caughtPercent` of its correctness blockers were caught (70 by default).
- **Minimum caught:** at least `minCaught` correctness blockers were caught (3 by default).

Judgment catches are informational. A missed judgment leaves the gate verdict unchanged, and
a caught judgment contributes zero toward the minimum.

The default of 70% is a realistic starting threshold, not a final bar: raise it as review recall
improves. Each org sets its gate in its Airspace, as `spec.bench`:

```yaml
spec:
  bench:
    caughtPercent: 70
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
