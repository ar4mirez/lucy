package github_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/forge/github"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/supervise"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

const (
	org       = "fixture"
	project   = "web"
	runway    = org + "/" + project
	ownerRepo = "fixture/repository"
	repoPath  = "/repos/" + ownerRepo
	pullPath  = repoPath + "/pulls/1"
	branch    = "topic"
	bot       = "fixture[bot]"
	secret    = "fixture-upstream-marker"
)

var (
	initialHead = strings.Repeat("a", 40)
	baseSHA     = strings.Repeat("b", 40)
	mergeSHA    = strings.Repeat("c", 40)
	newHead     = strings.Repeat("d", 40)
)

//go:embed testdata/*.json
var fixtures embed.FS

func fixture(name string) []byte {
	data, err := fixtures.ReadFile("testdata/" + name + ".json")
	if err != nil {
		panic(err)
	}
	return data
}

type fakeReply struct {
	status int
	body   []byte
	header http.Header
}

type fakeGitHub struct {
	t     *testing.T
	mu    sync.Mutex
	calls map[string]int
	fault map[string][]fakeReply
	last  string

	open, merged, dirty, mergeableUnknown, behind bool
	loseMerge, refuseMerge, moveDuringMerge       bool
	updatePending                                 bool
	openRace                                      bool
	pinnedCheck                                   bool
	linkedIssue, closed, graphPages               bool
	head, mergedBy, body, base, mergeMethod       string
}

func newFake(t *testing.T) *fakeGitHub {
	return &fakeGitHub{t: t, calls: make(map[string]int), fault: make(map[string][]fakeReply),
		pinnedCheck: true, head: initialHead, body: "Example pull request", base: "main"}
}

func (f *fakeGitHub) edit(change func(*fakeGitHub)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *fakeGitHub) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[key]
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+secret {
		f.t.Error("upstream request lacked the gateway credential")
	}
	for _, h := range []string{gateway.CapabilityHeader, gateway.DecisionHeader, gateway.HeadSHAHeader} {
		if r.Header.Get(h) != "" {
			f.t.Errorf("upstream received gateway header %s", h)
		}
	}
	key := r.Method + " " + r.URL.Path
	var readFirst string
	switch key {
	case "POST " + repoPath + "/pulls":
		readFirst = "GET " + repoPath + "/pulls"
	case "PUT " + pullPath + "/merge", "PUT " + pullPath + "/update-branch":
		readFirst = "GET " + pullPath
	case "PATCH " + repoPath + "/issues/7":
		readFirst = "GET " + repoPath + "/issues/7"
	}
	if readFirst != "" && f.last != readFirst {
		f.t.Errorf("upstream %s arrived before a read of its target", r.Method)
	}
	f.last = key
	f.calls[key]++
	if replies := f.fault[key]; len(replies) > 0 {
		reply := replies[0]
		f.fault[key] = replies[1:]
		f.reply(w, r, reply)
		return
	}
	query := r.URL.Query()
	switch key {
	case "GET " + repoPath + "/pulls":
		if query.Get("head") != "fixture:"+branch || query.Get("state") != "open" {
			f.t.Error("the open pull request lookup has the wrong filters")
		}
		data := []byte("[]")
		if f.open && !f.merged {
			data = []byte(`[{"number":1}]`)
		}
		f.ok(w, r, data)
	case "POST " + repoPath + "/pulls":
		f.checkBody(r, map[string]string{"head": branch, "base": "main"})
		f.open = true
		if f.openRace {
			f.reply(w, r, fakeReply{status: http.StatusUnprocessableEntity,
				body: []byte(`{"message":"Validation Failed","errors":[{"message":"A pull request already exists for this branch."}]}`)})
			return
		}
		f.reply(w, r, fakeReply{status: http.StatusCreated, body: []byte(`{"number":1}`)})
	case "GET " + pullPath:
		if !f.open {
			f.reply(w, r, fakeReply{status: http.StatusNotFound})
			return
		}
		var fields map[string]any
		f.decodeFixture("pull", &fields)
		fields["head"] = map[string]string{"sha": f.head, "ref": branch}
		fields["base"] = map[string]string{"sha": baseSHA, "ref": f.base}
		fields["body"] = f.body
		if f.dirty {
			fields["mergeable"], fields["mergeable_state"] = false, "dirty"
		}
		if f.mergeableUnknown {
			fields["mergeable"] = nil
		}
		if f.merged {
			fields["merged"], fields["merge_commit_sha"] = true, mergeSHA
			fields["merged_by"] = map[string]string{"login": f.mergedBy}
		}
		f.ok(w, r, f.encode(fields))
		// One poll still sees the original head after GitHub accepts the update.
		if f.updatePending {
			f.updatePending, f.behind, f.head = false, false, newHead
		}
	case "GET " + repoPath + "/compare/" + f.base + "..." + f.head:
		var fields map[string]any
		f.decodeFixture("compare", &fields)
		if f.behind {
			fields["behind_by"] = 1
		}
		f.ok(w, r, f.encode(fields))
	case "GET " + repoPath + "/commits/" + f.head + "/check-runs":
		if query.Get("filter") != "latest" {
			f.t.Error("check runs were read without the latest filter")
		}
		b := fixture("check-runs")
		if !f.pinnedCheck {
			b = []byte(`{"total_count":1,"check_runs":[{"name":"ci","status":"completed","conclusion":"success","app":{"id":8}}]}`)
		}
		f.ok(w, r, b)
	case "GET " + repoPath + "/commits/" + f.head + "/status":
		f.ok(w, r, fixture("status"))
	case "GET " + repoPath + "/rules/branches/" + f.base:
		f.ok(w, r, fixture("rules"))
	case "GET " + pullPath + "/commits":
		switch query.Get("page") {
		case "1":
			w.Header().Set("Link", `<https://api.github.com/repositories/1/pulls/1/commits?per_page=100&page=2>; rel="next"`)
			f.ok(w, r, fixture("commit-page-1"))
		case "2":
			f.ok(w, r, fixture("commit-page-2"))
		default:
			f.t.Error("unexpected commits page")
			f.reply(w, r, fakeReply{status: http.StatusBadRequest})
		}
	case "PUT " + pullPath + "/merge":
		f.checkBody(r, map[string]string{"sha": f.head, "merge_method": cmp.Or(f.mergeMethod, "squash")})
		switch {
		case f.moveDuringMerge:
			f.head = newHead
			f.reply(w, r, fakeReply{status: http.StatusConflict})
		case f.dirty || f.refuseMerge:
			f.reply(w, r, fakeReply{status: http.StatusMethodNotAllowed})
		default:
			f.merged, f.mergedBy, f.closed = true, simIdentity, f.linkedIssue
			if f.loseMerge {
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					f.t.Error("could not simulate a lost merge reply")
					return
				}
				_ = conn.Close()
				return
			}
			f.ok(w, r, fixture("merge"))
		}
	case "PUT " + pullPath + "/update-branch":
		f.checkBody(r, map[string]string{"expected_head_sha": f.head})
		if f.dirty {
			f.reply(w, r, fakeReply{status: http.StatusUnprocessableEntity, body: []byte(`{"message":"There are merge conflicts"}`)})
			return
		}
		f.updatePending = true
		f.reply(w, r, fakeReply{status: http.StatusAccepted, body: []byte(`{"message":"Updating pull request branch."}`)})
	case "GET " + repoPath + "/issues/7":
		state := "open"
		if f.closed {
			state = "closed"
		}
		f.ok(w, r, f.encode(map[string]any{"number": 7, "state": state}))
	case "PATCH " + repoPath + "/issues/7":
		f.checkBody(r, map[string]string{"state": "open"})
		f.closed = false
		f.ok(w, r, []byte(`{"number":7,"state":"open"}`))
	case "POST /graphql":
		f.graph(w, r)
	default:
		f.t.Errorf("unexpected upstream request %s", key)
		f.reply(w, r, fakeReply{status: http.StatusNotFound})
	}
}

func (f *fakeGitHub) graph(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Query     string `json:"query"`
		Variables struct {
			Owner  string `json:"owner"`
			Repo   string `json:"repo"`
			Number int    `json:"number"`
			After  string `json:"after"`
		} `json:"variables"`
	}
	f.decodeBody(r, &q)
	if q.Query == "query ForgeIdentity { viewer { login } }" {
		f.ok(w, r, []byte(fmt.Sprintf(`{"data":{"viewer":{"login":%q}}}`, simIdentity)))
		return
	}
	if !strings.HasPrefix(q.Query, "query ") || !strings.Contains(q.Query, "closingIssuesReferences") ||
		!strings.Contains(q.Query, "timelineItems(last: 1, itemTypes: [CLOSED_EVENT])") ||
		q.Variables.Owner != "fixture" || q.Variables.Repo != "repository" || q.Variables.Number != 1 {
		f.t.Error("unexpected closing issue query")
	}
	switch {
	case f.graphPages && q.Variables.After == "next":
		f.ok(w, r, fixture("closing-issues-2"))
	case f.graphPages:
		if q.Variables.After != "" {
			f.t.Error("unexpected closing issue cursor")
		}
		f.ok(w, r, fixture("closing-issues-1"))
	default:
		var envelope struct {
			Data struct {
				Repository struct {
					Pull struct {
						ID          string `json:"id"`
						MergeCommit any    `json:"mergeCommit"`
						References  struct {
							PageInfo any              `json:"pageInfo"`
							Nodes    []map[string]any `json:"nodes"`
						} `json:"closingIssuesReferences"`
					} `json:"pullRequest"`
				} `json:"repository"`
			} `json:"data"`
		}
		f.decodeFixture("closing-issues-1", &envelope)
		refs := &envelope.Data.Repository.Pull.References
		refs.PageInfo = map[string]bool{"hasNextPage": false}
		if f.linkedIssue && f.merged {
			refs.Nodes = refs.Nodes[:1]
			refs.Nodes[0]["closed"] = f.closed
		} else {
			refs.Nodes = refs.Nodes[:0]
		}
		f.ok(w, r, f.encode(envelope))
	}
}

func (f *fakeGitHub) checkBody(r *http.Request, want map[string]string) {
	var got map[string]string
	f.decodeBody(r, &got)
	for key, value := range want {
		if got[key] != value {
			f.t.Errorf("upstream %s has the wrong %s field", r.Method, key)
		}
	}
}

func (f *fakeGitHub) decodeBody(r *http.Request, out any) {
	if err := json.UnmarshalRead(r.Body, out); err != nil {
		f.t.Error("invalid upstream request JSON")
	}
}

func (f *fakeGitHub) decodeFixture(name string, out any) {
	if err := json.Unmarshal(fixture(name), out); err != nil {
		panic(err)
	}
}

func (f *fakeGitHub) encode(v any) []byte {
	data, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		panic(err)
	}
	return data
}

func (f *fakeGitHub) ok(w http.ResponseWriter, r *http.Request, b []byte) {
	f.reply(w, r, fakeReply{status: http.StatusOK, body: b})
}

func (f *fakeGitHub) reply(w http.ResponseWriter, r *http.Request, reply fakeReply) {
	for k, values := range reply.header {
		w.Header()[k] = values
	}
	if r.Method == http.MethodGet && reply.status == http.StatusOK {
		tag := fmt.Sprintf(`"fixture-%x"`, sha256.Sum256(reply.body))
		w.Header().Set("ETag", tag)
		if r.Header.Get("If-None-Match") == tag {
			f.calls["304 "+r.URL.Path]++
			w.Header().Del("Link") // a conditional page can omit the previous paging metadata
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(reply.status)
	_, _ = w.Write(reply.body)
}

type fixtureCredentials struct{}

func (fixtureCredentials) Credential(context.Context, string, string) ([]byte, error) {
	return []byte(secret), nil
}

type fixtureResolver struct{}

func (fixtureResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if host != "example.com" {
		return nil, errors.New("unexpected fixture host")
	}
	return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
}

type gatewayFixture struct {
	client *github.Client
	fake   *fakeGitHub
	store  *eventstore.Store
	source *worktree.Source
	issuer *capability.Issuer
	dial   func(org string) http.RoundTripper
}

func localTemp(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(".", ".forge-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

func startGatewayFixture(t *testing.T, now func() time.Time, orgs ...string) *gatewayFixture {
	t.Helper()
	dir := localTemp(t)
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", abs)
	f := newFake(t)
	up := httptest.NewTLSServer(f)
	t.Cleanup(up.Close)
	u, err := url.Parse(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	route := gateway.Route{Name: "forge", For: gateway.DaemonOnly, Upstream: "https://example.com:" + u.Port(),
		Credential: "forge", Prefix: "Bearer ", Allow: []gateway.Rule{
			{Methods: []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch}, Path: repoPath},
			{Methods: []string{http.MethodPost}, Path: "/graphql"},
		},
	}
	payloads := append(tower.Payloads(), policy.DecisionRecord{})
	payloads = append(payloads, gateway.Payloads()...)
	payloads = append(payloads, capability.Payloads()...)
	reg, err := eventstore.NewRegistry(payloads...)
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state") // eventstore refuses database paths inside a checkout
	s, err := eventstore.Open(t.Context(), filepath.Join(state, "forge.db"),
		eventstore.Options{Registry: reg, Projectors: []eventstore.Projector{capability.Projector{}}, SnapshotDir: state, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	issuer := &capability.Issuer{Store: s, Leases: liveFixtureRun{}}
	source := &worktree.Source{}
	var runways []spec.Resource
	routes := make(map[string][]gateway.Route)
	for _, org := range orgs {
		runways = append(runways, spec.Resource{APIVersion: spec.LucyAPIVersion, Kind: "Runway",
			Metadata: spec.Metadata{Namespace: org, Name: project}, Spec: map[string]any{"repository": ownerRepo}})
		routes[org] = []gateway.Route{route}
	}
	source.SetRunways(runways)
	rec := &gateway.StoreRecorder{Store: s, Capabilities: issuer, ForgeRepository: source.RepositoryOf}
	if err := rec.SetRoutes(routes); err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(up.Certificate())
	for _, org := range orgs {
		g, err := gateway.New(gateway.Config{
			Org: org, Recorder: rec, Routes: routes[org], Credentials: fixtureCredentials{},
			Resolver: fixtureResolver{}, TLS: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13},
			Addresses: func(a netip.Addr) error {
				if a == netip.MustParseAddr("127.0.0.1") {
					return nil
				}
				return errors.New("unexpected fixture address")
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(g.Close)
		serveGateway(t, dir, org, g)
	}
	newTransport := supervise.GatewayTransport(dir)
	dial := func(org string) http.RoundTripper {
		tr := newTransport(org).(*http.Transport)
		t.Cleanup(tr.CloseIdleConnections)
		return tr
	}
	client := github.New(github.Config{
		RemoteOf: source.ForgeRemote, Issuer: issuer,
		Binding: func(org string) (github.Binding, bool) {
			return github.Binding{Route: "forge", Identity: simIdentity}, routes[org] != nil
		},
		Transport: dial,
	})
	return &gatewayFixture{client: client, fake: f, store: s, source: source, issuer: issuer, dial: dial}
}

func serveGateway(t *testing.T, dir, org string, g *gateway.Gateway) {
	t.Helper()
	// A relative socket address works even in long checkouts with a short sockaddr_un limit.
	listener, err := net.Listen("unix", filepath.Join(dir, org+".sock"))
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: g}
	result := make(chan error, 1)
	go func() { result <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-result; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
}

func recordDecision(t *testing.T, store *eventstore.Store, kind policy.Kind, target, head string) int64 {
	t.Helper()
	req := policy.Request{Actor: policy.Actor{ID: tower.ActorDaemon, Role: policy.RoleDaemon},
		Kind: kind, Target: policy.Target{Org: org, Project: project, Resource: target}}
	evs, err := store.Append(t.Context(), policy.Stream, eventstore.AnyVersion, tower.ActorDaemon,
		policy.NewRecord(req, policy.Facts{HeadSHA: head}, policy.Decision{Outcome: policy.Cleared}))
	if err != nil {
		t.Fatal(err)
	}
	return evs[0].Seq
}

func nextLink(page int) http.Header {
	return http.Header{"Link": {fmt.Sprintf(`<https://api.github.com/repositories/1/anything?page=%d>; rel="next"`, page)}}
}

type liveFixtureRun struct{}

func (liveFixtureRun) Run(context.Context, string) (runner.RunInfo, error) {
	expiry := time.Now().Add(time.Minute)
	return runner.RunInfo{Org: org, Fence: 1, State: runner.StateLeased, Expires: expiry, Earned: expiry}, nil
}

func TestGatewayRefusesUnauthorizedForgeCalls(t *testing.T) {
	f := startGatewayFixture(t, nil, org)
	ctx := t.Context()
	run, _, err := f.issuer.Issue(ctx, org, "fixture-run", 1, []string{"forge"}, false, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.issuer.Verify(ctx, run, org, "forge"); err != nil {
		t.Fatalf("the fixture must supply a live run capability: %v", err)
	}
	forge, _, err := f.issuer.IssueForge(ctx, org, "forge")
	if err != nil {
		t.Fatal(err)
	}
	wrong := recordDecision(t, f.store, policy.KindMerge, "pr/2", initialHead)
	body := fmt.Sprintf(`{"sha":%q,"merge_method":"squash"}`, initialHead)
	tr := f.dial(org)
	for _, tc := range []struct {
		name, method, path, token, decision, body string
	}{
		{"run capability", "GET", pullPath, run, "", ""},
		{"missing merge decision", "PUT", pullPath + "/merge", forge, "", body},
		{"wrong merge decision", "PUT", pullPath + "/merge", forge, strconv.FormatInt(wrong, 10), body},
		{"mutation as a query", "POST", "/graphql", forge, "", `{"operationName":"Change","query":"query Read { viewer { login } } \u006dutation Change { closeIssue { clientMutationId } }"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(ctx, tc.method, "http://gateway/forge"+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set(gateway.CapabilityHeader, tc.token)
			if tc.decision != "" {
				req.Header.Set(gateway.DecisionHeader, tc.decision)
			}
			resp, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			_, _ = io.Copy(io.Discard, resp.Body)
			if resp.StatusCode != http.StatusForbidden || f.fake.count(tc.method+" "+tc.path) != 0 {
				t.Fatalf("status %d, want refusal before any upstream call", resp.StatusCode)
			}
		})
	}
	events, err := f.store.ReadStream(ctx, gateway.Stream(org), 0, 20)
	if err != nil || len(events) != 4 {
		t.Fatalf("want four gateway denials, got %d events and %v", len(events), err)
	}
	for _, event := range events {
		if event.Type != "gateway.denied" {
			t.Errorf("unexpected gateway event %s", event.Type)
		}
	}
}

func TestForgeIdentityThroughGateway(t *testing.T) {
	f := startGatewayFixture(t, nil, org)
	if err := f.client.VerifyIdentity(t.Context(), org); err != nil {
		t.Fatal(err)
	}
	f.fake.edit(func(f *fakeGitHub) {
		f.fault["POST /graphql"] = []fakeReply{{
			status: http.StatusOK,
			body:   []byte(`{"data":{"viewer":{"login":"another[bot]"}}}`),
		}}
	})
	if err := f.client.VerifyIdentity(t.Context(), org); err == nil || !github.Refusal(err) {
		t.Fatalf("mismatched App identity: %v, want permanent refusal", err)
	}
	if got := f.fake.count("POST /graphql"); got != 2 {
		t.Errorf("expected two identity probes through the gateway, got %d", got)
	}
}
