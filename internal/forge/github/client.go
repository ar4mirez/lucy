// Package github implements the Tower's forge over each org's credential gateway.
package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/tower"
)

// Binding describes an org's daemon-only gateway route and forge identity.
type Binding struct {
	Route    string
	Identity string
}

// Config resolves each Runway's remote and supplies the daemon's gateway connections.
type Config struct {
	RemoteOf  func(org, project string) (remote, mergeMethod string, ok bool, err error) // worktree.Source.ForgeRemote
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
	quota     quota
	etags     map[string]cachedResponse
	rules     map[string]cachedRules
}

var _ tower.Forge = (*Client)(nil)

// New creates a forge client. Transport is called once per org, with no network fallback.
func New(cfg Config) *Client {
	return &Client{cfg: cfg, org: make(map[string]*orgState)}
}

// Close closes idle connections to the orgs' gateways.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, state := range c.org {
		if transport, ok := state.transport.(interface{ CloseIdleConnections() }); ok {
			transport.CloseIdleConnections()
		}
	}
}

var (
	remotePattern = regexp.MustCompile(`^https://github\.com/([a-zA-Z0-9-]+)/([a-zA-Z0-9_.-]+)\.git$`)
	routePattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	commitPattern = regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`)
)

type repository struct {
	client      *Client
	state       *orgState
	binding     Binding
	org         string
	owner       string
	name        string
	mergeMethod string
}

var (
	errConfig = errors.New("github forge configuration")
	// ErrGatewayConnection can clear while the org's gateway is coming up.
	ErrGatewayConnection = errors.New("github forge: the gateway connection failed")
)

// Local reports an error found before anything was sent: the Runway's remote, the takeover gate
// or the org's binding. It costs the host nothing and can clear at any moment.
func Local(err error) bool { return errors.Is(err, errConfig) }

// Refusal reports an error that retrying the same operation cannot repair.
func Refusal(err error) bool {
	if errors.Is(err, errConfig) {
		return true
	}
	if reply, ok := errors.AsType[*responseError](err); ok {
		switch reply.status {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone:
			return true
		}
	}
	return false
}

func (c *Client) repository(name string) (repository, error) {
	org, project, ok := strings.Cut(name, "/")
	if !ok || org == "" || project == "" || strings.Contains(project, "/") || c.cfg.RemoteOf == nil {
		return repository{}, fmt.Errorf("%w: invalid Runway", errConfig)
	}
	remote, method, ok, err := c.cfg.RemoteOf(org, project)
	if err != nil || !ok {
		return repository{}, fmt.Errorf("%w: the Runway's remote could not be resolved", errConfig)
	}
	match := remotePattern.FindStringSubmatch(remote)
	if match == nil || match[2] == "." || match[2] == ".." {
		return repository{}, fmt.Errorf("%w: the remote must be https://github.com/<owner>/<name>.git", errConfig)
	}
	if method == "" {
		method = "squash"
	}
	if method != "merge" && method != "squash" {
		return repository{}, fmt.Errorf("%w: unsupported merge method", errConfig)
	}
	r, err := c.route(org)
	if err != nil {
		return repository{}, err
	}
	r.owner, r.name, r.mergeMethod = match[1], match[2], method
	return r, nil
}

func (c *Client) route(org string) (repository, error) {
	if c.cfg.Binding == nil || c.cfg.Transport == nil || c.cfg.Issuer == nil {
		return repository{}, fmt.Errorf("%w: the org's gateway is unavailable", errConfig)
	}
	binding, ok := c.cfg.Binding(org)
	if !ok || !routePattern.MatchString(binding.Route) {
		return repository{}, fmt.Errorf("%w: the org has no forge route", errConfig)
	}
	state := c.orgState(org)
	if state.transport == nil {
		return repository{}, fmt.Errorf("%w: the org's gateway is unavailable", errConfig)
	}
	return repository{client: c, state: state, binding: binding, org: org}, nil
}

// VerifyIdentity checks the installation's authenticated viewer without reading a repository.
func (c *Client) VerifyIdentity(ctx context.Context, org string) error {
	r, err := c.route(org)
	if err != nil {
		return err
	}
	payload := struct {
		Query string `json:"query"`
	}{gateway.ForgeIdentityQuery}
	reply, err := r.read(ctx, call{method: http.MethodPost, path: "/graphql", body: payload})
	if err != nil {
		return err
	}
	var envelope struct {
		Errors []struct{} `json:"errors"`
		Data   struct {
			Viewer struct {
				Login string `json:"login"`
			} `json:"viewer"`
		} `json:"data"`
	}
	if err := decode(reply.body, &envelope); err != nil {
		return err
	}
	if len(envelope.Errors) != 0 || envelope.Data.Viewer.Login == "" {
		return fmt.Errorf("%w: the authenticated viewer did not report a login", errConfig)
	}
	if envelope.Data.Viewer.Login != r.binding.Identity || !strings.HasSuffix(r.binding.Identity, "[bot]") {
		return fmt.Errorf("%w: the authenticated viewer does not match the configured App bot", errConfig)
	}
	return nil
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
