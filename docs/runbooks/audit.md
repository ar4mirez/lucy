---
id: runbook-audit
title: Exporting and verifying lucy's audit chain
status: active
version: 2
owner: ar4mirez
requirements: [LUCY-OPS-004]
---

# Exporting and verifying lucy's audit chain

**When:** keeping evidence of what lucy did somewhere it cannot change, handing it to someone, or
checking an export later, with or without lucy running.

**Needs:** for an export, the daemon running and the org's gateway (`lucy gateway`) running and
unlocked, since its proof key signs; for a check, only the lucy binary.

## Steps

1. Export to a directory only you can write, outside lucy's own directories, as for
   `lucy backup --to`:

   ```sh
   lucy audit export --org acme --to /mnt/offsite/lucy
   ```

   It writes `lucy-audit-<UTC time>.jsonl`, every audit entry one per line, verified against the
   daemon's events as it is written, and beside it `<file>.sigstore.json`: an in-toto statement
   about that file (its SHA-256, the number of entries, the chain's head hash and the last event
   it covers) in a DSSE envelope signed by the org's gateway with the org's proof key, as a
   Sigstore bundle. Both are new 0600 files; neither replaces one. A destination that cannot keep
   files private is refused with how to mount it. The export is recorded (`audit.exported`).
   Its statement's predicate type is its own (`https://lucy.dev/audit-export/v1`), so it can never
   pass for a proof of a push, nor a proof for it.

2. Record the head it prints. A later export of the same daemon holds the same entries before it,
   so its chain runs through this head.

3. Get the org's public key from a lucy you trust, never from beside the export:

   ```sh
   lucy proof key ls acme          # key_id and public_key, base64
   ```

4. Check the export anywhere, with no daemon:

   ```sh
   lucy audit verify --file lucy-audit-<time>.jsonl \
     --bundle lucy-audit-<time>.jsonl.sigstore.json --key <public_key>
   ```

## Check

`audit: verified` with the entries and head, and `signature: verified` with the org and key id.
`audit: broken` names the entry that fails and why: the file was changed. `signature: broken`
means another key signed it, the statement is about another file (its SHA-256 differs), or it
names another chain. Without `--bundle` and `--key` only the chain is checked, and it says so.

## A verify of the running daemon that times out

`lucy audit verify` recomputes every entry, so it takes longer as the chain grows (seconds for tens
of thousands of entries). It has its own deadline of five minutes. Past that it reports a timeout,
which says nothing about the chain: run it again when the machine is idle.
