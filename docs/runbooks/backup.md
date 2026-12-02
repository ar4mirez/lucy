---
id: runbook-backup
title: Backing up and restoring lucy's database
status: active
version: 1
owner: ar4mirez
requirements: [LUCY-OPS-003]
---

# Backing up and restoring lucy's database

**When:** checking that lucy is backed up, copying a backup off the machine, backing up the vault,
or restoring after a lost or damaged database. **Needs:** the daemon running (to take or copy a
backup), or stopped (to restore). **Result:** a verified copy of lucy's database somewhere that
survives losing this disk, and the vault's encrypted copy kept apart from its passphrase.

## What lucy does on its own

The daemon backs its database up once a day (LUCY-OPS-003): shortly after it starts (a minute
later), if its newest backup is a day old or more, and then whenever one falls due (it checks
hourly). A daemon stopped within that first minute takes none; `lucy backup` takes one at any time.

- **Where.** `backups/` in lucy's state directory (`~/.local/state/lucy/backups` on Linux), a 0700
  directory of 0600 files named `lucy-<UTC time>-seq<n>.db`, `n` being the last event it holds.
- **How.** A consistent copy taken while lucy runs (SQLite's `VACUUM INTO`), written whole to a
  temporary file and linked into place, so a backup is complete or absent.
- **Checked.** Each backup is opened read-only and checked before it counts: SQLite's integrity
  check, every event it should hold, and the audit hash chain over all of them. It is then
  recorded as `backup.taken` with its size and SHA-256.
- **Kept.** The newest 7; older ones are removed through the path guard, inside that directory only.
- **Not in it.** No credential: the vault (its keys, sealed credentials and passphrase) lives apart
  and is never part of a database backup. See below.

## Steps

1. **Check:** `lucy backup ls` lists the backups, newest first; the newest should be under a day old.
   `lucy events` shows each `backup.taken`.
2. **Take one now:** `lucy backup`, for example before something risky.
3. **Copy one off the machine:** `lucy backup --to /mnt/offsite/lucy`. The directory must exist, be
   given as an absolute path (the CLI makes a relative one absolute), be writable only by its
   owner, and lie outside lucy's own directories (its data, state, config and runtime directories),
   where a copy would not survive losing them; nor may it be `/`, your home
   directory or a directory above it.
   lucy copies the newest backup there as a new 0600 file, checks it has the same SHA-256, verifies
   it again there, and only then gives it the backup's name, so a failed copy leaves nothing under
   that name; a copy already there is refused, never replaced. It records `backup.copied`.
   lucy writes only to paths: to send a copy elsewhere, mount it (a disk, a share) or copy the file
   on yourself.
   The files lucy writes there must stay private: owned by you, with no group or other access
   (0600). On a FAT or exFAT disk or a CIFS share the mount options set every file's mode and
   owner, so lucy refuses one that does not keep them private and says so. Mount it with
   `uid=<your uid>,fmask=0177,dmask=0077` (vfat or exFAT) or
   `uid=<your uid>,file_mode=0600,dir_mode=0700` (CIFS), or choose another directory. An encrypted
   export for plain USB disks is tracked in issue #102.

## Backing up the vault

The vault is `vault/` in lucy's data directory: `keys/` holds the key-encryption parameters and each
org's wrapped key, and `orgs/` the sealed credentials ([vault](../tech/vault.md)). Every key and
credential there is encrypted under a key derived from the vault passphrase, so a copy is useless
without it.

1. Copy the whole directory, keeping its modes: `cp -a ~/.local/share/lucy/vault /mnt/offsite/lucy-vault`.
   Avoid running `lucy vault set` while you copy.
2. Keep the passphrase somewhere else, such as a password manager, never beside the copy: the copy
   and the passphrase together open every credential.

## Restoring

1. **Stop lucy:** `lucy daemon stop`. Leave the runners alone; they reconnect when it is back.
2. **Pick a backup:** the newest that verifies. To check one by hand before using it, start a
   throwaway daemon on a copy of it (`lucy daemon --db /tmp/check/lucy.db --socket /tmp/check/s.sock`)
   and run `lucy audit verify --socket /tmp/check/s.sock`.
3. **Put it in place:** move the current `lucy.db`, `lucy.db-wal` and `lucy.db-shm` in lucy's data
   directory aside (keep them), copy the backup to `lucy.db`, and `chmod 600` it.
4. **Start lucy:** `lucy daemon`. It rebuilds its projections from the log. Check with `lucy status`
   and `lucy audit verify`.

Events written after the backup are not in it; runs and decisions recorded since are lost from
lucy's log, though their effects (branches, pull requests) remain where they happened.
