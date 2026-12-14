// Package gateway is lucy's per-org credential gateway (LUCY-CRED-001, LUCY-CRED-004, D3c): the
// one place a credential is used, outside the agents' container, so a worker never holds one.
//
// A worker calls the gateway instead of the service: http://<gateway>/<route>/<path>. The gateway
// checks the request against the route's allowlist (method and path prefix), resolves the
// route's upstream and refuses it if any address is private, loopback, link-local (the metadata
// address included), shared, reserved or multicast, then decides the credential's use through the
// policy engine and records the decision before anything is sent. Only then does it forward the
// request over TLS to that checked address, with the worker's own credential headers removed and
// the route's credential added. It never follows a redirect, so a credential is never sent to a
// host the route does not name; a redirect goes back to the worker as it came. Every copy of the
// credential the upstream echoes back is scrubbed from the answer. Any failure (an unknown route, a
// missing credential, an address it cannot check, a record it cannot write) is a refusal: the
// gateway fails closed, and every request, forwarded or denied, is in the audit chain.
package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/gitpush"
	"github.com/ar4mirez/lucy/internal/policy"
)

// Methods are the HTTP methods the gateway forwards; any other is refused before anything else.
var Methods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}

// pushes reports whether r asks for a git push: a path that ends in /git-receive-pack, or a
// query that asks for that service, as info/refs?service=git-receive-pack does.
func pushes(r *http.Request) bool {
	if strings.HasSuffix(strings.ToLower(r.URL.Path), "/"+gitpush.Service) {
		return true
	}
	q, err := url.QueryUnescape(r.URL.RawQuery)
	if err != nil {
		q = r.URL.RawQuery
	}
	return strings.Contains(strings.ToLower(q), gitpush.Service)
}

// MaxMethod is the longest method a refusal records; a longer one is recorded clipped.
const MaxMethod = 16

// Route is one service the gateway reaches for an org's workers.
type Route struct {
	Name       string     // the first path element a worker calls it by: [a-z0-9-]{1,32}
	Upstream   string     // https://host[:port][/base]; never another scheme
	Credential string     // the credential's name in the org's store
	GitHubApp  *GitHubApp // App authentication instead of a static credential
	Scope      string     // what the credential grants, as the policy engine records it
	Header     string     // the header the credential goes in; Authorization when empty
	Prefix     string     // put before the credential in the header, for example "Bearer "
	For        string     // DaemonOnly or PushOnly restricts the route to a dedicated capability
	Allow      []Rule     // what a worker may ask for; nothing else is forwarded
}

// DaemonOnly is the value of a binding route's "for" field for forge access.
const DaemonOnly = "daemon"

// Rule allows some methods on the paths under a prefix. A prefix ends at a path segment: "/repos/acme"
// allows "/repos/acme" and "/repos/acme/web", never "/repos/acme-other".
type Rule struct {
	Methods []string // GET, POST, ...; at least one
	Path    string   // a clean absolute path prefix, "/" for everything
}

// Credentials gives the gateway its org's credentials: lucy's per-org vault (m1 slice 4b).
type Credentials interface {
	Credential(ctx context.Context, org, name string) ([]byte, error)
}

// Config configures a Gateway. Org, Recorder, Routes and Credentials are required.
type Config struct {
	Org         string
	Recorder    Recorder // the daemon's log, in process (StoreRecorder) or over the API (Remote)
	Routes      []Route
	Credentials Credentials
	// Signer, when set, signs the daemon's proofs with the org's key (LUCY-VAL-007).
	Signer Signer
	// Resolver looks upstream hosts up; net.DefaultResolver when nil.
	Resolver Resolver
	// Addresses is the address policy; PublicOnly when nil. Only tests set another.
	Addresses AddressPolicy
	// TLS is the TLS configuration for upstreams (its RootCAs); the system's when nil. Only tests
	// set it.
	TLS *tls.Config
	// Timeout bounds one upstream call, headers and body; 5 minutes when zero.
	Timeout time.Duration
}

// Gateway is one org's credential gateway. It is an http.Handler, safe for concurrent use.
type Gateway struct {
	cfg       Config
	routes    map[string]route
	transport *http.Transport
	appTokens appTokenCache
	now       func() time.Time
}

type route struct {
	Route
	upstream *url.URL
	header   string
}

// New checks cfg and returns its gateway.
func New(cfg Config) (*Gateway, error) {
	if cfg.Org == "" || cfg.Recorder == nil || cfg.Credentials == nil {
		return nil, errors.New("gateway: Config needs an org, a recorder and the org's credentials")
	}
	if e := orgLabel(cfg.Org); e != "" {
		return nil, fmt.Errorf("gateway: org %q %s", cfg.Org, e)
	}
	if cfg.Resolver == nil {
		cfg.Resolver = net.DefaultResolver
	}
	if cfg.Addresses == nil {
		cfg.Addresses = PublicOnly
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Minute
	}
	g := &Gateway{cfg: cfg, routes: map[string]route{}, now: time.Now}
	for _, r := range cfg.Routes {
		rt, err := checkRoute(r)
		if err != nil {
			return nil, err
		}
		if _, dup := g.routes[r.Name]; dup {
			return nil, fmt.Errorf("gateway: route %q is defined twice", r.Name)
		}
		g.routes[r.Name] = rt
	}
	if err := g.checkAppEntries(); err != nil {
		return nil, err
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.TLS != nil {
		tlsCfg = cfg.TLS.Clone()
		if tlsCfg.MinVersion < tls.VersionTLS12 {
			tlsCfg.MinVersion = tls.VersionTLS12
		}
	}
	g.transport = &http.Transport{
		Proxy:                 nil, // never an environment proxy: the gateway is the only way out
		DialContext:           dialPinned(cfg.Addresses),
		TLSClientConfig:       tlsCfg,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: cfg.Timeout,
		MaxIdleConns:          16,
		IdleConnTimeout:       90 * time.Second,
		DisableCompression:    true, // the scrubber must see the bytes the upstream sent
	}
	return g, nil
}

// Close closes idle upstream connections and clears cached App tokens.
func (g *Gateway) Close() {
	g.transport.CloseIdleConnections()
	g.appTokens.clear()
}

func checkRoute(r Route) (route, error) {
	if e := nameLabel(r.Name); e != "" {
		return route{}, fmt.Errorf("gateway: route name %q %s", r.Name, e)
	}
	if r.For != "" && r.For != DaemonOnly && r.For != PushOnly {
		return route{}, fmt.Errorf("gateway: route %s: for must be empty, %q or %q", r.Name, DaemonOnly, PushOnly)
	}
	u, err := url.Parse(r.Upstream)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return route{}, fmt.Errorf("gateway: route %s: upstream %q is not an https://host[/base] URL", r.Name, r.Upstream)
	}
	if u.Path != "" && (u.Path != path.Clean(u.Path) || !strings.HasPrefix(u.Path, "/")) {
		return route{}, fmt.Errorf("gateway: route %s: upstream base path %q is not clean", r.Name, u.Path)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	if r.For == PushOnly && (u.Path != "" || u.ForceQuery) {
		return route{}, fmt.Errorf("%w: route %s needs an upstream without a base path or query", ErrPush, r.Name)
	}
	if r.For != PushOnly && strings.Contains(strings.ToLower(u.Path), gitpush.Service) {
		return route{}, fmt.Errorf("%w: route %s names receive-pack in its upstream base path", ErrPush, r.Name)
	}
	if r.GitHubApp != nil {
		if err := checkAppRoute(r, u); err != nil {
			return route{}, err
		}
		r.Prefix = "Bearer "
	} else if r.Credential == "" {
		return route{}, fmt.Errorf("gateway: route %s names no credential", r.Name)
	}
	header := r.Header
	if header == "" {
		header = "Authorization"
	}
	canonical := http.CanonicalHeaderKey(header)
	if canonical == "Host" || canonical == CapabilityHeader || canonical == DecisionHeader || canonical == HeadSHAHeader ||
		strings.ContainsAny(header, " :\r\n") {
		return route{}, fmt.Errorf("gateway: route %s: %q is not a credential header", r.Name, header)
	}
	if len(r.Allow) == 0 {
		return route{}, fmt.Errorf("gateway: route %s allows nothing", r.Name)
	}
	for _, rule := range r.Allow {
		if len(rule.Methods) == 0 || rule.Path == "" || rule.Path != path.Clean(rule.Path) || !strings.HasPrefix(rule.Path, "/") {
			return route{}, fmt.Errorf("gateway: route %s: rule %+v needs methods and a clean absolute path", r.Name, rule)
		}
		_, pushPath := gitPushRepository(rule.Path)
		if r.For == PushOnly && (!pushPath || len(rule.Methods) != 1 || rule.Methods[0] != http.MethodPost) {
			return route{}, fmt.Errorf("%w: route %s must allow only POST to exact receive-pack paths", ErrPush, r.Name)
		}
		if r.For != PushOnly && strings.Contains(strings.ToLower(rule.Path), gitpush.Service) {
			return route{}, fmt.Errorf("%w: route %s allows %s", ErrPush, r.Name, rule.Path)
		}
	}
	return route{Route: r, upstream: u, header: canonical}, nil
}

// allowed reports whether the route lets method reach p, a checked path.
func (r route) allowed(method, p string) bool {
	for _, rule := range r.Allow {
		if !slices.Contains(rule.Methods, method) {
			continue
		}
		if rule.Path == "/" || p == rule.Path || strings.HasPrefix(p, rule.Path+"/") {
			return true
		}
	}
	return false
}

// workerPath checks the path a worker asked for: the route's name, then a clean absolute path.
// Encoded slashes and backslashes, dot segments, empty segments and control characters are refused
// rather than normalised, so what the allowlist matched is exactly what the upstream gets.
func workerPath(r *http.Request) (name, rest string, err error) {
	raw := r.URL.EscapedPath()
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%2e") ||
		strings.Contains(raw, "\\") || strings.Contains(raw, "//") {
		return "", "", errors.New("the path has an encoded separator or an empty segment")
	}
	p := r.URL.Path
	for _, c := range p {
		if c < 0x20 || c == 0x7f {
			return "", "", errors.New("the path has a control character")
		}
	}
	if !strings.HasPrefix(p, "/") {
		return "", "", errors.New("the path is not absolute")
	}
	name, rest, _ = strings.Cut(p[1:], "/")
	rest = "/" + rest
	if path.Clean(rest) != rest && rest != "/" {
		return "", "", errors.New("the path is not clean")
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "." || seg == ".." {
			return "", "", errors.New("the path has a dot segment")
		}
	}
	return name, rest, nil
}

// hopHeaders are never forwarded either way (RFC 9110 section 7.6.1), nor are the worker's own
// credentials, forwarding hints or anything naming the gateway.
var hopHeaders = []string{"Connection", "Keep-Alive", "Proxy-Connection", "Proxy-Authenticate", "Proxy-Authorization",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade"}

// CapabilityHeader carries the run's capability token to the gateway. It is never forwarded.
const CapabilityHeader = "X-Lucy-Capability"

var workerCredentialHeaders = []string{CapabilityHeader, DecisionHeader, HeadSHAHeader, "Authorization", "Cookie", "X-Api-Key", "Api-Key", "Private-Token",
	"X-Auth-Token", "Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip"}

// workerShapeHeaders would let a worker ask for an answer the scrubber cannot read whole: encoded,
// or cut into byte ranges that each hold part of an echoed credential.
var workerShapeHeaders = []string{"Accept-Encoding", "Range", "If-Range"}

// ServeHTTP implements http.Handler.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	recorded := policy.RecordedResource(policy.KindFetch, r.URL.EscapedPath())
	if recorded == "" {
		recorded = "(empty path)"
	}
	deny := func(status int, routeName, reason string) {
		// Recorded first; refused whether or not the record could be written.
		_ = g.cfg.Recorder.Deny(ctx, g.cfg.Org, Denied{Route: routeName, Method: clip(r.Method, MaxMethod), Path: recorded, Reason: reason})
		http.Error(w, "lucy gateway: "+reason, status)
	}
	if !slices.Contains(Methods, r.Method) {
		deny(http.StatusMethodNotAllowed, "", "the method is not an HTTP method lucy forwards")
		return
	}
	if p := r.URL.EscapedPath(); p == ProofKeyPath || p == ProofSignPath {
		g.proof(w, r)
		return
	}
	name, rest, err := workerPath(r)
	if err != nil {
		deny(http.StatusBadRequest, "", err.Error())
		return
	}
	rt, ok := g.routes[name]
	if rt.For != PushOnly && pushes(r) {
		deny(http.StatusForbidden, "", "the gateway never carries a push on an ordinary route")
		return
	}
	if !ok {
		deny(http.StatusNotFound, "", "no such route")
		return
	}
	upstreamPath := rt.upstream.Path + rest
	if rt.For != DaemonOnly && merges(r, upstreamPath) {
		deny(http.StatusForbidden, name, mergeReason)
		return
	}
	if rt.For != DaemonOnly && updatesBranch(r, upstreamPath) {
		deny(http.StatusForbidden, name, "updating a pull request branch needs a daemon forge capability")
		return
	}
	if !rt.allowed(r.Method, rest) {
		deny(http.StatusForbidden, name, "the route does not allow "+r.Method+" on this path")
		return
	}
	// The capability is checked before any credential is read or upstream looked up: a request
	// without one, or with one the daemon refuses, touches neither (LUCY-CRED-003).
	use := Use{Route: name, Method: r.Method, Path: recorded, Upstream: rt.upstream.Host, Capability: r.Header.Get(CapabilityHeader)}
	if use.Capability == "" {
		deny(http.StatusUnauthorized, name, "the request carries no capability")
		return
	}
	if rt.For == PushOnly {
		deadline := http.NewResponseController(w)
		_ = deadline.SetReadDeadline(time.Now().Add(10 * time.Second))
		use.Push = inspectPush(r, rest)
		_ = deadline.SetReadDeadline(time.Time{})
		if use.Push == nil {
			deny(http.StatusForbidden, name, pushReason)
			return
		}
	}
	verified, err := g.cfg.Recorder.Verify(ctx, g.cfg.Org, use)
	if err != nil {
		http.Error(w, "lucy gateway: the request's capability could not be checked", http.StatusServiceUnavailable)
		return
	}
	if !verified {
		http.Error(w, "lucy gateway: the request's capability is refused", http.StatusForbidden)
		return
	}
	if rt.For == DaemonOnly {
		var reason string
		use.Forge, reason = forgeUse(r, upstreamPath, rt)
		if reason != "" {
			deny(http.StatusForbidden, name, reason)
			return
		}
	}
	var secret []byte
	var appRepository string
	if rt.GitHubApp == nil {
		// Check static credentials before looking up the upstream.
		secret, err = g.cfg.Credentials.Credential(ctx, g.cfg.Org, rt.Credential)
		defer clear(secret)
		if err != nil || len(secret) == 0 {
			deny(http.StatusBadGateway, name, "the route's credential is unavailable")
			return
		}
	} else if use.Push != nil {
		appRepository = use.Push.Repository
	} else {
		appRepository = use.Forge.repository
	}
	host := rt.upstream.Hostname()
	port := rt.upstream.Port()
	if port == "" {
		port = "443"
	}
	addrs, err := resolve(ctx, g.cfg.Resolver, g.cfg.Addresses, host)
	if err != nil {
		deny(http.StatusForbidden, name, "the upstream's address is refused")
		return
	}

	// The credential's use is decided and recorded before anything is sent (LUCY-POL-002).
	d, err := g.cfg.Recorder.Decide(ctx, g.cfg.Org, use)
	if err != nil {
		http.Error(w, "lucy gateway: the request could not be decided and recorded", http.StatusServiceUnavailable)
		return
	}
	if !d.Cleared {
		http.Error(w, "lucy gateway: the credential's use was not cleared", http.StatusForbidden)
		return
	}
	seq := d.Seq

	if rt.GitHubApp != nil {
		var apiAddrs []netip.Addr
		if host == githubAPI {
			apiAddrs = addrs
		}
		secret, err = g.appToken(ctx, *rt.GitHubApp, appRepository, apiAddrs)
		if err != nil {
			const reason = "the route's GitHub App credential is unavailable"
			g.complete(ctx, Completed{DecisionSeq: seq, Error: reason})
			http.Error(w, "lucy gateway: "+reason, http.StatusBadGateway)
			return
		}
		defer clear(secret)
	}
	out := g.outgoing(ctx, r, rt, rest, addrs, port, secret)
	resp, err := g.transport.RoundTrip(out) // RoundTrip, not a client: a redirect is never followed
	if err != nil {
		g.complete(ctx, Completed{DecisionSeq: seq, Error: "the upstream call failed"})
		http.Error(w, "lucy gateway: the upstream call failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close() //nolint:errcheck // read fully below
	if rt.GitHubApp != nil && resp.StatusCode == http.StatusUnauthorized {
		g.appTokens.reject(*rt.GitHubApp, appRepository, secret)
	}
	if encoded(resp.Header) {
		g.complete(ctx, Completed{DecisionSeq: seq, Status: resp.StatusCode, Error: "the upstream answered with an encoded body"})
		http.Error(w, "lucy gateway: the upstream answered with an encoded body", http.StatusBadGateway)
		return
	}
	secrets := [][]byte{secret}
	if rt.GitHubApp != nil && rt.For == PushOnly {
		// Git uses HTTP Basic auth. Scrub both the raw token and its encoded header value.
		encoded := []byte(strings.TrimPrefix(out.Header.Get("Authorization"), "Basic "))
		defer clear(encoded)
		secrets = append(secrets, encoded)
	}
	scrubbed := 0
	for k, vs := range resp.Header {
		if slices.Contains(hopHeaders, http.CanonicalHeaderKey(k)) {
			continue
		}
		if rt.GitHubApp != nil && slices.ContainsFunc(secrets, func(secret []byte) bool {
			return strings.Contains(strings.ToLower(k), strings.ToLower(string(secret)))
		}) {
			scrubbed++
			continue
		}
		for _, v := range vs {
			v, n := scrubString(v, secrets)
			scrubbed += n
			w.Header().Add(k, v)
		}
	}
	w.Header().Del("Content-Length") // scrubbing may change the body's length
	w.WriteHeader(resp.StatusCode)
	body := newScrubber(resp.Body, secrets)
	var to io.Writer = w
	if streamed(resp.Header) {
		to = flusher{w: w, c: http.NewResponseController(w)}
	}
	_, copyErr := io.Copy(to, body)
	c := Completed{DecisionSeq: seq, Status: resp.StatusCode, Scrubbed: scrubbed + body.found}
	if copyErr != nil {
		c.Error = "the answer was cut off"
	}
	g.complete(ctx, c)
}

// outgoing is the request the upstream gets: the worker's method, path, query and body, the
// worker's headers less hop-by-hop, credential, forwarding and answer-shaping ones, an
// identity-only Accept-Encoding, and the route's credential.
func (g *Gateway) outgoing(ctx context.Context, r *http.Request, rt route, rest string, addrs []netip.Addr, port string, secret []byte) *http.Request {
	u := *rt.upstream
	u.Path = rt.upstream.Path + rest
	u.RawPath = ""
	u.RawQuery = r.URL.RawQuery
	ctx = context.WithValue(ctx, pinnedKey{}, pinned{addrs: addrs, port: port})
	ctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	context.AfterFunc(ctx, cancel)
	out := r.Clone(ctx)
	out.URL, out.Host, out.RequestURI = &u, u.Host, ""
	for _, h := range slices.Concat(hopHeaders, workerCredentialHeaders, workerShapeHeaders) {
		out.Header.Del(h)
	}
	if rt.For == DaemonOnly || rt.For == PushOnly {
		out.Trailer = nil
		for _, h := range []string{"X-Http-Method", "X-Http-Method-Override", "X-Method-Override"} {
			out.Header.Del(h)
		}
	}
	if rt.For == PushOnly {
		// Only Git's media type and transport framing are needed. Drop method overrides,
		// request shaping, and arbitrary extensions before adding the upstream credential.
		out.Header = http.Header{"Content-Type": {gitpush.RequestType}}
		out.GetBody = nil // never replay a spent push
	}
	out.Header.Set("Accept-Encoding", "identity")
	out.Header.Del(rt.header)
	if rt.GitHubApp != nil && rt.For == PushOnly {
		out.SetBasicAuth("x-access-token", string(secret))
	} else {
		out.Header.Set(rt.header, rt.Prefix+string(secret))
		nameOAuthBeta(out, rt.header, secret)
	}
	return out
}

// encoded reports whether an answer's body is in any content coding but identity.
func encoded(h http.Header) bool {
	for _, v := range h.Values("Content-Encoding") {
		for _, c := range strings.Split(v, ",") {
			if c = strings.TrimSpace(c); c != "" && !strings.EqualFold(c, "identity") {
				return true
			}
		}
	}
	return false
}

// complete records how a forwarded request ended. The answer has already gone to the worker, so a
// failure to record it is only logged in the gateway's own error, never retried with the token.
func (g *Gateway) complete(ctx context.Context, c Completed) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = g.cfg.Recorder.Complete(rctx, g.cfg.Org, c) // the decision before it was recorded; this is only the outcome
}

// clip shortens s to at most max bytes, at a rune boundary.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}

func nameLabel(s string) string { return label(s, 32) }

// orgLabel is an org name as the rest of lucy takes it: 1-63 bytes of a-z, 0-9 and '-'.
func orgLabel(s string) string { return label(s, 63) }

func label(s string, max int) string {
	if s == "" || len(s) > max {
		return fmt.Sprintf("must be 1-%d bytes", max)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' && i > 0) {
			return "may hold only a-z, 0-9 and '-', starting with a letter or digit"
		}
	}
	return ""
}

// mergeReason is why a merge through the gateway is refused: lucy merges only through its one merge
// function, on a recorded clearance (LUCY-VAL-009).
const mergeReason = "a merge needs a daemon forge capability and a matching cleared decision"

// maxInspectedBody bounds the JSON bodies the gateway inspects before forwarding.
const maxInspectedBody = 1 << 20

var (
	// pullMerge is the REST merge of a pull request (PUT /repos/{owner}/{repo}/pulls/{n}/merge)
	// and its auto-merge; branchMerge merges one branch into another (POST /repos/{o}/{r}/merges).
	pullMerge   = regexp.MustCompile(`(?i)/pulls/[0-9]+/(merge|auto-merge)/?$`)
	branchMerge = regexp.MustCompile(`(?i)/repos/[^/]+/[^/]+/merges/?$`)
	// graphMerge names the GraphQL mutations that merge or queue a merge.
	graphMerge = regexp.MustCompile(`(?i)\b(mergePullRequest|enablePullRequestAutoMerge|mergeBranch|enqueuePullRequest)\b`)
	// graphUpdateBranch names the GraphQL mutation that updates a pull request's branch.
	graphUpdateBranch = regexp.MustCompile(`(?i)\bupdatePullRequestBranch\b`)
)

// merges reports whether r, bound for the upstream path p, asks the forge to merge: anything but a
// read of a pull request's merge or auto-merge, a branch merge, or a GraphQL request naming a merge
// mutation.
func merges(r *http.Request, p string) bool {
	if pullMerge.MatchString(p) && r.Method != http.MethodGet && r.Method != http.MethodHead ||
		r.Method == http.MethodPost && branchMerge.MatchString(p) {
		return true
	}
	return graphNames(r, p, graphMerge)
}

// updatesBranch reports whether r, bound for the upstream path p, asks the forge to update a pull
// request's branch: a write to its update-branch endpoint, or a GraphQL request naming the mutation.
func updatesBranch(r *http.Request, p string) bool {
	return !readMethod(r.Method) && pullUpdateBranch.MatchString(p) || graphNames(r, p, graphUpdateBranch)
}

// graphNames reports whether r is a POST to GraphQL whose body has a decoded string matching re. A
// GraphQL body that cannot be read whole or decoded as JSON is taken as one, so nothing slips past
// unread. The body is restored for the next reader.
func graphNames(r *http.Request, p string, re *regexp.Regexp) bool {
	if r.Method != http.MethodPost || !strings.HasSuffix(strings.ToLower(strings.TrimSuffix(p, "/")), "/graphql") || r.Body == nil {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxInspectedBody+1))
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	return err != nil || len(body) > maxInspectedBody || graphMatches(body, re)
}

// graphMatches reports whether a GraphQL body is not one JSON value or holds a string, as the forge
// decodes it, that matches re: a query or operation name, one request or a batch.
func graphMatches(body []byte, re *regexp.Regexp) bool {
	if !json.Valid(body) {
		return true
	}
	d := json.NewDecoder(bytes.NewReader(body))
	for {
		tok, err := d.Token()
		if err != nil {
			return err != io.EOF
		}
		if s, ok := tok.(string); ok && re.MatchString(s) {
			return true
		}
	}
}
