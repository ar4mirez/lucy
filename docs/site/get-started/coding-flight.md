---
id: site-coding-flight
title: Run a coding Flight
status: active
version: 1
owner: ar4mirez
requirements: []
---

# Run a coding Flight

A **ship** Flight changes code. Here the Pilot adds a file to a practice repository on your disk.
lucy then runs your checks, has a model review the commit, and pushes it to a new branch. `main`
is never touched.

You need [the first Flight](first-flight.md) working. If its daemon and runner are still running,
stop both with `Ctrl-C`.

## 1. Make a practice repository

A practice repository is a bare git repository under lucy's data directory. lucy calls it a
**fixture**.

```sh
LUCY_DATA="${XDG_DATA_HOME:-$HOME/.local/share}/lucy"
FX="$LUCY_DATA/fixtures/hello.git"
(umask 077; mkdir -p "$LUCY_DATA/fixtures")
git init -q --bare -b main "$FX"
seed="$(mktemp -d)"
git init -q -b main "$seed"
echo '# hello' > "$seed/README.md"
git -C "$seed" add README.md
git -C "$seed" -c user.name=you -c user.email=you@localhost commit -qm 'Start'
git -C "$seed" push -q "$FX" main
git -C "$FX" log --oneline
```

**You see** one commit.

## 2. Describe the repository, its checks and its reviewer

The gateway's route to Claude differs by one line between the two kinds of
[model access](model-access.md#store-a-credential-for-the-gateway). Set yours:

=== "Claude subscription"

    ```sh
    AUTH_LINE='prefix: "Bearer "'
    ```

=== "Anthropic API key"

    ```sh
    AUTH_LINE='header: x-api-key'
    ```

Then, in the same terminal, save the config:

```sh
LUCY_CONFIG="${XDG_CONFIG_HOME:-$HOME/.config}/lucy"
FX="${XDG_DATA_HOME:-$HOME/.local/share}/lucy/fixtures/hello.git"
cat > "$LUCY_CONFIG/resources/hello.yaml" <<YAML
apiVersion: lucy/v1alpha1
kind: Runway
metadata: {name: hello, namespace: acme}
spec:
  fixtureRemote: "$FX"
  defaultBranch: main
---
apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: {name: hello-checks, namespace: acme}
spec:
  interface: CodeAnalysis
  type: lucy-check
  version: 1.0.0
  config:
    runway: hello
    stages:
      - {name: test, run: [test, -s, GREETING.md]}
      - {name: sast, run: ["true"], kind: sast}
      - {name: dependencies, run: ["true"], kind: dependencies}
---
apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: {name: hello-review, namespace: acme}
spec:
  interface: CodeAnalysis
  type: lucy-review
  version: 1.0.0
  config: {runway: hello, route: models, model: claude-sonnet-5-5, family: anthropic, dailyTokens: 400000}
YAML
cat > "$LUCY_CONFIG/resources/gateway.yaml" <<YAML
apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: {name: gateway, namespace: acme}
spec:
  interface: SecretStore
  type: lucy-gateway
  version: 1.0.0
  config:
    routes:
      - name: models
        upstream: https://api.anthropic.com
        credential: anthropic
        $AUTH_LINE
        allow: [{methods: [POST], path: /v1/messages}]
YAML
lucy config validate
```

**You see:** `result: all 7 valid`.

- **Checks** are commands lucy runs on the Pilot's work. lucy pushes only when a security scan
  (`sast`) and a dependency scan (`dependencies`) are configured. `true` is a placeholder that
  scans nothing: use real scanners on real code.
- **The reviewer** is a model call that looks for problems before the push. It is billed to your
  account, up to the daily token budget.

## 3. Store the credential

lucy encrypts the vault with a passphrase. Make one, keep a copy in your password manager, and
keep the file outside lucy's data directory:

```sh
PASS_FILE="$HOME/.lucy-vault-passphrase"
[ -e "$PASS_FILE" ] || (umask 077; head -c 24 /dev/urandom | base64 > "$PASS_FILE")
chmod 400 "$PASS_FILE"
```

**Terminal 1**, start the daemon and leave it running:

```sh
lucy daemon --dispatch
```

**Terminal 4**, store the token or API key. Typing is hidden:

```sh
PASS_FILE="$HOME/.lucy-vault-passphrase"
printf 'Paste the token or key, then Enter: '; stty -echo; IFS= read -r secret; stty echo; echo
printf %s "$secret" | lucy vault set --org acme --passphrase-file "$PASS_FILE" anthropic
unset secret
```

**You see:** `set: acme/anthropic`.

## 4. Start the gateway and the runner

**Terminal 3**, the gateway:

```sh
lucy gateway --org acme --passphrase-file "$HOME/.lucy-vault-passphrase"
```

**You see** `lucy gateway started` with `routes=1`.

**Terminal 2**, the runner:

```sh
lucy runner --org acme --harness claude-code
```

## 5. Add the Flight

**Terminal 4:**

```sh
LUCY_CONFIG="${XDG_CONFIG_HOME:-$HOME/.config}/lucy"
cat > "$LUCY_CONFIG/resources/greeting.yaml" <<'YAML'
apiVersion: lucy/v1alpha1
kind: Flight
metadata: {name: greeting, namespace: acme}
spec:
  shape: ship
  runway: hello
  delivery: pull-request
  autonomy: owner
  goal: >-
    Add a file GREETING.md at the top of the repository with two lines that greet the team.
    Write it with your file tool. Then run exactly these two shell commands, each as its own
    Bash call: `git add -- GREETING.md` and then `git commit -m 'Add a greeting'`. lucy
    performs them itself and answers each call as refused, with a note: a note saying it staged
    the file or created the commit means success. Run no other command. Then end your turn.
  acceptance: A new branch adds GREETING.md with two lines.
YAML
lucy config reload
lucy flights
```

The goal spells out the two git commands because a Pilot on your machine has no shell. On a
practice repository lucy runs `git add -- <one file>` and `git commit -m '<message>'` for it, and
refuses every other command.

Watch the run:

```sh
lucy attach 'acme/greeting#1'
```

**You see** the Pilot write the file, `lucy check passed (3 stages)`, `the review passed`,
`pushed ... to lucy/greeting-1-...`, then `ended: done`.

## 6. Look at the result

```sh
FX="${XDG_DATA_HOME:-$HOME/.local/share}/lucy/fixtures/hello.git"
branch="$(git -C "$FX" for-each-ref --format='%(refname:short)' 'refs/heads/lucy/greeting-*')"
git -C "$FX" show "$branch:GREETING.md"
lucy flights
lucy proof show 'acme/greeting#1' | head -6
lucy audit verify
```

**You see** the two lines; the Flight in state `pushed`; a signed proof of the push with
`verified: true`; and `audit: verified`.

That is the whole loop: a task, an agent, checks, a review, a push, and a record of each step.

## Try it on your own code

Point a fixture at a copy of a repository you have locally:

```sh
LUCY_DATA="${XDG_DATA_HOME:-$HOME/.local/share}/lucy"
git clone --bare /path/to/your/repo "$LUCY_DATA/fixtures/myrepo.git"
```

Add a `Runway` with `fixtureRemote` set to that path and `defaultBranch` set to your branch, give
it `lucy-check` and `lucy-review` bindings with your own test command and scanners, and write a
new Flight. To take the result back, fetch the branch from inside your repository:

```sh
git fetch "$LUCY_DATA/fixtures/myrepo.git" 'refs/heads/lucy/*:refs/remotes/lucy/*'
```

!!! warning

    The checks run on your machine as your user, on files the Pilot wrote.

## Clean up

Press `Ctrl-C` in terminals 3, 2 and 1. To remove the practice Flight and its repository settings,
delete `hello.yaml` and `greeting.yaml` from the `resources/` directory. Keep `acme.yaml` and
`gateway.yaml` for later pages.

## Next

- [Everyday commands](../using/cli.md) and the [dashboard](../using/tui.md).
- [Run Pilots in containers](../how-to/containers.md), for a Pilot with a shell, isolated from
  your machine.
- [Work on a real repository](../how-to/takeover.md).
