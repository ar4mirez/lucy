---
id: site-using-remote
title: Use lucy from your phone or another machine
status: active
version: 1
owner: ar4mirez
requirements: []
---

# Use lucy from your phone or another machine

The daemon can serve its API over HTTPS to devices you pair. It is off until you turn it on, and
it listens only on loopback or a [Tailscale](https://tailscale.com) address. It is not for the
public internet.

## 1. Turn it on

In `~/.config/lucy/config.toml` (create the file), name the addresses to listen on. Use the
output of `tailscale ip -4` for your tailnet address:

```toml
[remote]
listen = "127.0.0.1:7443, 100.101.102.103:7443"
```

Restart the daemon, then:

```sh
lucy status
```

**You see** `remote:` with the address, and `remote_fingerprint:`, the certificate's fingerprint.

## 2. Pair a device

On the daemon's machine:

```sh
lucy devices pair --name phone
```

It prints a one-time code that lasts 5 minutes.

**Phone or browser:** open `https://<tailnet-address>:7443/`. The certificate is self-signed, so
the browser warns. Compare the fingerprint the page and browser show with the printed one, and
enter the code only if they match.

**Another machine with lucy installed.** Use the address, fingerprint and code that were printed:

```sh
lucy remote add home https://100.101.102.103:7443 --fingerprint sha256:... --code XXXXX-XXXXX
lucy --remote home status
lucy --remote home questions
```

## 3. Manage devices

```sh
lucy devices ls
```

Revoke one with `lucy devices revoke <id>`, using the id from that list. A device can read, watch runs and, with the default `decide` scope, answer and approve. It is
never an administrator. Choose less with `--scopes read`.
