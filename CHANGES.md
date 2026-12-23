---
id: changes
title: Changes
status: active
version: 218
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased


### Fixed

- **The push gate no longer flags a commit's ID as a secret, nor a commit the run did not add**
  ([#293](https://github.com/ar4mirez/lucy/issues/293)). The public-text lint took the full commit
  ID in git's default merge message (`Merge commit '<40 hex>'`) for a high-entropy secret, and it
  linted every commit from the base branch to the push, so a refresh run of a pull request whose
  branch held such a merge was refused on every retry, even when it pushed nothing new. A lowercase
  40- or 64-hex object ID is now no secret when it names a commit of the repository or sits in a
  merge message; a mixed-case or non-hex token, a known token prefix, and a credential-named header,
  URL, query or assignment holding an ID are still found, and event and log redaction is unchanged.
  A refresh run lints only the commits it adds, those that are neither on the base nor on the pull
  request's head it started at; every other run, and a push that does not build on that head, lints
  from the base as before. Nothing about the push's ancestry or REPO_POLICY changes. See
  [the public-text lint](docs/tech/public-text.md).
