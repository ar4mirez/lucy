---
id: site-developer
title: Developer guide
status: active
version: 1
owner: ar4mirez
requirements: []
---

# Developer guide

For working on lucy itself. You do not need any of this to use it.

## Get the code and build

lucy is a Go project. You need [mise](https://mise.jdx.dev) and `git`.

```sh
git clone https://github.com/ar4mirez/lucy.git
cd lucy
mise trust
mise install
mise run build
./bin/lucy --version
```

**You see** `lucy dev`.

## Test

| Task | Command |
|---|---|
| Format check, vet and race tests, as CI runs them | `mise run check` |
| Tests only | `go test -race ./...` |
| Documentation rules | `go test ./internal/doccheck` |
| Security scans | `mise run security` |
| Format | `gofmt -w .` |

`mise` sets `GOFLAGS=-p=2` to keep builds gentle on shared machines.

## Documentation

| Task | Command |
|---|---|
| Build this site strictly | `mise run docs-build` |
| Preview it | `mise run docs-serve` |
| Regenerate the command reference | `mise run docs-cli <version>` |
| Regenerate the requirements index | `mise run docs-index` |

Every Markdown file has front matter, stays under the size limit and has working links. Site
pages write the release as a placeholder, never as a number
([site tools](https://github.com/ar4mirez/lucy/blob/main/tools/docs/README.md)).

## Where things are

| Path | What |
|---|---|
| `cmd/lucy/` | The one binary and its subcommands |
| `internal/` | The daemon, policy, runner, gateway and the rest |
| `docs/site/` | This site |
| `docs/` | Design, decisions, runbooks, milestones and release notes |

Read [TECH.md](https://github.com/ar4mirez/lucy/blob/main/TECH.md) for the architecture and
[SECURITY.md](https://github.com/ar4mirez/lucy/blob/main/SECURITY.md) before touching
credentials, the API, policy, deletes or CI.

## Contribute

1. Work on a branch and open a pull request. Nobody pushes to `main`.
2. Keep `mise run check` green on Linux and macOS.
3. Record user-visible changes under `## Unreleased` in
   [CHANGES.md](https://github.com/ar4mirez/lucy/blob/main/CHANGES.md).
4. Add a dependency only with a reason in the pull request.

The full rules are in
[AGENTS.md](https://github.com/ar4mirez/lucy/blob/main/AGENTS.md) and
[AGENTIC.md](https://github.com/ar4mirez/lucy/blob/main/AGENTIC.md).
