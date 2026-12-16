---
id: security-keys-at-rest
title: Credential keys at rest
status: active
version: 1
owner: ar4mirez
requirements: [LUCY-CRED-005]
---

# Credential keys at rest

Part of lucy's [security model](../../SECURITY.md).

An org's credentials are kept in lucy's vault ([vault](../tech/vault.md)), each sealed with
AES-256-GCM under that org's own 32-byte key and bound to its org and name, so one org's key opens
nothing of another's and a sealed file moved or changed does not open (LUCY-CRED-002).

- **Where the keys are.** `keys/<org>.wkey` in the vault directory (0700), each 0600, made once
  from the system's random source and sealed with AES-256-GCM under a key-encryption key derived
  from the owner's vault passphrase with PBKDF2-HMAC-SHA256 (600,000 iterations, a random salt;
  [D14](../decisions/D14-vault-passphrase-kek.md)). The passphrase and the derived key are never
  stored; `keys/kek` holds only the salt, the iteration count and a check value. The sealed
  credentials are under `orgs/`, apart from the keys. A vault from before keys were wrapped is
  migrated on its first unlock, its plain keys removed; after that a plain key is refused.
- **The passphrase.** `lucy gateway` and `lucy vault set` read it from `--passphrase-file` (a
  plain file only its owner can read, outside the vault and lucy's data directory), else ask once
  on the terminal with echo off; never from an argument or the environment. It is 12 to 1024 bytes. A lost passphrase cannot be recovered.
- **Who reads them.** Only the org's gateway process, for its own org; no agent, runner or
  container ever has a key or a credential, and the daemon holds neither.
- **What this protects against.** A copy of the vault, keys included, without the passphrase;
  and one org's gateway reaching another's credentials through the vault. It does not protect
  against someone who can run code as the owner's user while a gateway is running and read the
  derived key from its memory, or read a passphrase file: that is the host's account security
  (`lucy preflight --check`). An OS keystore or hardware-backed key may come later.
- **Rotation and erasure.** Replacing a credential is `lucy vault set`; deleting an org's key
  erases all its credentials at once, which offboarding will use (m2). A crash while a key is being
  published can leave `keys/<org>.wkey.tmp-<hex>`, a second copy of the wrapped key, so erasing an
  org deletes `keys/<org>.wkey` and every `keys/<org>.wkey.tmp-*` beside it; the first unlock
  removes any plain `keys/<org>.key.tmp-*` from before keys were wrapped. Changing the passphrase
  is not built yet.
- **The proof key.** Each org's Ed25519 proof signing key ([proof](../tech/proof.md),
  LUCY-VAL-007) is sealed in the same vault under a name no credential can take, so no gateway
  route can send it upstream. Only the org's gateway signs with it, only DSSE in-toto statements,
  only for the daemon's proof capability. The owner revokes a leaked key with `lucy proof key
  revoke`: it signs nothing more and its proofs stop verifying; rotation to a new key is m2.
- **Tests** use keys, passphrases and credentials they generate; nothing reads a real credential.
