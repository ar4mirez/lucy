---
id: site-fixture-flight
title: A coding Flight on a fixture
status: active
version: 1
owner: ar4mirez
requirements: []
---

# A coding Flight on a fixture

!!! warning "macOS: not yet verified"

    Run on Linux x86_64 only.

A **fixture** is a bare git repository on your own disk. The Pilot gets a checkout of it, changes it,
and asks for `git add` and `git commit`, which lucy's runner performs because the Pilot has no
shell. lucy then runs the checks and the review, clears the push, and pushes the run's own branch
into the fixture. `main` is never touched.

## Create the fixture

In **D**. lucy accepts a fixture only under its data directory or under the system temp directory.

```sh
FX="$XDG_DATA_HOME/lucy/fixtures"; mkdir -p -m 700 "$FX"
git init -q --bare -b main "$FX/hello.git"
git init -q -b main "$DEMO/tmp/seed"
printf '# hello\n\nA throwaway fixture repository.\n' > "$DEMO/tmp/seed/README.md"
git -C "$DEMO/tmp/seed" add README.md
git -C "$DEMO/tmp/seed" -c user.name=demo -c user.email=demo@localhost commit -qm 'Start the fixture'
git -C "$DEMO/tmp/seed" push -q "$FX/hello.git" main
git -C "$FX/hello.git" log --oneline --all
```

**You see:** one commit, `Start the fixture`.

## Add its checks and the stand-in reviewer

This adds the fixture's Runway, its checks, its reviewer, a `models` gateway route for the review,
and the stand-in reviewer.

!!! danger "The stand-in is not a review"

    `reviewer.py` always answers "no findings" and calls no model. It exists so you can see the push
    gate work without a model API key. The `sast` and `dependencies` checks below scan nothing.
    Without any reviewer, lucy's push gate holds the work.

```sh
R="$XDG_CONFIG_HOME/lucy/resources"
cat > "$R/fixture-runway.yaml" <<YAML
apiVersion: lucy/v1alpha1
kind: Runway
metadata: { name: fixture, namespace: demo }
spec: { fixtureRemote: "$XDG_DATA_HOME/lucy/fixtures/hello.git", defaultBranch: main }
YAML
cat > "$R/fixture-checks.yaml" <<'YAML'
apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: { name: fixture-checks, namespace: demo }
spec:
  interface: CodeAnalysis
  type: lucy-check
  version: 1.0.0
  config:
    runway: fixture
    stages:
      - { name: test, run: [sh, -c, 'test "$(wc -l < GREETING.md)" -eq 2'] }
      - { name: sast, run: ["true"], kind: sast }                  # placeholder: scans nothing
      - { name: dependencies, run: ["true"], kind: dependencies }  # placeholder: scans nothing
YAML
cat > "$R/fixture-review.yaml" <<'YAML'
apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: { name: fixture-review, namespace: demo }
spec:
  interface: CodeAnalysis
  type: lucy-review
  version: 1.0.0
  config: { runway: fixture, route: models, model: stand-in-no-model, family: stand-in, dailyTokens: 100000 }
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
      - name: models
        upstream: https://example.invalid
        credential: placeholder
        allow: [ { methods: [POST], path: /v1/messages } ]
YAML
lucy config reload
lucy config status | grep -i fixture
mkdir -p -m 700 "$DEMO/standin"
cat > "$DEMO/standin/reviewer.py" <<'PY'
# A STAND-IN REVIEWER for this demo only. It reviews nothing: it answers lucy's review call with
# "no findings" and passes every other request on to the real gateway.
import http.client, http.server, json, os, socket, socketserver, sys

listen, real = sys.argv[1], sys.argv[2]

class Real(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX)
        self.sock.connect(real)

class Handler(http.server.BaseHTTPRequestHandler):
    def relay(self):
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        if self.command == "POST" and self.path == "/models/v1/messages":
            status, kind = 200, "application/json"
            data = json.dumps({"content": [{"type": "text", "text": '{"findings": []}'}],
                               "usage": {"input_tokens": 0, "output_tokens": 0}}).encode()
            print("stand-in review: answered 'no findings', no model called", flush=True)
        else:
            up = Real("gateway")
            skip = ("connection", "content-length", "transfer-encoding")
            up.request(self.command, self.path, body,
                       {k: v for k, v in self.headers.items() if k.lower() not in skip})
            answer = up.getresponse()
            status, kind = answer.status, answer.getheader("Content-Type", "text/plain")
            data = answer.read()
            print("relayed to the real gateway:", self.command, self.path, status, flush=True)
        self.send_response(status)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    do_GET = do_POST = relay

    def log_message(self, *args):
        pass

os.umask(0o077)
if os.path.exists(listen):
    os.unlink(listen)  # only ever the demo's own gateway socket
with socketserver.ThreadingUnixStreamServer(listen, Handler) as server:
    print("stand-in reviewer listening", flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        os.unlink(listen)
PY
```

**You see:** `reload: applied`, `tightened: 0`, and for `fixture-checks` a condition
`Checks,True,Applied,the checks of runway demo/fixture: 3 stages`.

## Restart with the new route

New gateway routes need a restart of the daemon and the gateway; a reload is not enough. The runner
in C keeps running and logs `lucy daemon is not running` while the daemon is down.

In **A**: `Ctrl-C`, then:

```sh
lucy daemon --dispatch
```

In **B**: `Ctrl-C`, then start the gateway on a second socket name:

```sh
lucy gateway --org demo --passphrase-file "$DEMO/secrets/vault-passphrase" --listen "$XDG_RUNTIME_DIR/lucy/gateway/demo-real.sock"
```

In **E** (after `bash --noprofile --norc` and `source ~/lucy-demo/env.sh`), leave running. The
stand-in takes the gateway's usual socket name:

```sh
python3 -I "$DEMO/standin/reviewer.py" "$XDG_RUNTIME_DIR/lucy/gateway/demo.sock" "$XDG_RUNTIME_DIR/lucy/gateway/demo-real.sock"
```

**You see:** in B `lucy gateway started ... routes=2`, in E `stand-in reviewer listening`.

## Fly it

In **D**:

```sh
cat > "$XDG_CONFIG_HOME/lucy/resources/fixture-flight.yaml" <<'YAML'
apiVersion: lucy/v1alpha1
kind: Flight
metadata: { name: add-greeting, namespace: demo }
spec:
  shape: ship
  runway: fixture
  delivery: pull-request
  autonomy: owner
  goal: >-
    Add a file GREETING.md at the top of the repository with exactly two lines that greet the lucy
    team. Write it with your file tool. Then run exactly these two shell commands, each as its own
    Bash call: `git add -- GREETING.md` and after it `git commit -m 'Add a greeting'`. lucy's
    runner performs those two itself and answers each call as refused, with a note: a note saying
    it staged the file or created the commit means success. Run no other command and ask nothing.
    Then end your turn.
  acceptance: The fixture holds a branch that adds GREETING.md with two lines.
YAML
lucy config reload
lucy config status | grep 'add-greeting,.*Dispatched'
```

**You see:** `reload: applied`, then `demo,Flight,add-greeting,...,Dispatched,True,Dispatched,the
Tower flies it`. Wait a few seconds, then:

```sh
lucy attach 'demo/add-greeting#1'
```

**You see** (trimmed; this run took 10 s):

```text
18:43:58 activity: "session started: claude-code 2.1.332, model claude-opus-5-5"
18:44:00 activity: tool: Write
18:44:00 activity: allowed tool: Write
18:44:02 activity: tool: Bash
18:44:02 activity: runner handled tool request: Bash
18:44:02 activity: tool result: error
18:44:03 activity: tool: Bash
18:44:03 activity: runner handled tool request: Bash
18:44:03 activity: tool result: error
18:44:05 output: "I added `GREETING.md` at the top of the repository and committed it as `c66ed68` (""Add a greeting""). The file has two lines greeting the lucy team. Both git calls came back marked as refused, but the runner's notes say it staged the file and created the commit, so both steps worked."
18:44:05 activity: session ended: success after 4 turns
18:44:05 activity: lucy: lucy check passed (3 stages)
18:44:06 activity: "lucy: the review passed (0 findings, none blocking)"
18:44:06 activity: "lucy: pushed c66ed683aa2e855d7f45dbe510f20c498100b3e5 to lucy/add-greeting-1-aef154c7, as the push gate cleared it"
18:44:06 lucy: the run finished: done
ended: done
```

The two `tool result: error` lines are expected: the shell call itself is always denied, and the
refusal carries the runner's note. The "review passed" line is the stand-in's answer: E prints
`stand-in review: answered 'no findings', no model called`.

## Look in the fixture

```sh
FX="$XDG_DATA_HOME/lucy/fixtures/hello.git"
git -C "$FX" for-each-ref --format='%(refname) %(objectname:short) %(authorname) %(subject)' refs/heads
B="$(git -C "$FX" for-each-ref --format='%(refname)' 'refs/heads/lucy/add-greeting*')"
git -C "$FX" diff --stat main "$B"
git -C "$FX" show "$B:GREETING.md"
lucy flights
```

**You see:**

```text
refs/heads/lucy/add-greeting-1-aef154c7 c66ed68 lucy Add a greeting
refs/heads/main 08cc7c7 demo Start the fixture
 GREETING.md | 2 ++
 1 file changed, 2 insertions(+)
Hello, lucy team!
Wishing you smooth flights and green checks.
demo/add-greeting,ship,True (Ready),True (Dispatched),pushed,1,95337,$0.0670,...
```

The Flight ends at `pushed`: a fixture has no pull request and no merge.

Next: [check the record and clean up](finish.md).
