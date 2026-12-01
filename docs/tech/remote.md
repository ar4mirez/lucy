---
id: tech-remote
title: "lucy: the remote transport"
status: active
version: 1
owner: ar4mirez
requirements: [LUCY-VIEW-006, LUCY-SEC-006]
---

# lucy: the remote transport

The same API as the unix socket, over HTTPS, for the owner's other devices: a phone, another
machine, Claude desktop (LUCY-VIEW-006). The code is `internal/remote` and the server's
`RemoteListener`; the next step of slice 14 adds device pairing, and the one after it the
phone-first page that uses it ([viewers](viewers.md)).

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
- **Pairing.** TODO(LUCY-VIEW-006): single-use, short-lived pairing codes with attempt limits, which
  register a device and give it its credential and the fingerprint to pin. Until then no device can
  be paired, so an enabled transport answers every request as unauthorized.
