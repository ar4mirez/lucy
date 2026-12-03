---
id: site-first-start
title: First start and first decision
status: active
version: 1
owner: ar4mirez
requirements: []
---

# First start and first decision

!!! warning "macOS: not yet verified"

    Run on Linux x86_64 only.

You will describe one org (`demo`), one Runway with no repository (`desk`) and one research Flight,
then start lucy.

## Configure one org

lucy's configuration is a set of resource files. In **D**:

```sh
R="$XDG_CONFIG_HOME/lucy/resources"; mkdir -p -m 700 "$XDG_CONFIG_HOME/lucy" "$R"
cat > "$R/org.yaml" <<'YAML'
apiVersion: lucy/v1alpha1
kind: Airspace
metadata: { name: demo, namespace: demo }
spec: { displayName: Demo }
YAML
cat > "$R/runway.yaml" <<'YAML'
apiVersion: lucy/v1alpha1
kind: Runway
metadata: { name: desk, namespace: demo }
spec: {}
YAML
cat > "$R/gateway.yaml" <<'YAML'
apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: { name: demo-gateway, namespace: demo }
spec:
  interface: SecretStore
  type: lucy-gateway
  version: 1.0.0
  config:
    routes:
      - name: placeholder
        upstream: https://example.invalid
        credential: placeholder
        allow: [ { methods: [GET], path: / } ]
YAML
cat > "$R/flight.yaml" <<'YAML'
apiVersion: lucy/v1alpha1
kind: Flight
metadata: { name: greeting, namespace: demo }
spec:
  shape: research
  runway: desk
  delivery: report
  autonomy: owner
  goal: >-
    Write a greeting of exactly two lines. First ask the owner, with your question tool, who the
    greeting is for. Then report the two lines as your final answer. Use no other tool.
  acceptance: The report is two lines that greet the person the owner named.
YAML
lucy config validate
(umask 077; head -c 24 /dev/urandom | base64 > "$DEMO/secrets/vault-passphrase"); chmod 400 "$DEMO/secrets/vault-passphrase"
```

**You see:** `result: all 4 valid`.

The gateway route here is a placeholder: nothing calls it, but the org's gateway also signs the
proofs and the audit export you make later.

## Start the daemon

In **A**, and leave it running:

```sh
lucy daemon --dispatch
```

**You see:** `flight dispatched flight=demo/Flight/greeting` and `lucy daemon serving`.

The daemon is the Tower. Without `--dispatch` it loads your Flights but starts none.

## Give the vault a value

In **D**, put a dummy value in the org's vault. The first `set` also sets the vault's passphrase,
here read from the file you just made. The flags must come before the credential's name.

```sh
lucy status
printf %s not-a-real-secret | lucy vault set --org demo --passphrase-file "$DEMO/secrets/vault-passphrase" placeholder
```

**You see:** `daemon: running`, `version: 0.16.1`, then `set: demo/placeholder`.

## Start the gateway and the runner

In **B**, leave running:

```sh
lucy gateway --org demo --passphrase-file "$DEMO/secrets/vault-passphrase"
```

In **C**, leave running:

```sh
lucy runner --org demo --harness claude-code
```

**You see in C:** `pinned=2.1.332`, `lucy runner started`, and within seconds
`the harness needs the owner first: the run is held, not started ... need=harness_login`.

## Your first decision

In **D**:

```sh
lucy flights
lucy decisions
```

**You see:** `demo/greeting,research,True (Ready),True (Dispatched),asking`, and one decision: the
Pilot could not start because the org's own home has no Claude login. lucy never copies your login;
it asks you. You answer it on the [next page](answer.md).

## What lucy refuses: a real repository

Try a Flight on a repository, also in D:

```sh
cat > "$XDG_CONFIG_HOME/lucy/resources/refused.yaml" <<'YAML'
apiVersion: lucy/v1alpha1
kind: Runway
metadata: { name: hello, namespace: demo }
spec: { repository: lucy-demo/hello }
---
apiVersion: lucy/v1alpha1
kind: Flight
metadata: { name: change, namespace: demo }
spec: { shape: ship, runway: hello, delivery: pull-request, autonomy: owner, goal: Add GREETING.md, acceptance: GREETING.md exists }
YAML
lucy config reload
lucy config status | grep 'change,.*Dispatched'
```

**You see:** `reload: applied`, then `Dispatched,False,TakeoverGate,... the takeover gate is
closed: no Flight is dispatched onto a real repository until ... the remote
"https://github.com/lucy-demo/hello.git" is not a local fixture`. Nothing is cloned or contacted.
`repository` always means a repository on GitHub; a local fixture is named with `fixtureRemote`
instead.

## Watch

```sh
lucy tui
```

**You see:** a header (`demo: ... flights ... decisions wait on you`) and four views: `1` flights,
`2` runs, `3` decisions, `4` events. On view 2, `Enter` on a run hands over to `lucy attach`: on a
live run `Ctrl-C` detaches and returns; an ended run prints how it ended and returns by itself (a
`Ctrl-C` then closes the dashboard). `q` quits. The dashboard only reads.

Next: [answer the Pilot](answer.md).
