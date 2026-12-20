---
id: security-config-writes
title: Config writes from the API
status: active
version: 1
owner: ar4mirez
requirements: [LUCY-POL-004, LUCY-POL-005]
---

# Config writes from the API

The config directory is the owner's, and lucy only reads it, with one exception. `flights.new` (`lucy flight new`, the MCP tool `flight_new`) writes one new Flight file into it and reloads ([writing a Flight](../tech/flight-new.md)):

- **Scope.** The caller needs `decide` scope, as answering, approving and cancelling do. A paired device or MCP client with `read` only is refused before anything runs, a dry run included. A device with `decide` can add Flights to the daemon it is paired with: pair a device with `decide` only if you would let it create work.
- **Only one new file.** The daemon writes `<org>/flights/<name>.yaml`, where the org and name must match `^[a-z][a-z0-9-]{0,62}$`, so neither can make a path. It writes through an `os.Root` on the config directory, so a symlink cannot take a write outside it. It writes a hidden temporary file, syncs it and links it into place, which fails when the file already exists. It never overwrites, edits or removes a file, with one exception: it removes the file it just wrote when the record below cannot be appended. It writes no other kind of resource.
- **Checked before it is written.** The file is written only when all of these hold: the directory, with the new file added, loads with nothing refused through the same loader as `lucy config validate`; the Flight is Ready; no Flight, and no flight the Tower flies or flew, uses its name; and its autonomy is not looser than its Runway's posture (LUCY-POL-005). A Flight written this way cannot raise a posture: with no autonomy of its own, the Runway's applies. The check, the write and the reload hold the reload lock, so no other reload runs between them.
- **Recorded.** The write is recorded as `config.flight_created` with the caller as actor and `by`, plus the org, name, file and the file's SHA-256. The call is also recorded as an `api.command`, as every mutating call is.
- **Untrusted issue text.** With `from_issue`, the daemon reads the issue through the org's verified forge route, after the takeover gate. The issue's title and body become the Flight's goal and acceptance. That text is the forge's, written by whoever can edit the issue, and it becomes the Pilot's instructions (LUCY-POL-004). lucy never reads an issue on its own: only the owner's call does. Read the YAML with `--dry-run` (`dry_run`) before writing. The CLI and MCP output escape that text. A closed issue, or a number that is a pull request, is refused. The Pilot that flies the Flight stays under its posture and policy, whatever its goal says.
