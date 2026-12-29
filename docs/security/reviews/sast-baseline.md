---
id: sast-baseline
title: "SAST baseline: reviewed gosec suppressions"
status: active
version: 39
owner: ar4mirez
requirements: [LUCY-SEC-002]
---

# SAST baseline: reviewed gosec suppressions

CI's `gosec` job runs every rule at every severity and confidence over lucy's non-test code, for
Linux and macOS, with no exclusion flags ([security scans runbook](../../runbooks/security-scans.md)).
A finding is fixed, or, when the code is right as it is, suppressed on its line with
`// #nosec G<nnn> -- <reason>`: one rule and a reason each, never a bare or multi-rule tag and never
`nolint:gosec`. This table is the reviewed list of those suppressions. `internal/seccheck` fails
when the code and the table disagree, so a new suppression is always a visible change to this file
in its pull request.

Reviewed in m0 slice 9 against gosec v2.30.0. Of the first scan's 23 findings, 12 were fixed in
the code: ten unchecked `Close`, `Rollback` and `Write` calls on error paths now discard their
error explicitly (G104), and the doc checker reads through an `os.Root` (G122 and a G304). The
other 11 are below. m1 slice 1 added one, the runner's process executor (G204); slice 2 added its
harness version check (G204) and the fake harness's fixture settings and MCP readers (G304).

| File | Rule | Why it is safe |
|---|---|---|
| `cmd/lucy/bench.go` | G703 | Opens the benchmark file the owner named to `lucy bench import`, only to read and parse it through the format's allowlist; nothing is written or executed |
| `cmd/lucy/tui.go` | G204 | Runs lucy itself (its own executable path) as `lucy attach --socket <socket> <org>/<run>`, or `lucy --remote <name> attach <org>/<run>` through the same paired remote, for a run the daemon listed: fixed arguments, view-only (no `--input`), no shell |
| `cmd/lucy/preflight.go` | G204 | Runs one of `lucy preflight --check`'s probes: a fixed program and arguments from the checks' own table (git, mise, claude `--version`; lsblk, systemctl is-active or is-enabled, findmnt; fdesetup, socketfilterfw, tmutil, softwareupdate on macOS), no shell, a scrubbed environment and a 10-second timeout; none needs or gets root |
| `cmd/lucy/preflight.go` | G204 | Runs mise for `lucy preflight`: the mise found on PATH, with lucy's own subcommands (`ls --installed --json`, `install <tool>@<pin>` from the embedded manifest, `which <program>`), no shell, the space's environment only and a timeout |
| `cmd/lucy/preflight.go` | G703 | Stats each candidate path while looking a program up in the PATH lucy builds for its probes (lucy's bin directory first); it only stats, opens nothing and follows no name from outside that lookup |
| `cmd/lucy/preflight.go` | G304 | Reads a fixed system file from the checks' own table (`/etc/apt/apt.conf.d/20auto-upgrades`), only to look for a setting |
| `cmd/lucy/proof.go` | G304 | Opens the bundle file the owner named to `lucy proof verify`, only to read at most 128 KiB of it; nothing is written or executed |
| `cmd/lucy/proof.go` | G703 | The same open, for the same path: the bundle file the owner named to `lucy proof verify`, only read, at most 128 KiB; nothing is written or executed |
| `internal/backup/backup.go` | G304 | Reads a backup to hash it: a file in lucy's own 0700 backups directory, named by lucy, or the verified copy lucy just wrote; only read |
| `internal/backup/backup.go` | G304 | Opens a backup in lucy's own backups directory to copy it; only read |
| `internal/backup/backup.go` | G304 | Opens lucy's own temporary copy, just written in the directory the owner named and verified, to copy it into place where that filesystem cannot hard-link; only read |
| `internal/backup/backup.go` | G304 | Creates the copy as a new 0600 file (O_EXCL, never replacing anything) in the directory the owner named, where it cannot hard-link, after checking it is an existing absolute directory only its owner can write, outside lucy's own directories |
| `internal/backup/backup.go` | G304 | Creates a new 0600 file (O_EXCL, never replacing one) in a directory backup.Destination checked: an audit export or its bundle (CreatePrivate) |
| `internal/backup/backup.go` | G304 | Opens the directory the owner named, checked as above, only to flush its entries once the copy is in place; nothing is read or written |
| `internal/check/run.go` | G204 | Runs a check stage the owner configured in a Runway's lucy-check binding: an argv array read through an allowlist, never a shell string or text from a task; a scrubbed environment (no token, no lucy socket), its own process group, and a timeout of at most 1 h |
| `internal/check/run.go` | G204 | Runs git with fixed subcommands (`rev-parse --show-toplevel`, `ls-files -z`, `status --porcelain=v2 -z --ignore-submodules=none`, `ls-files -s -z` on the throwaway index and, read only, on the work tree's own, `config -z -f .gitmodules --get-regexp`, `add -A -- .`, `add -f --pathspec-from-file=- --pathspec-file-nul` with literal pathspecs, `write-tree`) at the top of the work tree being checked, through a fresh throwaway index file, with a scrubbed environment and no optional locks, so the work tree's own index is never written; no shell |
| `internal/check/run.go` | G204 | Asks git for the top of a directory's work tree (`rev-parse --show-toplevel`), a fixed subcommand, with the run's environment scrubbed and no optional locks; no shell |
| `internal/config/config.go` | G304 | Reads the owner's own settings file, from the path the owner's environment names |
| `cmd/lucy/audit.go` | G304 | Reads the audit export file the user names, only to verify its chain offline |
| `cmd/lucy/audit.go` | G304 | Reads the bundle file the user names, only to verify its signature offline |
| `internal/corpus/runtime.go` | G204 | Runs git for the corpus's worktree-pool scenarios: fixed subcommands on repositories the scenario made in its own temporary directory, with no user or system git config |
| `internal/corpus/runtime.go` | G304 | Reads the file a scenario's live run wrote in its own scratch directory, inside the scenario's runner root, to check another run's cleanup left it |
| `internal/corpus/runtime.go` | G304 | Reads each bundled skill file back from the scenario's own synthetic home, at a path the skills manifest checked, to verify its hash |
| `internal/daemon/push.go` | G204 | Runs git with fixed subcommands (`rev-parse`, `diff --name-only`, `merge-base --is-ancestor`) in the run's own worktree slot to gather the push gate's facts; `push.request` refuses a commit that is not a full object id (40 or 64 lowercase hex) before any git call, only the SHA git resolved is passed on, every revision after `--end-of-options`, and the gates that need the commit fail without running git when it did not resolve; the base is the slot's recorded SHA; a scrubbed environment, no shell |
| `internal/daemon/runtime.go` | G304 | Opens a constant lock-file name inside the runtime dir, already checked to be 0700 and the user's |
| `internal/doccheck/doccheck.go` | G304 | A test helper reading a constant path under the repository root it is given |
| `internal/eventstore/migrate.go` | G304 | Syncs lucy's own pre-migration snapshot and its state dir, both paths lucy built |
| `internal/eventstore/store.go` | G304 | Opens the database path the owner chose; its directory is checked first and the file's owner and mode right after |
| `internal/review/pack.go` | G204 | Runs git with fixed subcommands (`diff`, `show`) in the run's worktree slot to build a review's context pack; the revisions, after `--end-of-options`, are full object ids the daemon resolved, and paths follow `--` or are read from the commit's own tree; a scrubbed environment, no shell |
| `internal/runner/push.go` | G204 | Runs fixed Git commands to inspect the host checkout and send the cleared commit from a separate repository configuration. A GitHub push uses a literal refspec after `--` and an ephemeral loopback address generated by the runner. A local push goes to the absolute, symlink-free path the push gate returned, with only the file transport enabled. Hooks, fsmonitor, signing and credential helpers are disabled for the push. |
| `internal/runner/push.go` | G702 | The same Git call, flagged by taint analysis because the runner gets its worktree from the lease. The checkout is checked before use and the commit and branch come from the push gate. The subprocess uses a scrubbed environment and no shell. |
| `internal/runner/fixturegit.go` | G204 | Runs fixed Git subcommands for a fixture lease. Staging accepts a checked literal path after `--`. Commit messages are read from stdin. Push takes the commit, branch and resolved local destination the gate cleared, with only the file transport enabled. |
| `internal/runner/registry.go` | G304 | A runner creates its own entry, `<runner id>.pid`, 0600 in the runner registry, a 0700 directory checked, with its parent, to be this user's own and not a symlink; the id is a checked runner id, so the name cannot leave the directory |
| `internal/runner/registry.go` | G304 | Reads an entry listed in that registry (refused unless owned by this user), named by a checked runner id, only to see whether a live runner holds its lock and to read its pid and org |
| `internal/runner/rootorg.go` | G304 | Reads the root's org marker, the constant name `.org` in the runner's own root, after an Lstat shows it is a plain file owned by this user; opened with `O_NOFOLLOW` and checked to be the same file, and read up to 256 bytes |
| `internal/spec/load.go` | G304 | Reading the owner's config tree is the loader's job; the walk refuses symlinks and caps file and tree sizes |
| `internal/runner/process.go` | G204 | Runs the program the runner's operator configured (`lucy runner -- <command>`), never text from a task; no shell, and an environment of only PATH, HOME, TMPDIR and `LUCY_RUN_*` |
| `internal/runner/process.go` | G204 | The harness version check runs the same configured program with the adapter's fixed version arguments, the run's environment and a 10 s timeout; no shell |
| `internal/harness/harnesstest/replay.go` | G304 | A test helper: the fake harness reads the settings file of the fixture project its own transcript names |
| `internal/harness/harnesstest/replay.go` | G304 | A test helper: the fake harness reads the `.mcp.json` of the fixture project its own transcript names |
| `internal/selfupdate/selfupdate.go` | G204 | Runs mise from PATH with fixed arguments and a version that matched `versionRe`; no shell |
| `internal/policy/policy.go` | G101 | `KindCredentialUse` is an action kind's name, `credential_use`, not a credential |
| `internal/policy/rules.go` | G101 | A map of stale-approval reasons keyed by action kind; it holds no credential |
| `internal/sim/world.go` | G404 | The simulation is deterministic from a test seed by design; this generator never makes secrets or tokens |
| `internal/tower/tower.go` | G602 | `Tx.Append` returns exactly one event per payload, so `payloads[i]` is in range |
| `cmd/lucy/passphrase.go` | G703 | Lstats the vault passphrase file the owner named; this call is the check that it is a plain file, not a symlink, and only its owner (this user or root) can read it |
| `cmd/lucy/passphrase.go` | G703 | Opens that passphrase file after those checks and after checking it is outside the vault and lucy's data directory |
| `cmd/lucy/passphrase.go` | G304 | The same open: the path is the passphrase file the owner named with `--passphrase-file`, checked as above |
| `internal/worktree/git.go` | G204 | Runs git with the worktree pool's own arguments: subcommands are constants, org and repository names are labels, a base is checked as a branch name, a remote may not start with `-` or name a `::` transport, a proof's commits are full object ids passed after `--end-of-options`, and paths follow `--`; no shell, and only the https, ssh and file transports |
| `cmd/lucy/replay.go` | G304 | Opens a run's recording under the recorder directory, named from a checked <org>/<run>, only to read it |
| `cmd/lucy/remote.go` | G304 | Reads a paired remote's file, `remotes/<name>.json` under lucy's own config directory, with the name checked against `[a-z0-9-]` so it cannot leave that directory, and only after checking it is a regular 0600 file |
| `cmd/lucy/remote.go` | G304 | Creates that file with O_EXCL, 0600, in a 0700 directory, so it never follows or replaces an existing file |
| `internal/api/client/client.go` | G402 | The remote client turns off name verification only to pin the daemon's certificate by its SHA-256 fingerprint instead, in VerifyConnection, on every connection including resumed ones; a test checks another fingerprint is refused before any code or credential is sent |
| `internal/remote/cert.go` | G304 | Reads the remote transport's certificate from lucy's own data directory (`remote/cert.pem`), a 0700 directory it checks before reading; only parsed as PEM |
| `internal/remote/cert.go` | G304 | Reads the remote transport's private key from the same 0700 directory (`remote/key.pem`, written 0600); only parsed as PEM, never logged |
| `internal/remote/cert.go` | G304 | Creates the certificate or key file in that directory with O_EXCL, 0600, so it never follows or replaces an existing file |
| `internal/server/remote_test.go` | G402 | A test client turns off name verification only to pin the daemon's certificate by its SHA-256 fingerprint instead, as a paired device does; a test checks that another fingerprint is refused |
| `internal/runner/recorder.go` | G304 | Opens a run's own recording, <org>/<run>.jsonl in the recorder directory, named from checked names, to append to it |
| `internal/telemetry/export.go` | G304 | Appends a day's trace file in lucy's own traces directory, named from the date only |
| `internal/vault/vault.go` | G115 | Writes the PBKDF2 iteration count, a small positive constant (600,000; lowered only in tests), as a uint32 in the vault's key-encryption parameters |
| `internal/preflight/install.go` | G302 | Sets lucy's own space, config and bin directories to 0700: owner-only, and a directory needs the execute bit to be used, so 0600 would break them |
| `internal/preflight/install.go` | G304 | Opens `preflight.log` in lucy's own state directory to append one install record |
| `internal/preflight/invariants.go` | G115 | Widens the daemon lock file's device number (`Stat_t.Dev`, uint64 on Linux, int32 on macOS) to uint64 only to split it into major and minor and match it against `/proc/locks`; a mismatch makes the lock check unknown, never a fail |
| `internal/preflight/preflight_test.go` | G115 | The same widening in a test, to write a fake `/proc/locks` entry for a fixture lock file |
| `cmd/lucy/shadow.go` | G703 | `lucy shadow import` opens the export file the owner named on its command line, only to read it; the parser caps its size and checks every line against the format's allowlist, and nothing in it is written or executed |
| `cmd/lucy/pilotio.go` | G304 | Reads the placement token from the file `BERTH_PLACEMENT_FILE` names, inside an org's container where berth starts the Pilot process: berth writes that file and names it; lucy only reads its text, trims it and sends it to the runner, which verifies it before any I/O (slice 18, D16). |
| `cmd/lucy/pilotio.go` | G703 | The same read, for the same path: the placement token's file that berth writes and names in `BERTH_PLACEMENT_FILE`; only read, trimmed and sent to the runner to verify (slice 18, D16). |
| `internal/pilotio/pilotio.go` | G115 | Writes a frame's payload length as its 4-byte header; the payload is at most `MaxFrame` (1 MiB), checked just before, so it fits a uint32 (slice 18, D16). |
| `internal/pilotio/pilotio.go` | G115 | Writes an exit code into a LeaderExited or Exit frame as its int32 bits, the encode side of the two reads below; the code is a process exit status, so it fits an int32 (slice 18, D16). |
| `internal/pilotio/pilotio.go` | G115 | Reads the leader's exit code from a LeaderExited frame: the shim sends an int32 exit code as its 4 bytes, and this turns the bits back into it (slice 18, D16). |
| `internal/pilotio/pilotio.go` | G115 | Reads the program's exit code from an Exit frame the same way: the shim's int32 code, sent as its 4 bytes (slice 18, D16). |
| `internal/pilotio/pilotio.go` | G204 | Starts the Pilot's program in the container with the argv the runner gave berth for the run's process, never a shell string, and only after the runner verified the process's placement token (slice 18, D16). |
| `internal/pilotio/checkout.go` | G204 | Reads a kept Pilot checkout's state once the program has exited: git with two fixed subcommands (`rev-parse --verify HEAD^{commit}`, `status --porcelain=v1`), no shell, on the run's own checkout, whose directory name was checked, each with a 30-second timeout and with hooks, fsmonitor and optional locks off. The checkout's own git config can still name a filter program, but it runs in the org's container as the Pilot's user with the Pilot's environment, so it gains nothing the Pilot did not have; the runner treats the result as untrusted. |
| `internal/peerns/peerns_linux.go` | G304 | Reads `/proc/self/fdinfo/<fd>` for a pidfd this process itself holds, only to parse its `Pid:` line for the peer check; the path is built from lucy's own fd number, never from the peer (slice 18, D16). |
| `internal/gitsock/gitsock.go` | G204 | Runs fixed git subcommands (`init`, `fetch`, `config`, `symbolic-ref`, `rev-parse`, `rev-list`, `cat-file --batch-check`) on the run's own export and quarantine repositories, with a scrubbed environment and no user or system config (slice 18, D16). |
| `internal/gitsock/gitsock.go` | G204 | Serves the one service a connection names, `git upload-pack` of the run's export repository or `git receive-pack` into its quarantine: fixed services and lucy's own paths, never text from the connection (slice 18, D16); it runs git through `lucy git-limit`, lucy's own executable, so the served git carries its memory bound. |
| `internal/gitsock/limit_unix.go` | G204 | `lucy git-limit` becomes `/bin/sh` with lucy's fixed script, `ulimit -v "$0" && exec git "$@"`, which bounds its address space (RLIMIT_AS) and becomes git, found on PATH: only `git`, with the bound and the arguments gitsock gave its own helper as the script's positional parameters, never as script text (slice 18, D16). |
| `internal/gitsock/gitsock.go` | G306 | Writes the quarantine's pre-receive hook 0700: a hook must be executable. It is lucy's own fixed script, in the run's directory, with only the checked branch name in it (slice 18, D16). |
| `internal/gitsock/checkout.go` | G204 | `lucy pilot-checkout` clones the run's base with `git clone` from the run's git socket, through lucy's own `git-relay` as the `ext::` transport; lucy's and the socket's paths are absolute and refused when they hold a space or a `%` (slice 18, D16). |
| `cmd/lucy/pilotio.go` | G204 | `lucy pilot-checkout` becomes the Pilot's program (`syscall.Exec`) in its checkout, as the runner named it to berth: the same program `lucy pilot-io` would start (slice 18, D16). |
