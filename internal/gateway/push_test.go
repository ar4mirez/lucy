package gateway_test

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/gitpush"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/runner"
)

func TestReceivePackChecksAndConsumesAClearedPush(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	bare := filepath.Join(dir, "upstream.git")
	work := filepath.Join(dir, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	const repo, ref = "fixture/repository", "refs/heads/lucy/run"
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@localhost", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@localhost"}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", work}, args...)...)
		cmd.Env = env
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "--quiet", "--object-format=sha1")
	git("init", "--quiet", "--bare", "--object-format=sha1", bare)
	git("commit", "--quiet", "--allow-empty", "-m", "old")
	old := git("rev-parse", "HEAD")
	git("push", "--quiet", bare, "HEAD:"+ref)
	git("commit", "--quiet", "--allow-empty", "-m", "new")
	head := git("rev-parse", "HEAD")
	advert := git("receive-pack", "--stateless-rpc", "--advertise-refs", bare)

	// Let Git build the actual command packets and pack, but leave the bare ref at old.
	captured := make(chan []byte, 1)
	capture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.RawQuery == "service="+gitpush.Service {
			line := "# service=" + gitpush.Service + "\n"
			w.Header().Set("Content-Type", "application/x-git-receive-pack-advertisement")
			_, _ = fmt.Fprintf(w, "%04x%s0000%s", len(line)+4, line, advert)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		captured <- data
		http.Error(w, "capture only", http.StatusForbidden)
	}))
	t.Cleanup(capture.Close)
	cmd := exec.Command("git", "-C", work, "push", "--no-signed", "--", capture.URL+"/repo.git", "HEAD:"+ref)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err == nil || len(captured) != 1 {
		t.Fatalf("expected Git to send receive-pack data: %v: %s", err, out)
	}
	body := <-captured
	n, err := strconv.ParseInt(string(body[:4]), 16, 32)
	if err != nil {
		t.Fatal(err)
	}
	one := body[4:n]
	tail := body[n:]
	with := func(before, after string) []byte {
		newCommand := bytes.Replace(one, []byte(before), []byte(after), 1)
		return fmt.Appendf(nil, "%04x%s%s", len(newCommand)+4, newCommand, tail)
	}

	up := newUpstream(t)
	secret := token(t)
	up.reply = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != gitpush.Path(repo) || r.Method != http.MethodPost || r.URL.RawQuery != "" ||
			r.Header.Get("Authorization") != "Bearer "+secret || r.Header.Get(gateway.CapabilityHeader) != "" ||
			r.Header.Get("X-HTTP-Method-Override") != "" {
			t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		cmd := exec.CommandContext(r.Context(), "git", "receive-pack", "--stateless-rpc", bare)
		cmd.Env, cmd.Stdin = env, r.Body
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Errorf("receive-pack: %v: %s", err, stderr.String())
			http.Error(w, "receive-pack failed", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", gitpush.ResultType)
		_, _ = w.Write(out)
	}

	ctx := t.Context()
	payloads := append(gateway.Payloads(), policy.DecisionRecord{})
	payloads = append(payloads, capability.Payloads()...)
	payloads = append(payloads, runner.Payloads()...)
	reg, err := eventstore.NewRegistry(payloads...)
	if err != nil {
		t.Fatal(err)
	}
	store, err := eventstore.Open(ctx, filepath.Join(dir, "state", "db"), eventstore.Options{
		Registry: reg, Projectors: []eventstore.Projector{capability.Projector{}, runner.Projector{}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	broker := runner.NewBroker(store, nil)
	if err := broker.Submit(ctx, runner.Task{Run: "f#1", Org: "fixture", Project: "demo", Flight: "f", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	lease, ok, err := broker.Lease(ctx, "r", runner.PlacementContainer, "fixture", 5*time.Minute)
	if err != nil || !ok {
		t.Fatalf("lease: %v, %v", ok, err)
	}
	if _, err := broker.Placed(ctx, "r", lease.Run, lease.Fence, runner.ProcessName(lease.Run), "fixture", "now"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	issuer := &capability.Issuer{Store: store, Leases: broker, Now: func() time.Time { return now }}
	issue := func() (string, int64) {
		t.Helper()
		ev, err := store.Append(ctx, policy.Stream, eventstore.AnyVersion, "daemon", policy.DecisionRecord{})
		if err != nil {
			t.Fatal(err)
		}
		seq := ev[0].Seq
		var tok string
		err = broker.ClearPushWith(ctx, "r", lease.Run, lease.Fence, head, strings.TrimPrefix(ref, "refs/heads/"), seq,
			func(tx *eventstore.Tx) error {
				var err error
				tok, err = issuer.IssuePush(ctx, tx, "fixture", "push", capability.PushBinding{
					Run: lease.Run, Fence: lease.Fence, Decision: seq, Repository: repo, Ref: ref, OldSHA: old, NewSHA: head, Upstream: "example.com:" + up.port()})
				return err
			})
		if err != nil {
			t.Fatal(err)
		}
		return tok, seq
	}

	rt := gateway.Route{Name: "push", For: gateway.PushOnly, Upstream: "https://example.com:" + up.port(),
		Credential: "git", Scope: "repo:" + repo, Prefix: "Bearer ", Allow: []gateway.Rule{
			{Methods: []string{http.MethodPost}, Path: gitpush.Path(repo)},
			{Methods: []string{http.MethodPost}, Path: gitpush.Path("fixture/other")},
		}}
	other := rt
	other.Name = "other"
	ordinary := rt
	ordinary.Name, ordinary.For = "ordinary", ""
	ordinary.Allow = []gateway.Rule{{Methods: gateway.Methods, Path: "/"}}
	routes := []gateway.Route{rt, other, ordinary}
	rec := &gateway.StoreRecorder{Store: store, Capabilities: issuer}
	if err := rec.SetRoutes(map[string][]gateway.Route{"fixture": routes}); err != nil {
		t.Fatal(err)
	}
	certs := x509.NewCertPool()
	certs.AddCert(up.srv.Certificate())
	res := &resolver{hosts: map[string][]netip.Addr{"example.com": {loopback}}}
	gw, err := gateway.New(gateway.Config{Org: "fixture", Routes: routes, Recorder: rec, Credentials: creds{"fixture/git": secret},
		Resolver: res, TLS: &tls.Config{RootCAs: certs}, Addresses: testAddresses})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gw.Close)

	call := func(method, path, tok string, data []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(data))
		req.Header.Set("Content-Type", gitpush.RequestType)
		req.Header.Set(gateway.CapabilityHeader, tok)
		req.Header.Set("X-HTTP-Method-Override", "DELETE")
		w := httptest.NewRecorder()
		gw.ServeHTTP(w, req)
		return w
	}
	path := "/push" + gitpush.Path(repo)
	revoked, _ := issue()
	if _, err := issuer.Revoke(ctx, capability.ID(revoked), "owner", "test"); err != nil {
		t.Fatal(err)
	}
	if got := call(http.MethodPost, path, revoked, body); got.Code != http.StatusForbidden {
		t.Fatalf("revoked: %d %s", got.Code, got.Body)
	}
	expired, _ := issue()
	now = now.Add(2 * time.Minute)
	if got := call(http.MethodPost, path, expired, body); got.Code != http.StatusForbidden {
		t.Fatalf("expired: %d %s", got.Code, got.Body)
	}
	now = now.Add(-2 * time.Minute)
	tok, seq := issue()
	runToken, _, err := issuer.Issue(ctx, "fixture", lease.Run, lease.Fence, []string{"ordinary", "push"}, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, method, path, token string
		body                      []byte
	}{
		{"wrong ref", http.MethodPost, path, tok, with(ref, ref+"-other")},
		{"wrong old SHA", http.MethodPost, path, tok, with(old, strings.Repeat("a", 40))},
		{"wrong new SHA", http.MethodPost, path, tok, with(head, strings.Repeat("a", 40))},
		{"delete", http.MethodPost, path, tok, with(head, strings.Repeat("0", 40))},
		{"second update", http.MethodPost, path, tok, fmt.Appendf(nil, "%s%04x%s%s", body[:n], len(one)+4, one, tail)},
		{"malformed packet", http.MethodPost, path, tok, append([]byte("zzzz"), body[4:]...)},
		{"truncated pack prefix", http.MethodPost, path, tok, body[:n+6]},
		{"wrong repository", http.MethodPost, "/push" + gitpush.Path("fixture/other"), tok, body},
		{"wrong route", http.MethodPost, "/other" + gitpush.Path(repo), tok, body},
		{"ordinary route", http.MethodPost, "/ordinary/echo", tok, body},
		{"wrong verb", http.MethodPut, path, tok, body},
		{"discovery", http.MethodGet, "/push/" + repo + ".git/info/refs?service=" + gitpush.Service, tok, nil},
		{"query", http.MethodPost, path + "?extra=1", tok, body},
		{"run capability", http.MethodPost, path, runToken, body},
		{"run git push", http.MethodPost, "/ordinary" + gitpush.Path(repo), runToken, body},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := call(tc.method, tc.path, tc.token, tc.body)
			if got.Code != http.StatusForbidden {
				t.Fatalf("status %d: %s", got.Code, got.Body)
			}
		})
	}
	if got := up.count(); got != 0 || res.calls != 0 {
		t.Fatalf("refusals caused %d upstream requests and %d lookups", got, res.calls)
	}

	// A racing replay can pass an early verification but only one request may leave the gateway.
	replies := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { replies <- call(http.MethodPost, path, tok, body) }()
	}
	success := 0
	for range 2 {
		r := <-replies
		if r.Code == http.StatusOK && bytes.Contains(r.Body.Bytes(), []byte("unpack ok")) && bytes.Contains(r.Body.Bytes(), []byte("ok "+ref)) {
			success++
		} else if r.Code != http.StatusForbidden {
			t.Fatalf("status %d: %q", r.Code, r.Body)
		}
	}
	if got := git("--git-dir="+bare, "rev-parse", ref); got != head || success != 1 || up.count() != 1 {
		t.Fatalf("ref %s, successful pushes %d, upstream requests %d", got, success, up.count())
	}
	if r := call(http.MethodPost, path, tok, body); r.Code != http.StatusForbidden || up.count() != 1 {
		t.Fatalf("spent token: %d, upstream requests %d", r.Code, up.count())
	}
	evs, err := store.ReadStream(ctx, gateway.Stream("fixture"), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Type == (gateway.Forwarded{}).EventType() {
			f, err := eventstore.DecodeAs[gateway.PushForwarded](store.Registry(), ev)
			if err != nil || f.PushDecisionSeq != seq || f.Capability != capability.ID(tok) {
				t.Fatalf("forwarding event %+v: %v", f, err)
			}
			return
		}
	}
	t.Fatal("no forwarding event")
}
