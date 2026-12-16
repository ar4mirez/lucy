---
id: site-how-to-containers
title: Run Pilots in containers
status: active
version: 6
owner: ar4mirez
requirements: []
---

# Run Pilots in containers

lucy can run a Pilot inside a [berth](https://github.com/ar4mirez/berth) container, one per
organisation. The Pilot then sees only what you mount into the container, and needs no model key:
it reaches Claude through the org's gateway.

| A container Pilot | |
|---|---|
| Isolation from your files | The container, as you configure it in berth |
| Shell commands | Only on a **ship** Flight. Research and validation runs have none, wherever they run |
| Ship Flights on real repositories | Yes, after a [takeover](takeover.md) |
| Practice (fixture) repositories | Use the [host runner](../get-started/coding-flight.md) |

So the try-out at the end of this page is a research Flight. Every command here uses the `acme`
org from [Start here](../get-started/start-here.md).

## Before you start

- Linux, with Docker working for your user. macOS refuses container placement.
- [lucy installed](../get-started/install.md), including `lucy preflight`, which installs berth.
- The gateway and the stored credential from the
  [coding Flight](../get-started/coding-flight.md#2-describe-the-repository-its-checks-and-its-reviewer).

!!! note

    Steps 2 and 3 follow the setup lucy tests on every change, except `berth tool set`. The
    container Flight in step 6 has not been run exactly as written. If something differs, please
    [open an issue](https://github.com/ar4mirez/lucy/issues/new).

## 1. Put berth on your PATH

```sh
LUCY_DATA="${XDG_DATA_HOME:-$HOME/.local/share}/lucy"
"$LUCY_DATA/bin/berth" system install
```

This links `berth` into `~/.local/bin`. Add that directory to your `PATH` if it is not there.

## 2. Create the org's container

berth's published image carries its own Claude Code version. lucy needs the exact version it
pins, so tell berth to build the image itself. Keep this variable set wherever you run berth:

```sh
export BERTH_PUBLISHED_IMAGE=none
```

Create the org with your own git name and email, and set the Claude Code version:

```sh
LUCY_DATA="${XDG_DATA_HOME:-$HOME/.local/share}/lucy"
berth org create acme --name "Ada Lovelace" --email ada@example.com
BERTH_ORGS="${BERTH_HOME:-${XDG_DATA_HOME:-$HOME/.local/share}/berth}/orgs"
version="$("$LUCY_DATA/bin/claude" --version | cut -d' ' -f1)"
echo "CLAUDE_CODE_VERSION=$version" >> "$BERTH_ORGS/acme/org.env"
```

Then remove the credentials lucy's model route makes unnecessary, and install lucy inside:

```sh
berth env migrate acme --no-backup
berth org credentials acme mediated
berth tool set acme lucy github:ar4mirez/lucy {{ lucy_release }}
```

`env migrate` drops the empty `GH_TOKEN` and `CLAUDE_CODE_OAUTH_TOKEN` lines a new org has.
`mediated` means the container holds no credential of its own.

## 3. Mount a directory for run sockets and start the container

lucy talks to the Pilot through sockets in a directory you mount into the container. The one-line
Python command creates a placeholder socket, which berth needs to declare the mount:

```sh
RUNS="$HOME/.lucy-runs/acme"
(umask 077; mkdir -p "$RUNS")
python3 -c 'import socket,sys; socket.socket(socket.AF_UNIX).bind(sys.argv[1])' "$RUNS/anchor.sock"
berth mount add acme lucy "$RUNS/anchor.sock" /run/berth-mounts/lucy/anchor.sock
berth up acme
```

The first `berth up` builds the image and takes a while. Check the two versions inside:

```sh
berth org exec acme -- claude --version
berth org exec acme -- lucy --version
```

**You see** the same versions as on your machine.

## 4. Serve berth's API

lucy asks berth to start processes in the container. In a terminal of its own:

```sh
BERTH_PUBLISHED_IMAGE=none berth serve
```

To keep it running across logins, use `berth system service install`, then
`systemctl --user edit berth-serve` to add `Environment=BERTH_PUBLISHED_IMAGE=none` under
`[Service]`.

## 5. Tell lucy about the container

```sh
LUCY_CONFIG="${XDG_CONFIG_HOME:-$HOME/.config}/lucy"
cat > "$LUCY_CONFIG/resources/sandbox.yaml" <<YAML
apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: {name: sandbox, namespace: acme}
spec:
  interface: Sandbox
  type: berth
  version: 1.0.0
  config: {socket: "${XDG_RUNTIME_DIR:-$HOME/.config/berth}/berth.sock"}
YAML
lucy config validate
```

## 6. Run a Flight in the container

Stop any host runner for `acme`. Then start these, each in its own terminal:

```sh
lucy daemon --dispatch
```

```sh
lucy gateway --org acme --passphrase-file "$HOME/.lucy-vault-passphrase"
```

```sh
lucy runner --org acme --placement container --harness claude-code --runs-dir "$HOME/.lucy-runs/acme"
```

In another terminal, add a task:

```sh
LUCY_CONFIG="${XDG_CONFIG_HOME:-$HOME/.config}/lucy"
cat > "$LUCY_CONFIG/resources/boxed.yaml" <<'YAML'
apiVersion: lucy/v1alpha1
kind: Flight
metadata: {name: boxed, namespace: acme}
spec:
  shape: research
  runway: desk
  delivery: report
  autonomy: owner
  goal: Write a two-line greeting and report it as your final answer.
  acceptance: The report is a two-line greeting.
YAML
lucy config reload
lucy attach 'acme/boxed#1'
```

When the run ends, check where it ran:

```sh
lucy events --run 'acme/boxed#1' | grep run.placed
lucy flights report acme/boxed
```

**You see** a `run.placed` event: the daemon verified the Pilot was inside the container before it
passed anything to it.

## What to know

- Each org's container handles one live run at a time.
- Give the container only the mounts and network access you want the Pilot to have. berth's
  firewall settings decide what it can reach.
- `lucy sandbox up acme`, `restart` and `down` change the container through lucy, which asks
  before stopping live sessions. It also stops a container it started after 30 idle minutes.
- After upgrading lucy, repeat `berth tool set` with the new version and restart the container.
- What the container does and does not protect is in [Security](../security.md).
