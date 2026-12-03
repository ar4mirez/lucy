---
id: site-finish
title: Check the record and clean up
status: active
version: 2
owner: ar4mirez
requirements: []
---

# Check the record and clean up

!!! warning "macOS: not yet verified"

    Run on Linux x86_64 only.

## Tokens and cost

In **D**:

```sh
lucy flights
lucy events --run 'demo/greeting#2' | grep -i token
lucy events --run "$fixture_run" | grep -i token
```

`lucy flights` sums input, output and cache tokens for each Flight and shows the cost its
harness reported. See [Read the Flight log and usage](../how-to/flight-log.md).

## The signed proof of the push

```sh
lucy proof show "$fixture_run" | cut -c1-200
```

**You see** the commit, the key ID, the verification result and the signed bundle. The statement
lists the three checks, all twelve push gates as passed and the review model `stand-in-no-model`.

```text
run: add-greeting#1
commit: cd56b25fcfeed2986c32decbaefdc9074a7d4fed
kind: push
verified: true
```

## The audit log

Keep the gateway in B running so it can sign the export. If you set up the stand-in in E, keep it
running to relay requests from the daemon to the gateway.

```sh
lucy audit verify
export_info="$(lucy audit export --org demo --to "$DEMO/audit")"
printf '%s\n' "$export_info"
audit_file="$(printf '%s\n' "$export_info" | sed -n 's/^file: //p')"
bundle="$(printf '%s\n' "$export_info" | sed -n 's/^bundle: //p')"
key_id="$(printf '%s\n' "$export_info" | sed -n 's/^key_id: //p')"
public_key="$(lucy proof key ls demo | awk -F, -v key_id="$key_id" '
  { sub(/^[[:space:]]+/, "", $1) }
  $1 == key_id { print $2 }
')"
lucy audit verify --file "$audit_file" --bundle "$bundle" --key "$public_key"
```

**You see:** `audit: verified`; the file, bundle, entries and head; then `audit: verified` and
`signature: verified`, `org: demo`. Here the key comes from the same lucy that signed. For real
evidence, take it from a lucy you trust, never from beside the export.

Show that tampering is caught:

```sh
sed 's/"daemon"/"owner"/' "$audit_file" > "$DEMO/audit/tampered.copy"
lucy audit verify --file "$DEMO/audit/tampered.copy"
```

**You see:** `audit: broken` and `the entry was changed`.

## Clean up

`Ctrl-C` in C, E, B and A. In D, print the demo directory before closing the shell.

```sh
printf '%s\n' "$DEMO"
```

Remove only that temporary directory. It holds the walkthrough's data, vault, tools and Claude
login. If you ran the optional signature check, you can also remove the verification directory it
printed.

## If something goes wrong

| Symptom | Fix |
|---|---|
| `lucy daemon is not running` | Source the environment script printed during setup and check that A is running |
| `lucy --version` shows another version, or is not found | The same: source `env.sh` again |
| A run fails with a version error | Run `lucy preflight --yes` again; the runner needs Claude Code 2.1.332 exactly |
| The login decision comes back after `done` | The login did not land in the walkthrough's home: log in again, then answer again |
| `lucy flights report` says there is no report | Wait a minute and retry |
| The Pilot answered without asking | Models vary. The login decision still shows the decision flow |
| B shows `routes=1` for the coding Flight | The daemon was not restarted after the reload: restart A, then B |
| The coding Flight ends `push_held` | Read `lucy events --run "$fixture_run"` for the gate. For `review-passed` or `proof-signable`, check that B and E are both running |
| The coding Flight ends without a commit | The Pilot worded a git command differently; lucy accepts only the two literal forms |

## What this did not show

- No real repository, pull request or merge: see the [status](../index.md#status).
- No real review. A real one needs a model API key in the vault and a gateway route to it.
- No isolation: a Pilot on your host runs as your user. Only run Flights you wrote.
- A Claude Code Pilot has no shell. On a fixture the runner performs just `git add -- <one file>` and
  `git commit -m '<message>'`; every other command is denied.
- A research Pilot cannot fetch from the web: no policy rule allows it.
