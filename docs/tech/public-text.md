---
id: tech-public-text
title: The public-text lint
status: active
version: 2
owner: ar4mirez
requirements: [LUCY-VAL-011]
---

# The public-text lint

What lucy publishes for an org is linted before any push (LUCY-VAL-011): each commit message the run adds
(reachable from the commit, and from neither the run's base nor, for a refresh run, the pull request's
head it started at), and the pull request's title and body as lucy writes them
(`tower.PullRequestText`: the flight's goal and acceptance test and the cleared commit, never a
Pilot's text). The code is `internal/publictext`; the daemon runs it as the push gate
`public-text` ([check](check.md#push)), on the run's own worktree slot, like every other gate.

## Rules

| Rule | Finds |
|---|---|
| `local-path` | an absolute path under `/home`, `/Users`, `/root`, `/tmp`, `/private/tmp`, `/var/folders` or `C:\Users`, or `~/` |
| `bare-handle` | an `@handle` outside a code span or a fenced block (an email address is not one) |
| `secret` | anything the policy records' secret redaction would redact, except a full object ID (see below) |
| `internal-note` | a marker such as "note to self", "internal:", "do not publish" or "TODO(owner)" |
| `other-org` | the name or display name of any other org the daemon knows, as a whole word, ignoring case |
| `denied-term` | one of the org's own terms, `spec.public.deny` in its Airspace, as a whole word, ignoring case |
| `owner-quote` | a quote marker beside one of those terms: "said", "decided", "wants", "asked", "told", "approved" after it, or "per", "according to", "as" before it |

An object ID is not a secret: a token that is exactly a lowercase 40- or 64-hex ID is not found
when it names a commit of the repository being linted, or when its line is in git's merge-message
form (it starts with `Merge `, as in `Merge commit '<id>'`). Only the ID itself is set aside, so a
header, URL, query or `NAME=value` secret that holds one is still found, and so is any mixed-case,
non-hex or shorter token. Redaction of events and logs (`policy.Redact`) is unchanged.

An org's deny list is allowlisted in its Airspace (at most 64 terms, 2 to 128 bytes each):

```yaml
spec:
  public:
    deny: [Jane Doe, an-internal-tool]
```

## Findings

A finding names where (`commit <sha>`, `pull request title`, `pull request body`), the line and
the rule, never the text that matched, so a secret is not echoed into the gate's reason, the run's
events or the policy record. The pull request's findings come first, then the commits'; the reason
lists what fits in the gate's reason and counts the rest ("and K more in commit messages" when
every pull request finding is listed, plain "and K more" otherwise). A fence line (```` ``` ````
or `~~~`) is linted by every rule but `bare-handle`.

When the only failing gate is `public-text` and every finding is in the run's commit messages, the
runner gives the findings back to the same warm session as a fix round, shared with the check and
review rounds: the Pilot rewrites its commit messages, and the run goes through its checks, review
and push gate again. After the rounds, or when a finding is in the pull request's own text (which
the Pilot cannot change), nothing is pushed and the run ends `push_held`.
