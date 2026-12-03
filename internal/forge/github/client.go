// Package github implements the Tower's forge over each org's credential gateway.
package github

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/tower"
)

// Binding describes an org's daemon-only gateway route and forge identity.
type Binding struct {
	Route       string
	Identity    string
	MergeMethod string // squash by default, or merge
}

// Config resolves each Runway's remote and supplies the daemon's gateway connections.
type Config struct {
	RemoteOf  func(org, project string) (remote string, ok bool, err error) // worktree.Source.RemoteOf
	Binding   func(org string) (Binding, bool)
	Transport func(org string) http.RoundTripper
	Issuer    *capability.Issuer
}

// Client is safe for concurrent use. Each org has its own connection, read caches and rate limit.
type Client struct {
	cfg Config
	mu  sync.Mutex
	org map[string]*orgState
}

type orgState struct {
	transport http.RoundTripper
	mu        sync.Mutex
	until     time.Time
	etags     map[string]cachedResponse
	rules     map[string]cachedRules
}

var _ tower.Forge = (*Client)(nil)

// New creates a forge client. Transport is called once per org, with no network fallback.
func New(cfg Config) *Client {
	return &Client{cfg: cfg, org: make(map[string]*orgState)}
}

var (
	remotePattern = regexp.MustCompile(`^https://github\.com/([a-zA-Z0-9-]+)/([a-zA-Z0-9_.-]+)\.git$`)
	routePattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	commitPattern = regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`)
)

type repository struct {
	client  *Client
	state   *orgState
	binding Binding
	org     string
	owner   string
	name    string
}

func (c *Client) repository(name string) (repository, error) {
	org, project, ok := strings.Cut(name, "/")
	if !ok || org == "" || project == "" || strings.Contains(project, "/") || c.cfg.RemoteOf == nil {
		return repository{}, errors.New("github forge: invalid Runway")
	}
	remote, ok, err := c.cfg.RemoteOf(org, project)
	if err != nil || !ok {
		return repository{}, errors.New("github forge: the Runway's remote could not be resolved")
	}
	match := remotePattern.FindStringSubmatch(remote)
	if match == nil || match[2] == "." || match[2] == ".." {
		return repository{}, errors.New("github forge: the remote must be https://github.com/<owner>/<name>.git")
	}
	if c.cfg.Binding == nil || c.cfg.Transport == nil || c.cfg.Issuer == nil {
		return repository{}, errors.New("github forge: the org's gateway is unavailable")
	}
	binding, ok := c.cfg.Binding(org)
	if !ok || !routePattern.MatchString(binding.Route) {
		return repository{}, errors.New("github forge: the org has no forge route")
	}
	state := c.orgState(org)
	if state.transport == nil {
		return repository{}, errors.New("github forge: the org's gateway is unavailable")
	}
	return repository{c, state, binding, org, match[1], match[2]}, nil
}

func (c *Client) orgState(org string) *orgState {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.org[org]
	if s == nil {
		s = &orgState{
			transport: c.cfg.Transport(org),
			etags:     make(map[string]cachedResponse),
			rules:     make(map[string]cachedRules),
		}
		c.org[org] = s
	}
	return s
}

// Identity returns the account configured for the Runway's org.
func (c *Client) Identity(repo string) string {
	org, _, ok := strings.Cut(repo, "/")
	if !ok || c.cfg.Binding == nil {
		return ""
	}
	binding, ok := c.cfg.Binding(org)
	if !ok {
		return ""
	}
	return binding.Identity
}

func (r repository) path(endpoint string) string {
	return "/repos/" + r.owner + "/" + r.name + endpoint
}

func (r repository) pullPath(number int) string {
	return r.path("/pulls/" + strconv.Itoa(number))
}

func (r repository) issuePath(number int) string {
	return r.path("/issues/" + strconv.Itoa(number))
}
