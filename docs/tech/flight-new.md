---
id: tech-flight-new
title: Writing a Flight without YAML
status: active
version: 1
owner: ar4mirez
requirements: [LUCY-SPEC-012, LUCY-POL-005, LUCY-VIEW-004]
---

# Writing a Flight without YAML

`lucy flight new` writes a [Flight](../site/reference/configuration/flight.md) resource from flags, so the owner never hand-writes its YAML. It is the API method `flights.new` and the MCP tool `flight_new`, with the same fields and rules. All three go through the daemon, which owns the config directory: `lucy --remote <name> flight new` writes on that daemon's machine.

```sh
lucy flight new --org acme --runway web --from-issue 42 --dry-run   # read the YAML first
lucy flight new --org acme --runway web --from-issue 42 --class web-fix
lucy flight new --org acme --runway web --name fix-login --goal "fix the login page" --acceptance "the login test passes"
```

## Fields and defaults

| Flag (MCP field) | Default | Rule |
|---|---|---|
| `--org` (`org`) | none | The Flight's namespace. |
| `--runway` (`runway`) | none | A Runway admitted in the org. |
| `--name` (`name`) | `issue-<n>`, from `--from-issue`, or from `--closes` when it names one issue | A lower-case letter, then up to 62 lower-case letters, digits or `-`. |
| `--goal` (`goal`) | from the issue | Up to 4,096 characters. |
| `--acceptance` (`acceptance`) | from the issue | Up to 4,096 characters. |
| `--class` (`class`) | none | `[a-z0-9][a-z0-9-]{0,31}`. |
| `--closes` (`closes`) | the issue, with `--from-issue` | Up to 32 distinct issue numbers; repeat the flag or give a comma-separated list. |
| `--autonomy` (`autonomy`) | the Runway's posture | `owner`, `green` or `client`; never looser than the Runway's. |
| `--delivery` (`delivery`) | `pull-request` (`report` for a research Flight) | Must fit the shape. |
| `--shape` (`shape`) | `ship` | `ship` or `research`. |
| `--from-issue` (`from_issue`) | none | An issue of the Runway's repository. |
| `--dry-run` (`dry_run`) | off | Print the YAML; write nothing. |

**Autonomy.** With no `--autonomy`, the file states no autonomy of its own, and a comment in it says so: the Runway's posture applies, as it does for any Flight without one, and follows the Runway when the owner changes its level. A Runway that sets no posture (no `autonomyPolicy`, no `clientConfirms`) needs `--autonomy`: lucy never assumes one. A given `--autonomy` may tighten the Runway's posture (green, then owner, then client) and is refused when it would loosen it.

**From an issue.** `--from-issue <n>` reads issue `<n>` of the Runway's repository through the org's verified forge route, as the Tower's reads go (a Runway on a real repository passes the takeover gate first). Only fields not given are filled: the goal is the issue's title, a blank line, and its body without its acceptance section; the acceptance is the text under the body's first heading, or line of bold text, that starts with `Acceptance` (any case), up to the next heading of the same or a higher level; closes is the issue. Headings inside fenced code are not read as headings. A closed issue, a number that is a pull request, and a body with no acceptance section (and no `--acceptance`) are refused. The issue's text is the forge's, untrusted: it becomes the Pilot's goal, so read it with `--dry-run` before writing.

## What is checked

The daemon builds the YAML and loads the config directory with the new file in it, through the same loader as `lucy config validate` and every reload (`spec.LoadDirWith`), writing nothing yet. It writes only when all of these hold, and otherwise lists every reason and writes nothing (exit 1; the MCP tool answers an error):

- the fields are valid, and the goal and acceptance are given or came from the issue;
- the directory already loads with no refused resource, so the reload that follows applies;
- with the new file, nothing is refused, and the Flight is admitted and **Ready**: its Runway is admitted in the org and its delivery fits its shape;
- the YAML reads back with exactly the fields asked for;
- its posture resolves, and is not looser than its Runway's;
- the name is free: no Flight in any org has it (flight names are one namespace for the Tower), the Tower flies or flew no flight of that name, finished ones included, and no file is at its path.

## The write

The file is `<org>/flights/<name>.yaml` under the config directory (`lucy daemon --resources`, `$XDG_CONFIG_HOME/lucy/resources` by default), mode 0600. It is written to a hidden temporary file, synced and linked into place, so it appears whole or not at all and is never written over an existing file, even one created meanwhile. Every step goes through an `os.Root` of the config directory, so a symlink cannot take it outside. Missing directories are created, and removed again when the write fails.

The check, the write and the reload hold the daemon's reload lock, so no `lucy config reload` or SIGHUP runs between them. After the write, the daemon appends `config.flight_created` to the daemon stream, with the org, the name, the file, its SHA-256, `from_issue` and the caller as both the event's actor and `by` (`local/uid/<uid>` or `https/device/<id>`), and then reloads at once. If the event cannot be recorded, the file is removed again. The call itself is also recorded as an `api.command` event, as every mutating call is.

`flights.new` needs `decide` scope, as `lucy answer`, `lucy approve` and `lucy cancel` do: a device paired with `read` only is refused before anything runs. A dry run takes the same scope and the same checks, and writes and records nothing but the `api.command`.

## Not covered

It writes new Flights only: it never edits or removes one; edit the file, or remove it and run `lucy config reload`. It writes no other kind of resource.
