---
id: site-cli-security
title: Gateway, vault and audit
status: active
version: 2
owner: ar4mirez
requirements: []
generated: true
---

# Gateway, vault and audit

Usage captured from lucy {{ lucy_release }}. See the [release limits](../../limitations.md) before
using these commands.

## lucy gateway

```text
Usage:
  lucy gateway --org <org> [--socket <path>] [--listen <path>] [--vault <dir>] [--passphrase-file <file>]

Runs an org's credential gateway: the one place the org's credentials are used, outside its
container. A worker calls http://<gateway>/<route>/<path> instead of the service; the gateway
forwards only what the route allows, to the route's https:// upstream, with the route's
credential added, after the daemon's policy engine cleared it and recorded the request.

The routes come from the org's SecretStore AdapterBinding (type lucy-gateway), as the daemon
loaded it. The gateway listens on a Unix socket (by default gateway/<org>.sock in lucy's runtime
directory, 0600) and records every request through the daemon.

The org's credentials come from its vault (`lucy vault`). A route with an unavailable static
credential refuses requests. A binding with an unavailable GitHub App ID or key entry is refused
at start. The gateway unlocks the vault once, with the vault passphrase: from --passphrase-file, else asked once on the
terminal; never an argument or the environment (see `lucy vault --help`). Run headless, under a
service manager, point --passphrase-file at a 0400 file or a service credential.

Flags:
  --org <org>        the org whose gateway this is (required)
  --socket <path>    the daemon's socket
  --listen <path>    the gateway's own socket
  --vault <dir>      the vault (vault/ in lucy's data directory by default)
  --passphrase-file <file>
                     the vault passphrase, in a file only its owner can read, outside the vault
```

## lucy vault

```text
Usage:
  lucy vault set [--dir <dir>] [--socket <path>] [--passphrase-file <file>] --org <org> <name>
                                                                      the value is read from stdin
  lucy vault ls  [--dir <dir>] --org <org>
  lucy vault rm  [--dir <dir>] [--socket <path>] --org <org> <name>

The per-org credential vault: credentials encrypted at rest with a key per org, read only by
that org's credential gateway (`lucy gateway`). A route's credential is the name it
has here.

  set   stores a credential, replacing one of the same name. Its value comes from stdin, never
        an argument or the environment, so it is in no shell history or process list; pipe it in
        (for example from your password manager). lucy refuses to read it from a terminal, where
        it would show as you type. One trailing newline is dropped.
  ls    lists the org's credentials by name and when each was set; never a value.
  rm    deletes one credential.

Every set and rm is recorded in the daemon's audit chain, by name only, before the vault is touched
and again once it is done or has failed; with no daemon running the change is refused.

The vault is vault/ in lucy's data directory by default: keys/ holds each org's key, orgs/ the
sealed credentials, all only its owner can open.

Each org's key is itself sealed under a key derived from the vault passphrase (PBKDF2-HMAC-SHA256
with a random salt), which lucy never stores: without it nothing in the vault opens. set and
lucy gateway need it; ls and rm do not. lucy reads it from --passphrase-file <file>, a file only
its owner can read (0400) outside the vault and lucy's data directory (under systemd, for
example, --passphrase-file ${CREDENTIALS_DIRECTORY}/lucy-vault); or else asks for it once on
the terminal, with echo off. Never from an argument or the environment. The
passphrase is 12 to 1024 bytes; one trailing newline in the file is dropped. The first set on a
new vault, or on one made before keys were wrapped, sets the passphrase (asked twice on a
terminal) and wraps every key there is; after that a key not wrapped is refused. A lost
passphrase cannot be recovered: keep it in your password manager.
```

## lucy vault set

Shows the same help as [`lucy vault`](#lucy-vault).

## lucy vault ls

Shows the same help as [`lucy vault`](#lucy-vault).

## lucy vault rm

Shows the same help as [`lucy vault`](#lucy-vault).

## lucy capability

```text
Usage:
  lucy capability ls [--socket <path>] [--all]
  lucy capability revoke [--socket <path>] <id> [<reason>...]

A run's capability token is what it presents to its org's credential gateway: issued by the daemon
when a runner leases the run, for the org's gateway routes, valid only while that lease is held
and for at most four hours. lucy keeps only each token's digest.

  ls       lists the capabilities not yet past their expiry (--all: every one), newest first, by
           id: the first 16 hex digits of the token's SHA-256, never the token.
  revoke   revokes one by its id; the gateway refuses it from then on.
```

## lucy capability ls

Shows the same help as [`lucy capability`](#lucy-capability).

## lucy capability revoke

Shows the same help as [`lucy capability`](#lucy-capability).

## lucy audit

```text
Usage:
  lucy audit verify [--socket <path>]                            verify the running daemon's chain
  lucy audit export --org <org> --to <dir> [--socket <path>]     export it, signed, off the machine
  lucy audit verify --file <export> [--bundle <file> --key <public-key>]   verify an export, offline

lucy records every event as an audit entry in the ai-sdlc wire format, hash-chained with
RFC 8785 canonical JSON and SHA-256 (schemaVersion 2). verify recomputes every hash, checks
each entry links to the one before it and that each entry matches its event.

export writes the chain, verified against the events as it is written, one entry per line, to a
new 0600 file in a directory you name (an existing directory only you can write, outside lucy's
own directories, as lucy backup --to; a relative path is made absolute), and beside it
<file>.sigstore.json: an in-toto statement about the file (its SHA-256, entries and head) signed
by the org's gateway with the org's proof key. The org's gateway must be running.

verify --file checks an export with no daemon: every hash and link of the chain, from the file
alone. With --bundle and --key it also checks the signature and that the statement names this
very file; --key is the org's public key as lucy proof key ls prints it, taken from a lucy you
trust, never from beside the export. Record the head an export reports: a later export of the
same daemon holds the same entries before it.
Exits 0 when everything checked verifies, 1 when anything is broken or cannot be read.
```

## lucy audit verify

Shows the same help as [`lucy audit`](#lucy-audit).

## lucy audit export

Shows the same help as [`lucy audit`](#lucy-audit).

## lucy proof

```text
Usage:
  lucy proof show [--socket <path>] <org>/<run>
  lucy proof verify [--socket <path>] --org <org> <bundle-file>
  lucy proof key ls [--socket <path>] <org>
  lucy proof key revoke [--socket <path>] <org> <key-id> [<reason>...]

Each push lucy clears has a signed proof: an in-toto statement about the commit, made from the
daemon's own records (the checks a runner recorded, the review, the push decision and its gates),
in a DSSE envelope signed by the org's gateway with the org's Ed25519 key from its vault, as a
Sigstore bundle. No network is involved: the bundle names its key by id, with no certificate and no
transparency log entry, and verifies offline with the org's recorded public key.

  show         prints a run's latest proof's bundle, and whether it verifies now.
  verify       verifies a bundle file offline against the org's recorded keys, and prints what it
               proves.
  key ls       lists every key the org's gateway ever signed with, and whether it is revoked.
  key revoke   revokes a key (owner only): it signs no new proof, and the proofs it signed count
               for nothing. Until key rotation exists, the org's pushes then hold.
```

## lucy proof show

Shows the same help as [`lucy proof`](#lucy-proof).

## lucy proof verify

Shows the same help as [`lucy proof`](#lucy-proof).

## lucy proof key ls

Shows the same help as [`lucy proof`](#lucy-proof).

## lucy proof key revoke

Shows the same help as [`lucy proof`](#lucy-proof).
