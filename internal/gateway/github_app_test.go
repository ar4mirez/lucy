package gateway

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/gitpush"
)

const firstAppRepo = "fixture/repository"
const secondAppRepo = "fixture/another"

var appEntries = GitHubApp{AppIDEntry: "app-id", PrivateKeyEntry: "app-key", Installation: "repository"}

func appRoutes() []Route {
	forge := appEntries
	forge.IdentityRepository = firstAppRepo
	return []Route{
		{Name: "forge", Upstream: "https://api.github.com", For: DaemonOnly, GitHubApp: &forge,
			Allow: []Rule{
				{Methods: []string{http.MethodGet}, Path: "/repos/" + firstAppRepo},
				{Methods: []string{http.MethodGet}, Path: "/repos/" + secondAppRepo},
				{Methods: []string{http.MethodPost}, Path: "/graphql"},
			}},
		{Name: "push", Upstream: "https://github.com", For: PushOnly, GitHubApp: &appEntries,
			Allow: []Rule{{Methods: []string{http.MethodPost}, Path: gitpush.Path(firstAppRepo)}}},
	}
}

type syntheticAppVault map[string][]byte

func (v syntheticAppVault) Credential(_ context.Context, org, name string) ([]byte, error) {
	if value, ok := v[name]; org == "fixture" && ok {
		return bytes.Clone(value), nil
	}
	return nil, errors.New("missing test vault entry")
}

type appTestRecorder struct {
	refuse      bool
	completions chan Completed
}

func (r appTestRecorder) Verify(_ context.Context, _ string, use Use) (bool, error) {
	return use.Capability == "test-capability", nil
}

func (r appTestRecorder) Decide(_ context.Context, _ string, use Use) (Decision, error) {
	return Decision{Seq: 1, Cleared: !r.refuse && (use.Forge != nil || use.Push != nil)}, nil
}

func (r appTestRecorder) Deny(context.Context, string, Denied) error { return nil }

func (r appTestRecorder) Complete(_ context.Context, _ string, c Completed) error {
	r.completions <- c
	return nil
}

type appTestResolver struct{}

var appLoopback = netip.MustParseAddr("127.0.0.1")

func (appTestResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if host == "api.github.com" || host == "github.com" {
		return []netip.Addr{appLoopback}, nil
	}
	return nil, errors.New("unexpected test host")
}

type fakeGitHubApp struct {
	t       *testing.T
	now     func() time.Time
	pub     *rsa.PublicKey
	lookup  atomic.Int32
	mints   atomic.Int32
	forward atomic.Int32
	status  atomic.Int32
	offset  atomic.Int64
	issued  sync.Map
	broader bool
}

type appIssued struct {
	token   string
	expires time.Time
}

func appTestToken(repository string, n int32) string {
	return fmt.Sprintf("ghs_fixture_%s.%d", strings.ReplaceAll(repository, "/", "_"), n)
}

func (f *fakeGitHubApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const installationRoot = "/app/installations/"
	const tokenSuffix = "/access_tokens"
	id, access := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, installationRoot), tokenSuffix)
	lookup := strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/installation")
	switch {
	case lookup:
		f.lookup.Add(1)
		if r.Host != "api.github.com" || r.Method != http.MethodGet || !f.verifyJWT(r) {
			http.Error(w, "installation lookup refused", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/repos/" + firstAppRepo + "/installation":
			_, _ = io.WriteString(w, `{"id":11}`)
		case "/repos/" + secondAppRepo + "/installation":
			_, _ = io.WriteString(w, `{"id":22}`)
		default:
			f.t.Errorf("unexpected installation lookup path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	case access && strings.HasPrefix(r.URL.Path, installationRoot):
		f.mint(w, r, id)
	default:
		f.serveForge(w, r)
	}
}

func (f *fakeGitHubApp) verifyJWT(r *http.Request) bool {
	if r.Header.Get(CapabilityHeader) != "" || r.Header.Get("Accept-Encoding") != "identity" {
		f.t.Error("App auth did not use gateway-owned headers")
		return false
	}
	jwt, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(jwt, ".")
	if !ok || len(parts) != 3 {
		f.t.Error("App endpoint did not receive a bearer JWT")
		return false
	}
	header, err1 := base64.RawURLEncoding.DecodeString(parts[0])
	payload, err2 := base64.RawURLEncoding.DecodeString(parts[1])
	sig, err3 := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	var claims struct {
		Issuer   string `json:"iss"`
		IssuedAt int64  `json:"iat"`
		Expiry   int64  `json:"exp"`
	}
	now := f.now().Unix()
	if err1 != nil || err2 != nil || err3 != nil || !bytes.Contains(header, []byte(`"alg":"RS256"`)) ||
		rsa.VerifyPKCS1v15(f.pub, crypto.SHA256, sum[:], sig) != nil ||
		json.Unmarshal(payload, &claims) != nil || claims.Issuer != "1942" || claims.IssuedAt > now ||
		claims.IssuedAt < now-120 || claims.Expiry <= now || claims.Expiry > now+600 {
		f.t.Error("invalid App JWT signature or claims")
		return false
	}
	return true
}

func (f *fakeGitHubApp) mint(w http.ResponseWriter, r *http.Request, id string) {
	mint := f.mints.Add(1)
	repo, known := map[string]string{"11": firstAppRepo, "22": secondAppRepo}[id]
	if !known || r.Host != "api.github.com" || r.Method != http.MethodPost || !f.verifyJWT(r) {
		http.Error(w, "token exchange refused", http.StatusUnauthorized)
		return
	}
	data, err := io.ReadAll(r.Body)
	var scope struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}
	_, name, _ := strings.Cut(repo, "/")
	// These expectations come from GitHub's installation token API and D18.
	permissions := map[string]string{
		"checks": "read", "contents": "write", "issues": "write", "metadata": "read",
		"pull_requests": "write", "statuses": "read", "workflows": "write",
	}
	if err != nil || json.Unmarshal(data, &scope, json.RejectUnknownMembers(true)) != nil ||
		!slices.Equal(scope.Repositories, []string{name}) || !maps.Equal(scope.Permissions, permissions) {
		f.t.Error("token exchange did not request exactly the repository and D18 permissions")
		http.Error(w, "token scope refused", http.StatusForbidden)
		return
	}
	if code := int(f.status.Load()); code != 0 {
		w.Header().Set("Location", "https://untrusted.invalid/")
		http.Error(w, r.Header.Get("Authorization")+" "+appTestToken(repo, mint), code)
		return
	}
	if f.broader {
		permissions["checks"] = "write"
	}
	token := appTestToken(repo, mint)
	expires := f.now().Add(time.Hour)
	f.issued.Store(repo, appIssued{token, expires})
	reply := map[string]any{"token": token, "expires_at": expires,
		"repositories": []map[string]string{{"full_name": repo}}, "permissions": permissions}
	w.WriteHeader(http.StatusCreated)
	_ = json.MarshalWrite(w, reply)
}

func (f *fakeGitHubApp) serveForge(w http.ResponseWriter, r *http.Request) {
	f.forward.Add(1)
	var repo, token string
	switch r.Host {
	case "api.github.com":
		token, _ = strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if r.URL.Path == "/graphql" {
			var query struct {
				Variables struct {
					Owner string `json:"owner"`
					Name  string `json:"repo"`
				} `json:"variables"`
			}
			data, _ := io.ReadAll(r.Body)
			if json.Unmarshal(data, &query) != nil {
				f.t.Error("invalid GraphQL request reached the forge")
			}
			repo = firstAppRepo
			if query.Variables.Name != "" {
				repo = query.Variables.Owner + "/" + query.Variables.Name
			}
		} else {
			repo = strings.TrimPrefix(r.URL.Path, "/repos/")
		}
	case "github.com":
		user, pass, ok := r.BasicAuth()
		repo, token = firstAppRepo, pass
		if !ok || user != "x-access-token" || r.URL.Path != gitpush.Path(repo) ||
			r.Method != http.MethodPost || r.Header.Get("Content-Type") != gitpush.RequestType {
			f.t.Error("unexpected App-backed Git push")
		}
	}
	want, issued := f.issued.Load(repo)
	if !issued || token != want.(appIssued).token || r.Header.Get(CapabilityHeader) != "" {
		f.t.Error("forge received a missing or wrong-scope installation token")
		http.Error(w, "token refused", http.StatusUnauthorized)
		return
	}
	if f.now().After(want.(appIssued).expires.Add(-appRefreshLead)) {
		f.t.Error("the gateway reused a token within five minutes of GitHub's expiry")
	}
	w.Header().Set("X-Echo", r.Header.Get("Authorization"))
	w.Header().Set(token, "echoed header name")
	_, _ = io.WriteString(w, "echo "+token)
}

func appFixture(t *testing.T, keyPEM []byte, pub *rsa.PublicKey, refuse, broader bool) (*Gateway, *fakeGitHubApp, *atomic.Int64, chan Completed) {
	t.Helper()
	start := time.Now().UTC().Truncate(time.Second)
	elapsed := &atomic.Int64{}
	now := func() time.Time { return start.Add(time.Duration(elapsed.Load())) }
	fake := &fakeGitHubApp{t: t, pub: pub, broader: broader}
	fake.now = func() time.Time { return now().Add(time.Duration(fake.offset.Load())) }
	server := httptest.NewTLSServer(fake)
	t.Cleanup(server.Close)
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	completions := make(chan Completed, 64)
	g, err := New(Config{
		Org: "fixture", Recorder: appTestRecorder{refuse: refuse, completions: completions}, Routes: appRoutes(),
		Credentials: syntheticAppVault{"app-id": []byte("1942"), "app-key": keyPEM},
		Resolver:    appTestResolver{},
		Addresses: func(addr netip.Addr) error {
			if addr == appLoopback {
				return nil
			}
			return errors.New("test only allows the loopback forge")
		},
		TLS: &tls.Config{RootCAs: pool, ServerName: "example.com"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	_, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	dial := g.transport.DialContext
	g.transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		target, ok := ctx.Value(pinnedKey{}).(pinned)
		if !ok {
			return nil, errors.New("test request has no checked address")
		}
		target.port = port
		return dial(context.WithValue(ctx, pinnedKey{}, target), network, address)
	}
	g.now = now
	return g, fake, elapsed, completions
}

func appRequest(t *testing.T, g *Gateway, method, path string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, body)
	req.Header.Set(CapabilityHeader, "test-capability")
	if strings.HasPrefix(path, "/push/") {
		req.Header.Set("Content-Type", gitpush.RequestType)
	}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	return w
}

func appTestKey(t *testing.T) ([]byte, *rsa.PublicKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), &key.PublicKey
}

func TestGitHubAppRepositoryTokens(t *testing.T) {
	key, pub := appTestKey(t)
	g, fake, elapsed, completed := appFixture(t, key, pub, false, false)
	check := func(method, path string, body io.Reader, echo string) {
		t.Helper()
		w := appRequest(t, g, method, path, body)
		if w.Code != http.StatusOK || w.Body.String() != "echo "+Redacted || w.Header().Get("X-Echo") != echo+" "+Redacted {
			t.Errorf("unexpected status or credential scrubbing for %s %s (status %d)", method, path, w.Code)
		}
		for header := range w.Header() {
			if strings.HasPrefix(strings.ToLower(header), "ghs_fixture_") {
				t.Error("the gateway returned an echoed token in a header name")
			}
		}
	}
	const rest = "/forge/repos/" + firstAppRepo
	// A cold push gets its token from the API host before sending the pack to the Git host.
	refUpdate := strings.Repeat("0", 40) + " " + strings.Repeat("a", 40) + " refs/heads/lucy/test\x00 report-status\n"
	push := fmt.Sprintf("%04x%s0000PACK", 4+len(refUpdate), refUpdate)
	check(http.MethodPost, "/push"+gitpush.Path(firstAppRepo), strings.NewReader(push), "Basic")
	check(http.MethodGet, rest, nil, "Bearer")
	elapsed.Store(int64(54*time.Minute - time.Nanosecond))
	check(http.MethodGet, rest, nil, "Bearer")
	identity, _ := json.Marshal(map[string]string{"query": "query ForgeIdentity { viewer { login } }"})
	check(http.MethodPost, "/forge/graphql", bytes.NewReader(identity), "Bearer")
	if got := fake.mints.Load(); got != 1 {
		t.Fatalf("REST, viewer and push should share one token, minted %d", got)
	}

	// At six minutes remaining (five plus the skew allowance), concurrent requests refresh once.
	elapsed.Store(int64(54 * time.Minute))
	var requests sync.WaitGroup
	goTogether := make(chan struct{})
	for range 12 {
		requests.Go(func() {
			<-goTogether
			check(http.MethodGet, rest, nil, "Bearer")
		})
	}
	close(goTogether)
	requests.Wait()
	if got := fake.mints.Load(); got != 2 {
		t.Fatalf("concurrent refresh minted %d tokens total", got)
	}

	query, _ := json.Marshal(map[string]any{"query": ForgeClosedIssuesQuery,
		"variables": map[string]any{"owner": "fixture", "repo": "another", "number": 1}})
	check(http.MethodPost, "/forge/graphql", bytes.NewReader(query), "Bearer")
	check(http.MethodGet, "/forge/repos/"+secondAppRepo, nil, "Bearer")
	if fake.mints.Load() != 3 || fake.lookup.Load() != 3 {
		t.Fatal("the second repository did not mint and reuse its own token")
	}
	unscoped := strings.Replace(string(query), `"another"`, `"outside"`, 1)
	w := appRequest(t, g, http.MethodPost, "/forge/graphql", strings.NewReader(unscoped))
	if w.Code != http.StatusForbidden || fake.mints.Load() != 3 {
		t.Fatal("a query for a repository outside the route reached App authentication")
	}
	if len(completed) != 18 {
		t.Fatalf("recorded %d successful completions, want 18", len(completed))
	}
}

func TestGitHubAppRefusesAuthenticationFailure(t *testing.T) {
	key, pub := appTestKey(t)
	for _, tc := range []struct {
		name   string
		status int
		badKey bool
		refuse bool
		wider  bool
	}{
		{name: "invalid vault key", badKey: true},
		{name: "unauthorized exchange", status: http.StatusUnauthorized},
		{name: "forbidden exchange", status: http.StatusForbidden},
		{name: "redirected exchange", status: http.StatusTemporaryRedirect},
		{name: "wider permission reply", wider: true},
		{name: "uncleared request", refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keyPEM := key
			if tc.badKey {
				keyPEM = []byte("unparseable test key")
			}
			g, fake, _, completed := appFixture(t, keyPEM, pub, tc.refuse, tc.wider)
			fake.status.Store(int32(tc.status))
			w := appRequest(t, g, http.MethodGet, "/forge/repos/"+firstAppRepo, nil)
			if tc.refuse {
				if w.Code != http.StatusForbidden || fake.lookup.Load() != 0 || len(completed) != 0 {
					t.Fatal("an uncleared request reached App authentication")
				}
				return
			}
			if w.Code != http.StatusBadGateway || w.Body.String() != "lucy gateway: the route's GitHub App credential is unavailable\n" ||
				w.Header().Get("Location") != "" || fake.forward.Load() != 0 {
				t.Fatalf("authentication failure escaped the gateway (status %d)", w.Code)
			}
			if len(completed) != 1 || (<-completed).Error != "the route's GitHub App credential is unavailable" {
				t.Fatal("authentication failure was not recorded with a fixed message")
			}
			if tc.badKey && fake.lookup.Load() != 0 {
				t.Fatal("an invalid key reached GitHub")
			}
		})
	}
	t.Run("failed refresh cannot use the old token", func(t *testing.T) {
		g, fake, elapsed, _ := appFixture(t, key, pub, false, false)
		const path = "/forge/repos/" + firstAppRepo
		if w := appRequest(t, g, http.MethodGet, path, nil); w.Code != http.StatusOK {
			t.Fatalf("initial request returned %d", w.Code)
		}
		elapsed.Store(int64(55 * time.Minute))
		fake.status.Store(http.StatusForbidden)
		if w := appRequest(t, g, http.MethodGet, path, nil); w.Code != http.StatusBadGateway || fake.forward.Load() != 1 {
			t.Fatal("the gateway forwarded after a failed refresh")
		}
	})
}

func TestGitHubAppToleratesClockSkew(t *testing.T) {
	key, pub := appTestKey(t)
	const path = "/forge/repos/" + firstAppRepo
	for _, tc := range []struct {
		name   string
		offset time.Duration
		reuse  time.Duration
	}{
		{name: "GitHub one minute ahead", offset: time.Minute, reuse: 55 * time.Minute},
		{name: "GitHub one minute behind", offset: -time.Minute, reuse: 53 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, fake, elapsed, _ := appFixture(t, key, pub, false, false)
			fake.offset.Store(int64(tc.offset))
			for _, step := range []struct {
				at    time.Duration
				mints int32
			}{{0, 1}, {tc.reuse - time.Nanosecond, 1}, {tc.reuse, 2}} {
				elapsed.Store(int64(step.at))
				if w := appRequest(t, g, http.MethodGet, path, nil); w.Code != http.StatusOK || fake.mints.Load() != step.mints {
					t.Fatalf("at %v: status %d after %d mints, want %d", step.at, w.Code, fake.mints.Load(), step.mints)
				}
			}
		})
	}
}

func TestGitHubAppBindingNeedsBothVaultEntries(t *testing.T) {
	for _, missing := range []string{"app-id", "app-key"} {
		t.Run(missing, func(t *testing.T) {
			v := syntheticAppVault{"app-id": []byte("1942"), "app-key": []byte("test key")}
			delete(v, missing)
			if _, err := New(Config{Org: "fixture", Recorder: appTestRecorder{}, Routes: appRoutes(), Credentials: v}); err == nil ||
				!strings.Contains(err.Error(), "unavailable GitHub App vault entry") {
				t.Fatalf("missing entry did not prevent startup: %v", err)
			}
		})
	}
}
