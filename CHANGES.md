---
id: changes
title: Changes
status: active
version: 83
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- A phone-first page on the remote transport, at `https://<address>/`: the decisions that wait on
  you, answered or approved there, the runs followed live, and the daemon's status. It pairs in
  the browser with a code from `lucy devices pair`, showing the certificate's fingerprint first; the
  device's credential lives in an HttpOnly, Secure, SameSite=Strict cookie the page's script never
  reads, and every call needs the page's CSRF token and origin. It is served under a strict
  Content-Security-Policy, with no inline script and no third-party asset.
- Pairing devices with the remote transport. `lucy devices pair --name <name>` offers a one-time
  code (single-use, 5 minutes, recorded only as a hash) and prints the certificate's fingerprint.
  On another machine, `lucy remote add <name> <https-url> --fingerprint <fp> --code <code>` pins
  that fingerprint, pairs, and keeps the credential in a 0600 file under your config directory,
  never printed; `lucy --remote <name> <command>` then runs commands there as that device, `mcp`
  included. It runs only the commands that just call the daemon's API and print, and refuses
  every other one (such as `runner`, `vault`, `check` and `config`), which would act on
  this machine. Five wrong codes cancel an offer, and `lucy devices ls` shows each device's pairing time
  and last use (OpenRPC revision 43: `devices.pair_offer`).
- herdr panes are documented as lucy viewers: a layout of `lucy tui` and view-only `lucy attach`
  panes, built with herdr's own pane commands. A pane, or herdr itself, that closes or crashes is
  only a viewer gone; the run's session keeps running, and attaching again shows what it streamed.
- The remote transport: the same API over HTTPS, off until `config.toml` names its addresses under
  `[remote] listen`, loopback or tailnet only (never `0.0.0.0`). It uses TLS 1.3 with a
  self-signed certificate lucy makes once, whose fingerprint `lucy status` shows for devices to
  pin. Every request names a paired device by its credential, kept only as its SHA-256, holding
  only the scopes recorded for it and never admin; `lucy devices ls` and `lucy devices revoke <id>`
  list and revoke them. Calls are rate limited per device and per address that fails to
  authenticate (OpenRPC revision 42: `devices.list`, `devices.revoke`, `status.get`'s `remote`).
  Pairing devices comes next.
- `lucy mcp` serves lucy to Claude chat as a stdio MCP server over the daemon's socket: nine tools
  (status, flights, events, questions, decisions, the bench and shadow reports, answer, approve) in
  under 2k tokens of schema. Answer and approve are the owner's recorded actions with the same
  rules as `lucy answer` and `lucy approve`; no tool merges, pushes or touches config, and text a
  run or forge wrote comes back escaped.
- `lucy tui` is a dashboard of lucy in the terminal: each org's flights and live runs, then views
  of flights, runs, the decisions that wait on you and the latest events, refreshed every two
  seconds. It only reads; Enter on a run hands off to `lucy attach`, view-only, and comes back when
  you detach. It adds the bubbletea and lipgloss terminal libraries.
- `lucy attach <org>/<run>` shows a run's live session in any terminal: what its Pilot streams and
  what lucy records about the run, escaped, as it happens. Ctrl-C detaches and the session keeps
  running. It is view-only by default; with `--input`, a line typed while the run asks a question
  answers it as `lucy answer` would (`attach.read`, scope `attach-view`; OpenRPC revision 41).

### Changed

- TECH.md's repository-layout table moved to `docs/tech/layout.md`, which also lists the packages
  added since it was last updated: `internal/review`, `internal/decision`, `internal/autonomy`,
  `internal/worktree` and `internal/web`.
