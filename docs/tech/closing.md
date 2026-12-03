---
id: tech-closing
title: Closing references
status: active
version: 4
owner: ar4mirez
requirements: [LUCY-VAL-009]
---

# Closing references

A merge closes only the issues its flight names (LUCY-VAL-009). The parser is `internal/closing`;
the Tower checks before each merge decision and after a takeoff.

## What a flight closes

A Flight names the issues of its Runway's repository its pull request closes, in `spec.closes`
(at most 32 issue numbers). A Flight that names none closes none: its work is at most "Part of"
an issue. lucy writes the pull request's body itself and adds `Closes #<n>` for each issue named.

## Before a merge

Every closing keyword counts, wherever it appears, as the forge reads it: `close`, `closes`,
`closed`, `fix`, `fixes`, `fixed`, `resolve`, `resolves` and `resolved`, ignoring case, with an
optional colon, before `#<n>`, `<owner>/<repo>#<n>` or an issue's URL on github.com. The Tower
reads the pull request's body and every commit message on it (`Forge.Texts`), quoted prose and
code included. Each issue they would close that the flight does not name, and every issue of
another repository, is a closing issue in the merge's facts (`closing_issues`), and
`merge.closing-refs` denies the merge naming them, in every posture and with any approval. A text
that cannot be read decides nothing: the flight's step fails and is retried on its backoff.

## After a merge

Once a flight takes off, the Tower reads the issues its merge closed (`Forge.ClosedIssues`), for
example an issue someone linked to the pull request on the forge. For each the flight did not
name:

- **The decision.** A `reopen` action, by the daemon, for that issue, goes through the policy
  engine (`reopen.daemon`: only the daemon, and only for an issue its flight's merge closed though
  the flight did not name it) and is recorded on the `policy` stream.
- **The reopen.** When cleared, the Tower passes the recorded decision sequence to
  `Forge.ReopenIssue`. Either way the flight records
  `task.issue_reopened` (the issue, the pull request, the decision, and why it is still closed
  when the decision or the reopen failed).
- **The report.** That opens a decision of kind `reopened` in `lucy decisions`. The owner
  acknowledges it with `lucy decisions ack DEC-NNNN` (`decisions.ack`, decide scope), recorded on
  the flight as `task.reopen_acknowledged` by the owner. It changes nothing else: no merge, no
  reopen.

The check ends with `task.issues_checked` (the issues closed and those the flight did not name).
Until then the flight, though it took off, is still stepped (`Status.IssuesPending`); an issue
already reopened is not reopened again after a restart.

The [GitHub forge client](forge.md) implements these methods over the org's gateway. The daemon
uses it for an org whose gateway binding names a forge route, and the stub for any other org.
