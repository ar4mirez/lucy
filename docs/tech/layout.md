---
id: tech-layout
title: "lucy: repository layout"
status: active
version: 13
owner: ar4mirez
requirements: []
---

# lucy: repository layout

Section 8 of the [technical specification](../../TECH.md), moved here to keep TECH.md under the
size cap: what each directory of the repository holds.

| Path | Contents |
|---|---|
| `cmd/lucy/` | The binary's entrypoint: version, help, self-update, `daemon`, `status`, `events`, `config`, `audit`, `runner`, `questions`, `answer`, `decisions`, `flights`, `approve`, `merge`, `sandbox`, `gateway`, `vault`, `capability`, `proof`, `worktree`, `shadow`, `bench`, `takeover`, `handback`, `attach`, `mcp`, `tui`, `devices`, `remote`, `check`, `backup`, `preflight`, `replay` |
| `internal/api/` | The API's method table, wire format, errors and generated OpenRPC schema (section 4) |
| `internal/api/client/` | The Go client of the API |
| `internal/server/` | The API's HTTP handler, peer-credential listener and authorizer seam |
| `internal/remote/` | The remote transport's binds, certificate, devices and rate limits ([remote](remote.md)) |
| `internal/daemon/` | `lucy daemon`: runtime dir, lock, socket, store, graceful stop |
| `internal/config/` | `config.toml`: lucy's settings, and rendering the owner's display title |
| `internal/skills/` | lucy's bundled skills and their SHA-256 manifest, installed and verified in an org's home before every spawn (LUCY-RUN-009) |
| `internal/spec/` | Spec resources: vendored and lucy schemas, safe YAML decoding, loading, admission, status (section 10) |
| `internal/jcs/` | RFC 8785 canonical JSON |
| `internal/audit/` | The hash-chained audit log: entries, projector, verification (section 10) |
| `internal/` | All packages; nothing is a public Go API yet |
| `internal/doccheck/` | Doc-rules checker and test |
| `internal/eventstore/` | The SQLite event store: event log, projections, consumers, migrations (section 3) |
| `internal/backup/` | Daily database backups: taken, verified and pruned to 7 in the state directory, and copied off the machine with `lucy backup --to` ([backup](../runbooks/backup.md), LUCY-OPS-003) |
| `internal/preflight/` | `lucy preflight`: installing the pinned tools, `--check` (read-only checks of the inventory, lucy's invariants, the incident classes and the host baseline) and `--repair` (only what lucy owns) ([preflight](preflight.md), LUCY-OPS-001, LUCY-OPS-002) |
| `internal/pathguard/` | The path guard every delete passes (section 5) |
| `internal/pipeline/` | the ship and research Pipelines as bundled ai-sdlc Pipelines, an org's replacements, read into policy (LUCY-SPEC-014) |
| `internal/backlog/` | a Flight as the spec's BacklogTask document, checked against the vendored schema (LUCY-SPEC-017) |
| `internal/role/` | lucy's roles as bundled ai-sdlc AgentRoles, an org's additions, their blocked paths (LUCY-SPEC-015) |
| `internal/policy/` | The policy engine: request model, rules, rule-set hash, decision record (section 5) |
| `internal/resourcepolicy/` | Effective settings, token windows and pacing for the [resource policy](resource-policy.md); [Pilot routing](routing.md) choices and proof checks |
| `internal/runner/` | The runner protocol: broker and its projection, the Tower's Runtime over it, the runner loop, the process executor (section 6) |
| `internal/gateway/` | The credential gateway (section 6) |
| `internal/forge/github/` | The GitHub client behind the Tower's forge interface ([forge](forge.md)) |
| `internal/flightnew/` | Builds, checks and writes the Flight `lucy flight new` asks for ([writing a Flight](flight-new.md)) |
| `internal/vault/`, `internal/capability/` | The vault and capability tokens (section 6) |
| `internal/sandbox/` | The runtime seam: providers, the guard, berth's client, a fake berth (section 6) |
| `internal/harness/` | The harness adapter seam; `claudecode/` is the Claude Code adapter and its recorded transcripts, `harnesstest/` replays them (section 6) |
| `internal/telemetry/` | OpenTelemetry traces from the event log, as OTLP/JSON files and to a loopback or tailnet collector ([traces](telemetry.md), LUCY-OPS-004) |
| `internal/tower/` | The flight state machine and its seams: Pilot runtime, forge, clock (section 11) |
| `internal/check/` | `lucy check`: a Runway's build, test and lint as plain processes, failures only, results kept by tree and stage config ([check](check.md), LUCY-VAL-001, LUCY-VAL-006) |
| `internal/takeover/` | The takeover record: which ship task class of an org lucy holds, on what evidence, event-sourced with its projection, the checks a takeover makes, and the takeover gate that reads it ([takeover](takeover.md), [takeover gate](takeover-gate.md), LUCY-RUN-012) |
| `internal/shadow/` | Shadow mode: the existing supervisor's tasks, imported from an offline file through an allowlist, replayed through the Tower in simulation and compared per class ([shadow](shadow.md), LUCY-RUN-012) |
| `internal/publictext/` | The public-text lint of commit messages and pull request text before a push ([public text](public-text.md), LUCY-VAL-011) |
| `internal/closing/` | Closing references: the issues a pull request's body and commits would close ([closing](closing.md), LUCY-VAL-009) |
| `internal/proof/` | Signed proofs: an in-toto statement per cleared push, DSSE-signed by the org's gateway, as a Sigstore bundle verified offline ([proof](proof.md), LUCY-VAL-007) |
| `internal/bench/` | The validation benchmark: past pull requests and no-mistakes' blocking catches, imported offline and matched by lucy's pipeline ([bench](bench.md), LUCY-VAL-008) |
| `internal/supervise/` | The supervisor: proposes answers to Pilots' questions by rules, then models through the org's gateway within a daily token budget (LUCY-RUN-010) |
| `internal/review/` | The daemon's review of a run's commit before it is pushed: the context pack, the model call through the org's gateway, the security lens, the docs check ([check](check.md#review), LUCY-VAL-003) |
| `internal/decision/` | The decision catalog: every decision that waits on the owner, as the spec's Decision resource (LUCY-SPEC-013) |
| `internal/autonomy/` | A project's merge posture from the spec's AutonomyPolicy level its Runway names (LUCY-POL-005) |
| `internal/worktree/` | The worktree pool: per org and repository, git worktree slots that runs lease ([worktree](worktree.md), LUCY-RUN-007) |
| `internal/web/` | The phone-first page's embedded HTML, script and style ([viewers](viewers.md#the-phone-page), LUCY-VIEW-005) |
| `internal/sim/` | The simulation harness: virtual clock, fake forge, fake Pilot runtime, fault hooks (section 11) |
| `internal/converge/` | converge loops: level-triggered reconcilers woken by the event log, with resync and backoff (LUCY-SPEC-008) |
| `internal/corpus/` | The conformance corpus: scenario format, runner, corpus v1 (section 11) |
| `internal/selfupdate/` | `lucy self-update`, which updates lucy through mise |
| `internal/workflowcheck/` | Test enforcing the GitHub Actions rules: SHA pins, permissions, release trigger |
| `internal/seccheck/` | Test keeping the gosec suppressions and the reviewed SAST baseline in step, and the scanners pinned |
| `scripts/` | `verify-dist.sh`: checks a goreleaser `dist/` (assets, SBOMs, checksums) |
| `.goreleaser.yaml` | The release build ([release runbook](../runbooks/release.md)) |
| `docs/` | PRD, milestones, decisions, runbooks, security, changes, requirements index |
| `.github/` | CI, security scans, Scorecard, the tag-triggered release workflow, Dependabot |
