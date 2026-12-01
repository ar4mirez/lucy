---
id: tech-bench
title: The validation benchmark
status: active
version: 1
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
and 50 catches a case. A case line comes before its catches:

```json
{"v":1,"type":"case","org":"acme","case":"pr-12","class":"bugfix","runway":"web","base":"<40 or 64 hex>","head":"<40 or 64 hex>"}
{"v":1,"type":"catch","case":"pr-12","file":"internal/auth/login.go","line":42,"severity":"error","title":"nil deref on a failed login","blocking":true}
```

| Field | Meaning |
|---|---|
| `case` | the case's id: lower-case letters, digits, `.`, `_`, `-`, at most 64 |
| `class` | the task class takeover is decided by |
| `runway` | the Runway whose repository holds the commits |
| `base`, `head` | the pull request's base and head commits, in full |
| `file`, `line` | where no-mistakes found it: a clean relative path, and a line (0 or absent for none) |
| `severity`, `title` | as no-mistakes named it (lower-case letters; at most 200 bytes) |
| `blocking` | whether it blocked the pull request: only blocking catches are matched |

## Import

`lucy bench import <file>` checks the file and sends each case to the daemon (`bench.import`,
admin scope), which checks it again and records it once (`bench.imported` on `bench/<org>`): the
same case again changes nothing; a case id imported before with other contents, a case of an org
with no admitted Airspace, a case naming a Runway the org does not configure, and a case whose base
or head commit lucy's clone of the Runway's repository does not hold are refused.
`lucy bench ls [--org <org>]` lists the cases (`bench.list`).

## Not yet

- TODO(LUCY-VAL-008): replaying each case through lucy's review, docs check and public-text lint,
  matching blocking catches (same file, within 10 lines), the per-class report, and the takeover
  gate (every blocking catch caught by default); lucy-check stages in a bench run, off by default.
