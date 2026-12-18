package server

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/policy"
)

func TestForgeGatewayThroughTheDaemonAPI(t *testing.T) {
	const repo = "/repos/fixture/repository"
	const branch = "lucy/flight-1"
	head := strings.Repeat("a", 40)
	otherHead := strings.Repeat("b", 40)
	credential := []byte("fixture-forge-credential")
	type received struct {
		method, path, body string
		headers            http.Header
	}
	calls := make(chan received, 32)
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		calls <- received{r.Method, r.URL.Path, string(b), r.Header.Clone()}
		io.WriteString(w, r.Header.Get("Authorization"))
	}))
	t.Cleanup(up.Close)
	_, port, _ := strings.Cut(strings.TrimPrefix(up.URL, "https://"), ":")
	upstream := "https://example.com:" + port
	forge := gateway.Route{Name: "forge", For: gateway.DaemonOnly, Upstream: upstream, Credential: "github", Prefix: "Bearer ",
		Allow: []gateway.Rule{{Methods: gateway.Methods, Path: "/"}}}
	ordinary := forge
	ordinary.Name, ordinary.For = "ordinary", ""
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Gateways = &gateway.StoreRecorder{Store: o.Store, ForgeRepository: func(org, project string) (string, bool) {
			if org == "acme" && project == "web" {
				return "fixture/repository", true
			}
			return "", false
		}}
		if err := o.Gateways.SetRoutes(map[string][]gateway.Route{"acme": {forge, ordinary}}); err != nil {
			t.Fatal(err)
		}
		withCapabilities(o)
	})
	rec := gateway.Remote{Client: f.client}
	routes, err := rec.Routes(ctx, "acme")
	if err != nil || len(routes) != 2 || routes[0].For != gateway.DaemonOnly {
		t.Fatalf("routes: %+v, %v", routes, err)
	}
	caps := f.srv.opts.Capabilities
	runToken := leaseCapability(t, f)
	// A run's token covers only the org's model route, which this org has none of: not the
	// ordinary route, and never the forge's.
	runCap, err := caps.Verify(ctx, runToken, "acme", "ordinary")
	if !errors.Is(err, capability.ErrScope) || runCap.Run == "" || len(runCap.Routes) != 0 {
		t.Fatalf("run route scope: %+v, %v", runCap, err)
	}
	// A token already issued with that route is still refused when the daemon checks it.
	legacyToken, _, err := caps.Issue(ctx, "acme", runCap.Run, runCap.Fence, []string{"forge"}, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	supervisorToken, _, err := caps.IssueSupervisor(ctx, "acme", "forge", 0)
	if err != nil {
		t.Fatal(err)
	}
	forgeToken, forgeCap, err := caps.IssueForge(ctx, "acme", "forge")
	if err != nil || !forgeCap.IsForge() {
		t.Fatalf("issue forge capability: %v", err)
	}
	ordinaryForgeToken, _, err := caps.IssueForge(ctx, "acme", "ordinary")
	if err != nil {
		t.Fatal(err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(up.Certificate())
	loop := netip.MustParseAddr("127.0.0.1")
	g, err := gateway.New(gateway.Config{Org: "acme", Recorder: rec, Routes: routes, Credentials: gwCreds{"acme/github": credential},
		Resolver: gwResolver{"example.com": {loop}}, TLS: &tls.Config{RootCAs: pool},
		Addresses: func(a netip.Addr) error {
			if a == loop {
				return nil
			}
			return gateway.PublicOnly(a)
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	front := httptest.NewServer(g)
	t.Cleanup(front.Close)

	record := func(org, project, target string, kind policy.Kind, outcome policy.Outcome, sha string) string {
		t.Helper()
		req := policy.Request{Kind: kind, Actor: policy.Actor{ID: "daemon", Role: policy.RoleDaemon},
			Target: policy.Target{Org: org, Project: project, Resource: target}}
		payload := policy.NewRecord(req, policy.Facts{HeadSHA: sha}, policy.Decision{Outcome: outcome})
		events, err := f.store.Append(ctx, policy.Stream, eventstore.AnyVersion, "daemon", payload)
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(events[0].Seq, 10)
	}
	merge := record("acme", "web", "pr/3", policy.KindMerge, policy.Cleared, head)
	update := record("acme", "web", "pr/3", policy.KindUpdateBranch, policy.Cleared, head)
	open := record("acme", "web", branch, policy.KindPush, policy.Cleared, head)
	reopen := record("acme", "web", "#5", policy.KindReopen, policy.Cleared, "")
	foreign := record("other", "web", "pr/3", policy.KindMerge, policy.Cleared, head)
	uncleared := record("acme", "web", "pr/3", policy.KindMerge, policy.Holding, head)
	wrongProject := record("acme", "different", "pr/3", policy.KindMerge, policy.Cleared, head)

	mergeBody := fmt.Sprintf(`{"sha":%q,"merge_method":"squash"}`, head)
	updateBody := fmt.Sprintf(`{"expected_head_sha":%q}`, head)
	openBody := fmt.Sprintf(`{"head":%q,"base":"main","title":"A change"}`, branch)
	pull := repo + "/pulls/3"
	type request struct {
		method, path, token, decision, commit, body string
	}
	call := func(t *testing.T, r request, status int) {
		t.Helper()
		req, err := http.NewRequest(r.method, front.URL+r.path, strings.NewReader(r.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(gateway.CapabilityHeader, r.token)
		if r.decision != "" {
			req.Header.Set(gateway.DecisionHeader, r.decision)
		}
		if r.commit != "" {
			req.Header.Set(gateway.HeadSHAHeader, r.commit)
		}
		res, err := front.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status {
			t.Fatalf("status %d, want %d, body %q, read error %v", res.StatusCode, status, body, err)
		}
		if status == http.StatusOK && string(body) != "Bearer "+gateway.Redacted {
			t.Errorf("upstream response was not scrubbed: %q", body)
		}
	}
	refusals := map[string]request{
		"run route":               {"GET", "/forge" + repo, runToken, "", "", ""},
		"legacy run route":        {"GET", "/forge" + repo, legacyToken, "", "", ""},
		"supervisor route":        {"GET", "/forge" + repo, supervisorToken, "", "", ""},
		"forge on ordinary":       {"GET", "/ordinary" + repo, ordinaryForgeToken, "", "", ""},
		"run merge":               {"PUT", "/ordinary" + pull + "/merge", runToken, merge, "", mergeBody},
		"run update branch":       {"PUT", "/ordinary" + pull + "/update-branch", runToken, update, "", updateBody},
		"run graph update branch": {"POST", "/ordinary/graphql", runToken, update, "", `{"query":"mutation { \u0075pdatePullRequestBranch(input:{pullRequestId:\"x\"}) { clientMutationId } }"}`},
		"without decision":        {"PUT", "/forge" + pull + "/merge", forgeToken, "", "", mergeBody},
		"unknown decision":        {"PUT", "/forge" + pull + "/merge", forgeToken, "99999", "", mergeBody},
		"another org":             {"PUT", "/forge" + pull + "/merge", forgeToken, foreign, "", mergeBody},
		"uncleared":               {"PUT", "/forge" + pull + "/merge", forgeToken, uncleared, "", mergeBody},
		"wrong kind":              {"PUT", "/forge" + pull + "/merge", forgeToken, update, "", mergeBody},
		"wrong project":           {"PUT", "/forge" + pull + "/merge", forgeToken, wrongProject, "", mergeBody},
		"wrong repository":        {"PUT", "/forge/repos/fixture/different/pulls/3/merge", forgeToken, merge, "", mergeBody},
		"wrong pull":              {"PUT", "/forge" + repo + "/pulls/4/merge", forgeToken, merge, "", mergeBody},
		"wrong head":              {"PUT", "/forge" + pull + "/merge", forgeToken, merge, "", strings.Replace(mergeBody, head, otherHead, 1)},
		"rebase merge":            {"PUT", "/forge" + pull + "/merge", forgeToken, merge, "", strings.Replace(mergeBody, "squash", "rebase", 1)},
		"wrong branch":            {"POST", "/forge" + repo + "/pulls", forgeToken, open, head, strings.Replace(openBody, branch, "lucy/other", 1)},
		"wrong push head":         {"POST", "/forge" + repo + "/pulls", forgeToken, open, otherHead, openBody},
		"wrong issue":             {"PATCH", "/forge" + repo + "/issues/6", forgeToken, reopen, "", `{"state":"open"}`},
		"closing issue":           {"PATCH", "/forge" + repo + "/issues/5", forgeToken, reopen, "", `{"state":"closed"}`},
		"deleting":                {"DELETE", "/forge" + repo + "/issues/5", forgeToken, reopen, "", ""},
		"graph mutation":          {"POST", "/forge/graphql", forgeToken, "", "", `{"query":"\u006dutation { closeIssue { clientMutationId } }"}`},
		"get mutation":            {"GET", "/forge/graphql?query=mutation%20%7Bx%7D", forgeToken, "", "", ""},
		"graph batch":             {"POST", "/forge/graphql", forgeToken, "", "", `[{"query":"{ viewer { login } }"}]`},
		"ambiguous body":          {"PUT", "/forge" + pull + "/merge", forgeToken, merge, "", fmt.Sprintf(`{"sha":%q,"sha":%q}`, head, otherHead)},
	}
	for name, r := range refusals {
		t.Run(name, func(t *testing.T) { call(t, r, http.StatusForbidden) })
	}
	select {
	case got := <-calls:
		t.Fatalf("a refused call reached the fake forge: %s %s", got.method, got.path)
	default:
	}
	allowed := []request{
		{"GET", "/forge" + repo, forgeToken, "", "", ""},
		{"POST", "/forge/graphql", forgeToken, "", "", `{"query":"{ viewer { login } }"}`},
		{"POST", "/forge" + repo + "/pulls", forgeToken, open, head, openBody},
		{"PUT", "/forge" + pull + "/merge", forgeToken, merge, "", mergeBody},
		{"PUT", "/forge" + pull + "/merge", forgeToken, merge, "", mergeBody},
		{"PUT", "/forge" + pull + "/update-branch", forgeToken, update, "", updateBody},
		{"PATCH", "/forge" + repo + "/issues/5", forgeToken, reopen, "", `{"state":"open"}`},
	}
	for _, r := range allowed {
		call(t, r, http.StatusOK)
		got := <-calls
		if got.method != r.method || got.path != strings.TrimPrefix(r.path, "/forge") || got.body != r.body {
			t.Errorf("unexpected upstream request: %s %s %q", got.method, got.path, got.body)
		}
		for _, header := range []string{gateway.CapabilityHeader, gateway.DecisionHeader, gateway.HeadSHAHeader} {
			if got.headers.Get(header) != "" {
				t.Errorf("upstream received %s", header)
			}
		}
	}
	events, err := f.store.ReadStream(ctx, gateway.Stream("acme"), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var forwarded []string
	denied := 0
	for _, e := range events {
		if bytes.Contains(e.Payload, credential) || bytes.Contains(e.Payload, []byte(forgeToken)) ||
			bytes.Contains(e.Payload, []byte(mergeBody)) || bytes.Contains(e.Payload, []byte(head)) {
			t.Fatalf("event %s holds request or credential data", e.Type)
		}
		switch e.Type {
		case "gateway.denied":
			denied++
		case "gateway.forwarded":
			p, err := f.store.Registry().Decode(e)
			if err != nil {
				t.Fatal(err)
			}
			var w gateway.Forwarded
			var seq int64
			switch p := p.(type) {
			case gateway.Forwarded:
				w = p
			case gateway.ForgeForwarded:
				w, seq = p.Forwarded, p.ForgeDecisionSeq
			default:
				t.Fatalf("unexpected forwarded event: %T", p)
			}
			if w.DecisionSeq <= 0 || w.Capability != forgeCap.ID || w.Run != forgeCap.Run {
				t.Fatalf("forwarded event: %+v", w)
			}
			forwarded = append(forwarded, strconv.FormatInt(seq, 10))
		}
	}
	if want := []string{"0", "0", open, merge, merge, update, reopen}; denied != len(refusals) || !slices.Equal(forwarded, want) {
		t.Fatalf("gateway audit records: denied %d, want %d; forwarded %v, want %v", denied, len(refusals), forwarded, want)
	}
	if _, err := caps.Verify(ctx, forgeToken, "acme", "ordinary"); err != capability.ErrScope {
		t.Fatalf("forge capability on another route: %v", err)
	}
}
