package gateway

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/gitpush"
	"github.com/ar4mirez/lucy/internal/vault"
)

// GitHubApp names two vault entries for an App and how to find its installation.
// IdentityRepository scopes the forge's startup identity query.
type GitHubApp struct {
	AppIDEntry         string
	PrivateKeyEntry    string
	Installation       string
	IdentityRepository string
}

const (
	githubAPI       = "api.github.com"
	appRefreshLead  = 5 * time.Minute
	appClockSkew    = time.Minute
	appAuthTimeout  = 15 * time.Second
	maxAppReplySize = 128 << 10
)

var (
	errAppAuth      = errors.New("gateway: GitHub App authentication failed")
	appTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// githubAppPermissions is the repository permission set approved by D18.
var githubAppPermissions = map[string]string{
	"contents": "write", "pull_requests": "write", "issues": "write", "workflows": "write",
	"checks": "read", "statuses": "read", "metadata": "read",
}

func checkAppRoute(r Route, upstream *url.URL) error {
	app := r.GitHubApp
	invalid := func(reason string) error {
		return fmt.Errorf("gateway: route %s: %s", r.Name, reason)
	}
	if r.Credential != "" || r.Header != "" || r.Prefix != "" {
		return invalid("githubApp cannot be combined with a static credential or header")
	}
	if vault.CheckLabel(app.AppIDEntry) != "" || vault.CheckLabel(app.PrivateKeyEntry) != "" ||
		app.AppIDEntry == app.PrivateKeyEntry {
		return invalid("githubApp needs separate, valid App ID and private key entry names")
	}
	if app.Installation != "repository" {
		return invalid("githubApp installation lookup must be repository")
	}
	if upstream.Path != "" || upstream.RawPath != "" || upstream.ForceQuery {
		return invalid("githubApp needs an upstream without a base path or query")
	}
	switch r.For {
	case PushOnly:
		if upstream.Host != "github.com" || app.IdentityRepository != "" {
			return invalid("a GitHub App push route needs https://github.com and uses the repository in the push")
		}
	case DaemonOnly:
		if upstream.Host != githubAPI {
			return invalid("a GitHub App forge route needs https://api.github.com")
		}
		rt := route{Route: r}
		if rt.allowed(http.MethodPost, "/graphql") &&
			(!gitpush.Repository(app.IdentityRepository) || !rt.allowed(http.MethodGet, "/repos/"+app.IdentityRepository)) {
			return invalid("GitHub App GraphQL needs an identityRepository with an allowed repository GET")
		}
		for _, rule := range r.Allow {
			if rule.Path != "/graphql" && appRESTRepository(rule.Path) == "" {
				return invalid("a GitHub App forge rule must name a repository path or /graphql")
			}
		}
	default:
		return invalid("githubApp needs a dedicated daemon or push route")
	}
	return nil
}

func appRESTRepository(path string) string {
	tail, ok := strings.CutPrefix(path, "/repos/")
	owner, rest, found := strings.Cut(tail, "/")
	name, _, _ := strings.Cut(rest, "/")
	repo := owner + "/" + name
	if !ok || !found || !gitpush.Repository(repo) {
		return ""
	}
	return repo
}

// checkAppEntries rejects a gateway binding with missing App entries at startup.
// Credential bytes are requested anew when a JWT needs to be signed.
func (g *Gateway) checkAppEntries() error {
	ctx, cancel := context.WithTimeout(context.Background(), appAuthTimeout)
	defer cancel()
	checked := make(map[string]bool)
	for _, rt := range g.cfg.Routes {
		if rt.GitHubApp == nil {
			continue
		}
		for _, name := range []string{rt.GitHubApp.AppIDEntry, rt.GitHubApp.PrivateKeyEntry} {
			if checked[name] {
				continue
			}
			value, err := g.cfg.Credentials.Credential(ctx, g.cfg.Org, name)
			clear(value)
			if err != nil || len(value) == 0 {
				return fmt.Errorf("gateway: route %s names an unavailable GitHub App vault entry", rt.Name)
			}
			checked[name] = true
		}
	}
	return nil
}

type appTokenKey struct {
	appIDEntry, privateKeyEntry, repository string
}

func tokenKey(app GitHubApp, repository string) appTokenKey {
	return appTokenKey{app.AppIDEntry, app.PrivateKeyEntry, strings.ToLower(repository)}
}

type appTokenCache struct {
	mu      sync.Mutex
	entries map[appTokenKey]*appToken
}

type appToken struct {
	mu        sync.Mutex
	value     []byte
	refreshAt time.Time
}

func (c *appTokenCache) entry(key appTokenKey) *appToken {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[appTokenKey]*appToken)
	}
	if c.entries[key] == nil {
		c.entries[key] = &appToken{}
	}
	return c.entries[key]
}

func (c *appTokenCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, token := range c.entries {
		token.mu.Lock()
		clear(token.value)
		token.value = nil
		token.mu.Unlock()
	}
}

func (c *appTokenCache) reject(app GitHubApp, repository string, value []byte) {
	token := c.entry(tokenKey(app, repository))
	token.mu.Lock()
	defer token.mu.Unlock()
	if bytes.Equal(token.value, value) {
		clear(token.value)
		token.value = nil
	}
}

func (g *Gateway) appToken(ctx context.Context, app GitHubApp, repository string, apiAddrs []netip.Addr) ([]byte, error) {
	if !gitpush.Repository(repository) {
		return nil, errAppAuth
	}
	ctx, cancel := context.WithTimeout(ctx, min(appAuthTimeout, g.cfg.Timeout))
	defer cancel()
	key := tokenKey(app, repository)
	token := g.appTokens.entry(key)
	token.mu.Lock()
	defer token.mu.Unlock()
	if ctx.Err() != nil {
		return nil, errAppAuth
	}
	if len(token.value) != 0 && g.now().Before(token.refreshAt) {
		return bytes.Clone(token.value), nil
	}
	clear(token.value)
	token.value = nil
	value, refreshAt, err := g.mintAppToken(ctx, app, key.repository, apiAddrs)
	if err != nil {
		return nil, err
	}
	if g.now().Before(refreshAt) {
		token.value, token.refreshAt = bytes.Clone(value), refreshAt
	}
	return value, nil
}

func (g *Gateway) mintAppToken(ctx context.Context, app GitHubApp, repo string, apiAddrs []netip.Addr) ([]byte, time.Time, error) {
	jwt, err := g.signAppJWT(ctx, app)
	if err != nil {
		return nil, time.Time{}, err
	}
	if len(apiAddrs) == 0 {
		// A cleared push goes to GitHub's Git host. The exchange still uses the API host.
		apiAddrs, err = resolve(ctx, g.cfg.Resolver, g.cfg.Addresses, githubAPI)
		if err != nil {
			return nil, time.Time{}, errAppAuth
		}
	}
	ctx = context.WithValue(ctx, pinnedKey{}, pinned{addrs: apiAddrs, port: "443"})
	var installation struct {
		ID int64 `json:"id"`
	}
	if !g.appAPI(ctx, http.MethodGet, "/repos/"+repo+"/installation", jwt, nil, http.StatusOK, &installation) ||
		installation.ID <= 0 {
		return nil, time.Time{}, errAppAuth
	}
	_, name, _ := strings.Cut(repo, "/")
	body, err := json.Marshal(struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}{[]string{name}, githubAppPermissions})
	if err != nil {
		return nil, time.Time{}, errAppAuth
	}
	var reply struct {
		Token        string            `json:"token"`
		ExpiresAt    time.Time         `json:"expires_at"`
		Permissions  map[string]string `json:"permissions"`
		Repositories []struct {
			FullName string `json:"full_name"`
		} `json:"repositories"`
	}
	endpoint := "/app/installations/" + strconv.FormatInt(installation.ID, 10) + "/access_tokens"
	if !g.appAPI(ctx, http.MethodPost, endpoint, jwt, body, http.StatusCreated, &reply) ||
		len(reply.Token) > 8192 || !appTokenPattern.MatchString(reply.Token) || !maps.Equal(reply.Permissions, githubAppPermissions) ||
		len(reply.Repositories) != 1 || !strings.EqualFold(reply.Repositories[0].FullName, repo) {
		return nil, time.Time{}, errAppAuth
	}
	now := g.now()
	lifetime := reply.ExpiresAt.Sub(now)
	if lifetime <= appClockSkew || lifetime > time.Hour+appClockSkew || ctx.Err() != nil {
		return nil, time.Time{}, errAppAuth
	}
	return []byte(reply.Token), now.Add(min(lifetime-appClockSkew, time.Hour) - appRefreshLead), nil
}

func (g *Gateway) signAppJWT(ctx context.Context, app GitHubApp) (string, error) {
	id, err := g.cfg.Credentials.Credential(ctx, g.cfg.Org, app.AppIDEntry)
	defer clear(id)
	if err != nil {
		return "", errAppAuth
	}
	issuer := string(bytes.TrimSpace(id))
	n, err := strconv.ParseUint(issuer, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != issuer {
		return "", errAppAuth
	}
	key, err := g.cfg.Credentials.Credential(ctx, g.cfg.Org, app.PrivateKeyEntry)
	defer clear(key)
	if err != nil {
		return "", errAppAuth
	}
	block, rest := pem.Decode(key)
	if block == nil {
		return "", errAppAuth
	}
	defer clear(block.Bytes)
	if len(bytes.TrimSpace(rest)) != 0 || len(block.Headers) != 0 {
		return "", errAppAuth
	}
	var rsaKey *rsa.PrivateKey
	switch block.Type {
	case "RSA PRIVATE KEY":
		rsaKey, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "PRIVATE KEY":
		var parsed any
		parsed, err = x509.ParsePKCS8PrivateKey(block.Bytes)
		rsaKey, _ = parsed.(*rsa.PrivateKey)
	}
	if err != nil || rsaKey == nil || rsaKey.N.BitLen() < 2048 {
		return "", errAppAuth
	}
	now := g.now()
	claims, err := json.Marshal(struct {
		Issuer   string `json:"iss"`
		IssuedAt int64  `json:"iat"`
		Expiry   int64  `json:"exp"`
	}{issuer, now.Add(-time.Minute).Unix(), now.Add(2 * time.Minute).Unix()})
	if err != nil {
		return "", errAppAuth
	}
	base64URL := base64.RawURLEncoding
	payload := base64URL.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + base64URL.EncodeToString(claims)
	digest := sha256.Sum256([]byte(payload))
	signature, err := rsa.SignPKCS1v15(nil, rsaKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", errAppAuth
	}
	return payload + "." + base64URL.EncodeToString(signature), nil
}

// appAPI sends a gateway-owned request. It shares the gateway's checked transport and discards
// upstream errors so JWTs and installation tokens stay out of response and audit text.
func (g *Gateway) appAPI(ctx context.Context, method, endpoint, jwt string, body []byte, status int, out any) bool {
	req, err := http.NewRequestWithContext(ctx, method, "https://"+githubAPI+endpoint, bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.transport.RoundTrip(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close() //nolint:errcheck // read fully below
	if resp.StatusCode != status || encoded(resp.Header) {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAppReplySize+1))
	defer clear(data)
	return err == nil && len(data) <= maxAppReplySize && json.Unmarshal(data, out) == nil
}
