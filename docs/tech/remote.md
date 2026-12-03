---
id: tech-remote
title: "lucy: the remote transport"
status: active
version: 4
owner: ar4mirez
requirements: [LUCY-VIEW-006, LUCY-SEC-006]
---

# lucy: the remote transport

The same API as the unix socket, over HTTPS, for the owner's other devices: a phone, another
machine, Claude desktop (LUCY-VIEW-006). The code is `internal/remote` and the server's
`RemoteListener`; the phone-first page it serves is in
[viewers](viewers.md#the-phone-page).

## Off until the owner turns it on

The transport listens nowhere until `config.toml` names its addresses:

```toml
[remote]
listen = "127.0.0.1:7443, 100.101.102.103:7443"
```

- **Binds.** Each address is an explicit IP literal and a port: loopback (127.0.0.0/8, `::1`) or a
  tailnet address (Tailscale's 100.64.0.0/10 and fd7a:115c:a1e0::/48). A hostname, `0.0.0.0`,
  `::`, any other address, port 0, a zone or the same address twice refuses the daemon's start,
  naming the address. At most eight.
- **TLS.** TLS 1.3 only, with a self-signed ECDSA P-256 certificate the daemon makes once, valid two
  years, in `remote/` of lucy's data directory (0700; key 0600, written with `O_EXCL`). It is never
  replaced on its own, so the fingerprint devices pinned stays valid; half a certificate, or a
  directory others can read, refuses the start. `lucy status` shows where the transport listens,
  the certificate's fingerprint (`sha256:` and its hex SHA-256) and when it expires.

## Devices

Every request names a paired device with its credential, `Authorization: Bearer lucy_dev_...`,
checked before any of the request's body is read. A credential is 32 random bytes, shown to the
device once when it is paired and recorded only as its SHA-256 (`device.registered` on the
`devices` stream), with the device's id, the name the owner gave it and its scopes.

- **Scopes.** A device holds only the scopes recorded for it, and only from `read`, `decide`,
  `steer`, `attach-view` and `attach-input`: never `admin`, a runner's or a gateway's. Its calls are
  recorded like the CLI's, as `https/device/<id>`.
- **Revocation.** `lucy devices ls` lists the devices; `lucy devices revoke <id>` (`devices.revoke`,
  scope `admin`, so only the owner on this machine) records `device.revoked`, and the credential
  stops working on the next call.
- **Rate limits** (LUCY-SEC-006). Each device: a burst of 50 calls, then 10 a second. Failed
  authentications from one address: 10, then one a minute; once they run out, the address is
  refused before its credential is even looked at (HTTP 429, `rate_limited`).
- **Last use.** `lucy devices ls` shows each device's name, scopes, pairing time and when it last
  called the API, recorded at most once an hour (`device.used`) so reads do not grow the log.

## Pairing

1. **The owner offers a code.** On the daemon's machine, `lucy devices pair --name phone
   [--scopes read,decide,attach-view]` (`devices.pair_offer`, scope `admin`) prints a one-time code
   (`XXXXX-XXXXX`, 50 random bits), when it expires (5 minutes), where the transport listens, and
   the certificate's fingerprint. The default scopes are read, decide and attach-view; a device can
   never be offered admin. Only the code's SHA-256 is recorded (`device.pair_offered`), and a new
   offer replaces the outstanding one (`device.pair_cancelled`, replaced).
2. **The device pins, then pairs.** The device connects over TLS and refuses any certificate whose
   fingerprint is not the one it was given, on every connection, so the code is never sent to
   another server. It posts the code to `/pair/v1`, the one request that needs no credential and
   is served only on the remote transport. lucy checks the code in one transaction (outstanding,
   unexpired, unused), records the device (`device.registered`, naming the offer), and answers
   with the device's id and credential, once.
3. **Attempt limits** (LUCY-SEC-006). Every refusal of a code looks the same (403): a wrong,
   expired or missing code gets the same answer, byte for byte, and spends one of its address's
   failure tokens (above). The other answers say nothing about any code: 400 for a malformed body
   (which also spends a token), 405 for a method other than POST, and 429 for an address out of
   failure tokens. Wrong codes are recorded
   (`device.pair_failed`), and the fifth cancels the offer (`device.pair_cancelled`, failures), so a
   code cannot be guessed.

## Clients

- **Another machine.** `lucy remote add <name> https://ip:port --fingerprint sha256:... --code
  XXXXX-XXXXX` pairs and keeps the device's URL, pinned fingerprint, id and credential in
  `remotes/<name>.json` under the user's config directory: a new file, 0600, in a 0700 directory.
  The credential is never printed. `lucy remote ls` lists them. `lucy --remote <name> <command>` then
  runs a command against that daemon as the device, with its scopes only. It runs only the
  commands that do nothing but call the daemon's API and print (`status`, `events`, `flights`, `questions`,
  `answer`, `decisions`, `approve`, `merge`, `attach`, `mcp`, `tui`, `devices`, `bench`, `shadow`,
  `takeover`, `handback`, `sandbox`, `capability`, `worktree`, `audit` and `proof`) and refuses every other one, since it
  would act on this machine: `daemon`, `config`, `runner`, `gateway`, `vault`, `check`, `remote`,
  `self-update`, `version` and `help` act here. `status` through a remote reads no local state: it
  prints `remote: <name> (<url>)` in place of the socket, and no `you:` line. For example
  `lucy --remote home status`, `lucy --remote home questions`, `lucy --remote home attach --input acme/f1#2`, or
  `lucy --remote home mcp`, the MCP server for Claude desktop on that machine.
- **A browser.** The phone page ([viewers](viewers.md#the-phone-page)) pairs in the browser. A
  browser cannot pin a certificate, so the page shows the daemon's fingerprint before the code is
  entered: compare it with what `lucy devices pair` printed and with the certificate your browser
  shows for the page, and enter the code only when they match. The browser keeps the device's
  credential in an HttpOnly cookie its script never reads.