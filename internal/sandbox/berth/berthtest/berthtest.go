// Package berthtest is a fake berth API server for tests: the endpoints of berth's documented API
// v1 that lucy uses, with berth's documented rules (berth's docs/api.md and docs/json.md). lucy's
// tests and CI talk only to it, never to a real berth or a container.
//
// It serves GET /v1, GET /v1/orgs/{org} and POST /v1/orgs/{org}/{up,restart,down}, answering with
// the documents berth documents (berth.api/v1, berth.info/v1, the operation's result) and
// failing with berth.error/v1: an unknown endpoint or org is 404, an argument the endpoint does not
// have is 400, a restart-class operation without `confirm` set to the org's name, or on a
// read-only server, is 403, and a restart of a stopped org is 409.
//
// It also serves berth#216's supervised processes (POST, GET and DELETE
// /v1/orgs/{org}/processes/{name}), an org's socket mounts and pinned tools (GET), and the placement
// keys (GET /v1/placement/keys), and what a container holds (GET /v1/orgs/{org}/inspect, as a test
// sets it), and berth 0.17.0's managed checkouts (GET /v1/orgs/{org}/checkouts and PUT of one) with
// the registered repos they must be of (GET /v1/orgs/{org}/repos, RegisterRepo), signing placement tokens with a fixed test key (PlacementToken),
// never a real one.
package berthtest

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// Call is one request the server received.
type Call struct {
	Method string
	Path   string
	Body   string
}

// Server is a fake berth API.
type Server struct {
	// Socket is the Unix socket it listens on.
	Socket string

	srv *httptest.Server

	mu       sync.Mutex
	orgs     map[string]bool   // org -> running
	started  map[string]string // org -> the start time its sheet reports, when set (SetStartedAt)
	fail     map[string]error  // org -> the next operation fails with this
	readOnly bool
	version  string
	calls    []Call

	procs   map[string]map[string]*proc // org -> name -> its supervised process
	mounts  map[string][]map[string]any // org -> its socket mounts, as berth.mounts/v1 lists them
	tools   map[string][]map[string]any // org -> its pinned tools, as berth.tools/v1 lists them
	inspect map[string]Inspection       // org -> what its running container holds (SetInspection)
	nextPID int

	repos     map[string][]string   // org -> its registered repos, as host/owner/name (RegisterRepo)
	checkouts map[string][]Checkout // org -> its managed checkouts
	egress    map[string]*egressOrg // nil on a server without the egress endpoints
}

// Checkout is a managed checkout's registration, as berth.checkouts/v1 lists it.
type Checkout struct {
	Prefix    string `json:"prefix"`
	Repo      string `json:"repo"`
	Relay     string `json:"relay"`
	SocketDir string `json:"socket_dir"`
	Active    bool   `json:"active"`
}

// RegisterRepo registers repo (host/owner/name) for org, as `berth repo add --no-clone` does.
func (s *Server) RegisterRepo(org, repo string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.repos[org] = append(s.repos[org], strings.ToLower(repo))
}

// Checkouts returns org's managed checkouts as they are registered.
func (s *Server) Checkouts(org string) []Checkout {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listCheckouts(org)
}

// listCheckouts is org's checkouts, each active while its repo is registered. The caller holds s.mu.
func (s *Server) listCheckouts(org string) []Checkout {
	out := append([]Checkout{}, s.checkouts[org]...)
	for i := range out {
		out[i].Active = slices.Contains(s.repos[org], out[i].Repo)
	}
	return out
}

// SetVersion sets the version GET /v1 reports.
func (s *Server) SetVersion(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.version = v
}

type proc struct {
	argv      []string
	envNames  []string
	placement bool
	state     string
	pid       int
	started   string
	exit      *int
}

// StartedAt is when a running org's container was started, as the fake reports it.
const StartedAt = "2026-12-02T09:00:00Z"

// KeyID names the fake's placement key; its seed is fixed and only ever used in tests.
const KeyID = "test-placement-key"

var placementKey = ed25519.NewKeyFromSeed([]byte("berthtest placement key seed 32b"))

// PlacementToken is the token berth would give org's supervised process, issued at now for
// fifteen minutes and naming the running container's start, signed with the fake's test key.
// Fields in tweak, when set, change the claims before signing, to forge a bad token.
func PlacementToken(org, process string, now time.Time, tweak func(map[string]any)) string {
	claims := map[string]any{"iss": "berth", "org": org, "container": "test-container-" + org, "container_started_at": StartedAt,
		"process": process, "iat": now.Unix(), "exp": now.Add(15 * time.Minute).Unix(), "nonce": "00112233"}
	if tweak != nil {
		tweak(claims)
	}
	enc := base64.RawURLEncoding
	h, _ := json.Marshal(map[string]string{"alg": "EdDSA", "typ": "berth-placement+jwt", "kid": KeyID})
	c, _ := json.Marshal(claims)
	signing := enc.EncodeToString(h) + "." + enc.EncodeToString(c)
	return signing + "." + enc.EncodeToString(ed25519.Sign(placementKey, []byte(signing)))
}

// AddMount adds a socket mount to org, applied when applied.
func (s *Server) AddMount(org, name, source, target string, applied bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mounts[org] = append(s.mounts[org], map[string]any{"name": name, "source": source, "target": target, "mode": "rw", "applied": applied})
}

// ClearMounts removes org's mounts.
func (s *Server) ClearMounts(org string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.mounts, org)
}

// PinTool pins a tool in org, installed when installed.
func (s *Server) PinTool(org, name, source, version string, installed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tools[org] = append(s.tools[org], map[string]any{"name": name, "source": source, "version": version, "installed": installed})
}

// Var is a variable in a container, as berth.inspect/v1 lists it.
type Var struct {
	Name    string `json:"name"`
	Source  string `json:"source"`
	Process string `json:"process"`
	Kind    string `json:"kind"`
}

// Mounted is a mount in a container, as berth.inspect/v1 lists it.
type Mounted struct {
	Kind     string   `json:"kind"`
	Target   string   `json:"target"`
	ReadOnly bool     `json:"read_only"`
	Flags    []string `json:"flags"`
}

// Inspection is what a running org's container holds. Unknown names the sources berth couldn't
// see, with why.
type Inspection struct {
	Environment []Var
	Mounts      []Mounted
	Unknown     map[string]string
}

// SetInspection sets what org's container holds while it runs: nothing until set.
func (s *Server) SetInspection(org string, i Inspection) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inspect[org] = i
}

// Exit ends org's process name with code, as its program exiting would.
func (s *Server) Exit(org, name string, code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.procs[org][name]; ok {
		p.state, p.pid, p.exit = "exited", 0, &code
	}
}

// Placement reports whether org's process name was started with a placement token.
func (s *Server) Placement(org, name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.procs[org][name]
	return ok && p.placement
}

// Start starts a fake berth on a Unix socket in a new short-lived directory, with orgs, all
// stopped. It is closed when the test ends.
func Start(t testing.TB, orgs ...string) *Server {
	t.Helper()
	// A Unix socket path is limited to about 100 bytes, so the directory is a short one under the
	// system temp dir rather than t.TempDir.
	dir, err := os.MkdirTemp("", "berth")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // a temp dir this function made
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	sock := filepath.Join(dir, "berth.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Socket: sock, orgs: map[string]bool{}, started: map[string]string{}, fail: map[string]error{}, version: "0.17.0",
		procs: map[string]map[string]*proc{}, mounts: map[string][]map[string]any{}, tools: map[string][]map[string]any{},
		inspect: map[string]Inspection{}, repos: map[string][]string{}, checkouts: map[string][]Checkout{}, nextPID: 4000}
	for _, o := range orgs {
		s.orgs[o] = false
	}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	s.srv.Listener = l
	s.srv.Start()
	t.Cleanup(s.srv.Close)
	return s
}

// SetRunning sets whether org is up.
func (s *Server) SetRunning(org string, running bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orgs[org] = running
}

// Running reports whether org is up.
func (s *Server) Running(org string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.orgs[org]
}

// SetStartedAt sets the start time org's sheet reports while it runs, instead of StartedAt: an
// empty at makes the sheet report none. It is how a test restarts a container outside lucy.
func (s *Server) SetStartedAt(org, at string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started[org] = at
}

// SetReadOnly makes the server refuse every change, as `berth --read-only serve` does.
func (s *Server) SetReadOnly(ro bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readOnly = ro
}

// FailNext makes the next operation on org fail with a 500 `failed` error carrying err's text.
func (s *Server) FailNext(org string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[org] = err
}

// Calls returns the requests received so far.
func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// Changes returns the requests received so far that were not reads.
func (s *Server) Changes() []Call {
	var out []Call
	for _, c := range s.Calls() {
		if c.Method != http.MethodGet {
			out = append(out, c)
		}
	}
	return out
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, Call{Method: r.Method, Path: r.URL.EscapedPath(), Body: string(body)})
	if r.Header.Get("Authorization") != "" {
		// The socket takes no token; a caller sending one is confused about where it is.
		fail(w, http.StatusBadRequest, "usage", "the socket takes no token", "")
		return
	}
	if len(r.URL.Query()) > 0 { // none of these endpoints takes a query argument
		fail(w, http.StatusBadRequest, "usage", "unknown argument", "")
		return
	}
	path := r.URL.EscapedPath()
	switch {
	case path == "/v1" && r.Method == http.MethodGet:
		writeJSON(w, map[string]any{"schema": "berth.api/v1", "version": s.version, "read_only": s.readOnly,
			"writes": !s.readOnly, "restarts": !s.readOnly, "admin": !s.readOnly})
		return
	case path == "/v1/placement/keys" && r.Method == http.MethodGet:
		writeJSON(w, map[string]any{"schema": "berth.placement-keys/v1", "keys": []map[string]any{{"id": KeyID, "alg": "Ed25519",
			"public_key": base64.StdEncoding.EncodeToString(placementKey.Public().(ed25519.PublicKey)), "not_after": "2099-01-01T00:00:00Z"}}})
		return
	case strings.HasPrefix(path, "/v1/orgs/"):
		org, op, _ := strings.Cut(strings.TrimPrefix(path, "/v1/orgs/"), "/")
		running, known := s.orgs[org]
		if s.egress != nil && (op == "egress" && r.Method == http.MethodGet ||
			strings.HasPrefix(op, "egress/") && (r.Method == http.MethodPut || r.Method == http.MethodDelete)) {
			s.serveEgress(w, r.Method, org, strings.TrimPrefix(op, "egress/"), known, running, body)
			return
		}
		if name, ok := strings.CutPrefix(op, "processes/"); ok {
			s.process(w, r.Method, org, name, known, running, body)
			return
		}
		if prefix, ok := strings.CutPrefix(op, "checkouts/"); ok && r.Method == http.MethodPut {
			s.setCheckout(w, org, prefix, known, body)
			return
		}
		switch {
		case (op == "checkouts" || op == "repos") && r.Method == http.MethodGet:
			if !known {
				fail(w, http.StatusNotFound, "not-found", "unknown org '"+org+"'", "run: berth org create "+org)
				return
			}
			if op == "checkouts" {
				writeJSON(w, map[string]any{"schema": "berth.checkouts/v1", "org": org, "checkouts": s.listCheckouts(org)})
				return
			}
			repos := []map[string]any{}
			for _, repo := range s.repos[org] {
				dir := repo[strings.LastIndex(repo, "/")+1:]
				repos = append(repos, map[string]any{"dir": dir, "repo": repo, "url": "git@github.com:" + strings.TrimPrefix(repo, "github.com/") + ".git",
					"local": false, "branch": "", "state": "missing", "changed": nil})
			}
			writeJSON(w, map[string]any{"schema": "berth.repos/v1", "org": org, "repos": repos, "policy": "enforce",
				"unregistered": []string{}, "quarantine_dir": "/tmp/quarantine", "quarantined": []string{}})
			return
		case (op == "mounts" || op == "tools") && r.Method == http.MethodGet:
			if !known {
				fail(w, http.StatusNotFound, "not-found", "unknown org '"+org+"'", "run: berth org create "+org)
				return
			}
			list := s.mounts[org]
			if op == "tools" {
				list = s.tools[org]
			}
			if list == nil {
				list = []map[string]any{}
			}
			doc := map[string]any{"schema": "berth." + op + "/v1", "org": org, op: list}
			if op == "mounts" {
				pending := false
				for _, m := range list {
					pending = pending || m["applied"] == false
				}
				doc["pending"] = pending
			}
			writeJSON(w, doc)
			return
		case op == "inspect" && r.Method == http.MethodGet:
			if !known {
				fail(w, http.StatusNotFound, "not-found", "unknown org '"+org+"'", "run: berth org create "+org)
				return
			}
			s.inspectDoc(w, org, running)
			return
		case op == "" && r.Method == http.MethodGet:
			if !known {
				fail(w, http.StatusNotFound, "not-found", "unknown org '"+org+"'", "run: berth org create "+org)
				return
			}
			at, set := s.started[org] // serve holds s.mu
			s.info(w, org, running, at, set)
			return
		case (op == "up" || op == "restart" || op == "down") && r.Method == http.MethodPost:
			s.operate(w, org, op, known, running, body)
			return
		}
	}
	fail(w, http.StatusNotFound, "not-found", "no "+r.Method+" "+r.URL.Path+" in this API", "GET /v1/openapi.json lists the endpoints")
}

// inspectDoc is berth.inspect/v1: a stopped org is not inspected, and every source is unknown.
func (s *Server) inspectDoc(w http.ResponseWriter, org string, running bool) {
	i, state, reason := s.inspect[org], "running", ""
	if !running {
		i, state, reason = Inspection{}, "stopped", "the container isn't running"
	}
	sources := []map[string]string{}
	for _, n := range []string{"image", "compose", "org", "processes"} {
		why := i.Unknown[n]
		if !running {
			why = reason
		}
		status := "inspected"
		if why != "" {
			status = "unknown"
		}
		sources = append(sources, map[string]string{"name": n, "status": status, "reason": why})
	}
	env, mounts := append([]Var{}, i.Environment...), []Mounted{}
	for _, m := range i.Mounts {
		if m.Flags == nil {
			m.Flags = []string{}
		}
		mounts = append(mounts, m)
	}
	writeJSON(w, map[string]any{"schema": "berth.inspect/v1", "org": org, "state": state, "inspected": running, "reason": reason,
		"sources": sources, "environment": env, "mounts": mounts})
}

func (s *Server) info(w http.ResponseWriter, org string, running bool, startedAt string, set bool) {
	state, remote, started := "stopped", "", any(nil)
	if running {
		state, remote, started = "running", "https://claude.ai/code?environment=env_test", StartedAt
		switch {
		case set && startedAt == "":
			started = nil
		case set:
			started = startedAt
		}
	}
	writeJSON(w, map[string]any{
		"schema": "berth.info/v1", "org": org, "container": "claude-" + org, "state": state, "remote_url": remote, "started_at": started,
		"address": "127.0.0.1", "local_only": true, "ssh_port": 2201, "ttyd_port": 7701, "user": "node",
		"ssh_host": "claude-" + org, "git_public_key": "ssh-ed25519 AAAAtest claude-" + org + "@test", "tunnel": nil,
	})
}

func (s *Server) operate(w http.ResponseWriter, org, op string, known, running bool, body []byte) {
	var args map[string]json.RawMessage
	if len(body) > 0 {
		if err := json.Unmarshal(body, &args); err != nil {
			fail(w, http.StatusBadRequest, "usage", "the body is not a JSON object", "")
			return
		}
	}
	for k := range args {
		if k != "confirm" {
			fail(w, http.StatusBadRequest, "usage", "unknown argument "+k, "")
			return
		}
	}
	if !known {
		fail(w, http.StatusNotFound, "not-found", "unknown org '"+org+"'", "run: berth org create "+org)
		return
	}
	if s.readOnly {
		fail(w, http.StatusForbidden, "refused", "the server is read-only", "")
		return
	}
	var confirm string
	if c, ok := args["confirm"]; ok {
		if json.Unmarshal(c, &confirm) != nil {
			fail(w, http.StatusBadRequest, "usage", "confirm is not a string", "")
			return
		}
	}
	if confirm != org {
		what := map[string]string{"up": "recreates", "restart": "recreates", "down": "stops and removes"}[op]
		fail(w, http.StatusForbidden, "refused", op+" "+what+" claude-"+org+", which stops the work running in it",
			`set "confirm": "`+org+`" to agree`)
		return
	}
	if op == "restart" && !running {
		fail(w, http.StatusConflict, "not-running", org+" is not running", "run: berth up "+org)
		return
	}
	if err, ok := s.fail[org]; ok {
		delete(s.fail, org)
		fail(w, http.StatusInternalServerError, "failed", err.Error(), "")
		return
	}
	s.orgs[org] = op != "down"
	doc := map[string]any{"org": org, "output": op + " " + org + ": done\n"}
	if op != "down" {
		doc["image"] = "berth/claude-env:test"
	}
	writeJSON(w, doc)
}

// setCheckout is `repo checkouts <org> add` over the API: refused on a read-only server, for a
// repo not registered, and for a socket dir outside the org's socket mounts.
func (s *Server) setCheckout(w http.ResponseWriter, org, prefix string, known bool, body []byte) {
	var args struct {
		Repo      string `json:"repo"`
		Relay     string `json:"relay"`
		SocketDir string `json:"socket_dir"`
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	switch {
	case dec.Decode(&args) != nil || args.Repo == "" || args.Relay == "" || args.SocketDir == "" || !strings.HasSuffix(prefix, "-"):
		fail(w, http.StatusBadRequest, "usage", "repo, relay and socket_dir are needed, and a prefix ending in -", "")
		return
	case !known:
		fail(w, http.StatusNotFound, "not-found", "unknown org '"+org+"'", "run: berth org create "+org)
		return
	case s.readOnly:
		fail(w, http.StatusForbidden, "refused", "the server is read-only", "")
		return
	}
	repo := strings.ToLower(args.Repo)
	if strings.Count(repo, "/") == 1 {
		repo = "github.com/" + repo
	}
	if !slices.Contains(s.repos[org], repo) {
		fail(w, http.StatusConflict, "state", repo+" isn't a registered repo of "+org+": a checkout is of one the org may already use",
			"run: berth repo add "+org+" "+repo+" --no-clone")
		return
	}
	mounted := false
	for _, m := range s.mounts[org] {
		target, _ := m["target"].(string)
		dir := filepath.Dir(target)
		mounted = mounted || args.SocketDir == dir || strings.HasPrefix(args.SocketDir, dir+"/")
	}
	if !mounted {
		fail(w, http.StatusConflict, "state", "socket dir "+args.SocketDir+" isn't in one of "+org+"'s socket mounts", "")
		return
	}
	c := Checkout{Prefix: prefix, Repo: repo, Relay: args.Relay, SocketDir: args.SocketDir}
	if i := slices.IndexFunc(s.checkouts[org], func(x Checkout) bool { return x.Prefix == prefix }); i >= 0 {
		s.checkouts[org][i] = c
	} else {
		s.checkouts[org] = append(s.checkouts[org], c)
	}
	writeJSON(w, map[string]any{"schema": "berth.checkout/v1", "org": org, "prefix": prefix, "repo": repo, "relay": args.Relay, "socket_dir": args.SocketDir})
}

// process serves berth#216's supervised processes, with berth's documented rules: a name of
// lowercase letters, digits and dashes up to 32; a start only in a running org, of a name not
// running already, with argv and only the documented arguments; never on a read-only server.
func (s *Server) process(w http.ResponseWriter, method, org, name string, known, running bool, body []byte) {
	valid := name != "" && len(name) <= 32 && !strings.HasPrefix(name, "-")
	for _, r := range name {
		valid = valid && (r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-')
	}
	switch {
	case !valid:
		fail(w, http.StatusBadRequest, "usage", "a process name is lowercase letters, digits and dashes, up to 32", "")
		return
	case !known:
		fail(w, http.StatusNotFound, "not-found", "unknown org '"+org+"'", "run: berth org create "+org)
		return
	}
	p := s.procs[org][name]
	switch method {
	case http.MethodGet:
		if p == nil {
			fail(w, http.StatusNotFound, "not-found", "no process "+name+" in "+org, "")
			return
		}
		writeJSON(w, s.procDoc(org, name, p))
	case http.MethodDelete:
		if s.readOnly {
			fail(w, http.StatusForbidden, "refused", "the server is read-only", "")
			return
		}
		if p == nil {
			fail(w, http.StatusNotFound, "not-found", "no process "+name+" in "+org, "")
			return
		}
		if p.exit == nil {
			code := 143
			p.state, p.pid, p.exit = "exited", 0, &code
		}
		delete(s.procs[org], name)
		writeJSON(w, s.procDoc(org, name, p))
	case http.MethodPost:
		var args struct {
			Argv      []string          `json:"argv"`
			Cwd       string            `json:"cwd"`
			Env       map[string]string `json:"env"`
			Placement bool              `json:"placement"`
			Restart   string            `json:"restart"`
			StopGrace *int              `json:"stop_grace_seconds"`
		}
		dec := json.NewDecoder(strings.NewReader(string(body)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&args); err != nil || len(args.Argv) == 0 || args.Argv[0] == "" {
			fail(w, http.StatusBadRequest, "usage", "argv is needed, and only argv, cwd, env, placement, restart and stop_grace_seconds are taken", "")
			return
		}
		if (args.Restart != "" && args.Restart != "never" && args.Restart != "on-failure") || (args.StopGrace != nil && (*args.StopGrace < 1 || *args.StopGrace > 300)) ||
			(args.Cwd != "" && !strings.HasPrefix(args.Cwd, "/")) {
			fail(w, http.StatusBadRequest, "usage", "restart is never or on-failure, stop_grace_seconds 1 to 300, cwd absolute", "")
			return
		}
		if s.readOnly {
			fail(w, http.StatusForbidden, "refused", "the server is read-only", "")
			return
		}
		if !running {
			fail(w, http.StatusConflict, "state", org+" is not running", "run: berth up "+org)
			return
		}
		if p != nil && p.exit == nil {
			fail(w, http.StatusConflict, "state", "process "+name+" is running already", "")
			return
		}
		names := make([]string, 0, len(args.Env))
		for k := range args.Env {
			names = append(names, k)
		}
		sort.Strings(names)
		s.nextPID++
		p = &proc{argv: args.Argv, envNames: names, placement: args.Placement, state: "running", pid: s.nextPID, started: time.Now().UTC().Format(time.RFC3339)}
		if s.procs[org] == nil {
			s.procs[org] = map[string]*proc{}
		}
		s.procs[org][name] = p
		writeJSON(w, s.procDoc(org, name, p))
	default:
		fail(w, http.StatusNotFound, "not-found", "no such endpoint", "")
	}
}

func (s *Server) procDoc(org, name string, p *proc) map[string]any {
	doc := map[string]any{"schema": "berth.process/v1", "org": org, "name": name, "argv": p.argv, "env_names": p.envNames,
		"state": p.state, "pid": nil, "started_at": p.started, "exit_code": nil, "restarts": 0}
	if p.pid != 0 {
		doc["pid"] = p.pid
	}
	if p.exit != nil {
		doc["exit_code"] = *p.exit
	}
	return doc
}

// ErrInjected is an error a test may pass to FailNext.
var ErrInjected = errors.New("the container engine failed")

func fail(w http.ResponseWriter, status int, kind, msg, hint string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"schema": "berth.error/v1", "kind": kind, "code": 1, "message": msg, "hint": hint})
}

func writeJSON(w http.ResponseWriter, doc any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(doc)
}
