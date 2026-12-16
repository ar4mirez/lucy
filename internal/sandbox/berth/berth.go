// Package berth is the first Sandbox provider: berth, the separate product that runs one
// container per org (D3a). lucy talks to berth only through berth's documented HTTP API, version
// v1 (berth's docs/api.md and its OpenAPI document), never by importing its code or driving its
// command line. The documents lucy reads are pinned by their schema names; a document of another
// schema is refused rather than guessed at, so a berth that changed its API is held until this
// client's contract tests pass against it.
//
// Every operation that stops the work in an org's container (up, restart, down) is one berth
// refuses without `confirm` set to the org's name. This client sends that confirmation only when
// it is asked to run the operation, and only the guarded sandbox.Sandbox asks, after lucy's policy
// engine cleared it (LUCY-SBX-003).
package berth

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/sandbox"
)

// Type is the provider's type, as an AdapterBinding names it.
const Type = "berth"

// The documents lucy reads, by schema name ("schema": "berth.<kind>/v<N>"). berth bumps a
// document's version when it removes, renames or changes the meaning of a field.
const (
	SchemaAPI   = "berth.api/v1"   // GET /v1: what is serving and what this caller may do
	SchemaInfo  = "berth.info/v1"  // GET /v1/orgs/{org}: an org's connection sheet
	SchemaError = "berth.error/v1" // every failure
	// berth#216's documents (D16).
	SchemaProcess = "berth.process/v1"        // a supervised process
	SchemaMounts  = "berth.mounts/v1"         // an org's socket mounts
	SchemaTools   = "berth.tools/v1"          // an org's pinned tools
	SchemaKeys    = "berth.placement-keys/v1" // the keys that verify placement tokens
	SchemaInspect = "berth.inspect/v1"        // what a container holds, by name and kind (0.15.0)
	// Managed checkouts (0.17.0) and the registered repos they must be of.
	SchemaCheckouts = "berth.checkouts/v1"
	SchemaCheckout  = "berth.checkout/v1"
	SchemaRepos     = "berth.repos/v1"
)

// maxBody bounds what lucy reads of any berth response.
const maxBody = 1 << 20

// Client is a client of berth's API. It implements sandbox.Provider.
type Client struct {
	base  string // "http://berth" on the socket, or an https:// address
	http  *http.Client
	token string // a bearer token, for berth's TCP listener only; never logged
}

var _ sandbox.Provider = (*Client)(nil)

// Options configure a Client.
type Options struct {
	// Socket is the absolute path of berth's Unix socket, which only its owner can open: berth
	// needs no token there. Exactly one of Socket and BaseURL is set.
	Socket string
	// BaseURL is berth's address over the network (https://host:port), with Token.
	BaseURL string
	Token   string
	// HTTP is the client to use for BaseURL (its TLS configuration pins berth's certificate);
	// http.DefaultClient when nil. Ignored for Socket.
	HTTP *http.Client
	// Timeout bounds each call; 10 minutes when zero, since up and restart may pull an image.
	Timeout time.Duration
}

// New returns a client for the berth API that opts name.
func New(opts Options) (*Client, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	switch {
	case opts.Socket != "" && opts.BaseURL != "":
		return nil, errors.New("berth: set a socket or a base URL, not both")
	case opts.Socket != "":
		if !filepath.IsAbs(opts.Socket) || filepath.Clean(opts.Socket) != opts.Socket {
			return nil, fmt.Errorf("berth: the socket must be a clean absolute path, not %q", opts.Socket)
		}
		if opts.Token != "" {
			return nil, errors.New("berth: the socket takes no token")
		}
		socket := opts.Socket
		tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}}
		return &Client{base: "http://berth", http: &http.Client{Transport: tr, Timeout: timeout}}, nil
	case opts.BaseURL != "":
		u, err := url.Parse(opts.BaseURL)
		if err != nil || u.Host == "" || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.User != nil {
			return nil, fmt.Errorf("berth: %q is not a base URL like https://127.0.0.1:8443", opts.BaseURL)
		}
		if u.Scheme != "https" {
			return nil, errors.New("berth: berth serves TCP over TLS only; use an https:// base URL")
		}
		if opts.Token == "" {
			return nil, errors.New("berth: every request over TCP needs a token")
		}
		hc := opts.HTTP
		if hc == nil {
			hc = &http.Client{}
		}
		c := *hc
		if c.Timeout == 0 {
			c.Timeout = timeout
		}
		return &Client{base: "https://" + u.Host, http: &c, token: opts.Token}, nil
	}
	return nil, errors.New("berth: set the socket or a base URL")
}

// Type implements sandbox.Provider.
func (c *Client) Type() string { return Type }

// Server is what berth's GET /v1 says about the server and this caller.
type Server struct {
	Version  string `json:"version"`
	ReadOnly bool   `json:"read_only"`
	Writes   bool   `json:"writes"`
	Restarts bool   `json:"restarts"` // this caller may start, restart and stop orgs
	Admin    bool   `json:"admin"`
}

// Server reads what is serving and what this caller may do.
func (c *Client) Server(ctx context.Context) (Server, error) {
	var doc struct {
		Schema string `json:"schema"`
		Server
	}
	if err := c.call(ctx, http.MethodGet, "/v1", nil, &doc); err != nil {
		return Server{}, err
	}
	if doc.Schema != SchemaAPI {
		return Server{}, fmt.Errorf("%w: GET /v1 answered %q, not %s", ErrContract, doc.Schema, SchemaAPI)
	}
	return doc.Server, nil
}

// Status implements sandbox.Provider with berth's connection sheet, GET /v1/orgs/{org}.
func (c *Client) Status(ctx context.Context, org string) (sandbox.Status, error) {
	var doc struct {
		Schema    string `json:"schema"`
		Org       string `json:"org"`
		Container string `json:"container"`
		State     string `json:"state"`
		StartedAt string `json:"started_at"`
	}
	if err := c.call(ctx, http.MethodGet, orgPath(org, ""), nil, &doc); err != nil {
		return sandbox.Status{}, err
	}
	if doc.Schema != SchemaInfo {
		return sandbox.Status{}, fmt.Errorf("%w: an org's sheet is %q, not %s", ErrContract, doc.Schema, SchemaInfo)
	}
	if doc.Org != org {
		return sandbox.Status{}, fmt.Errorf("%w: asked for org %q, answered for %q", ErrContract, org, doc.Org)
	}
	var running bool
	switch doc.State {
	case "running":
		running = true
	case "stopped":
	default:
		return sandbox.Status{}, fmt.Errorf("%w: org %s is in unknown state %q", ErrContract, org, doc.State)
	}
	st := sandbox.Status{Org: org, Running: running, Container: doc.Container}
	if running {
		st.StartedAt = doc.StartedAt
	}
	return st, nil
}

// Do implements sandbox.Provider: POST /v1/orgs/{org}/{up,restart,down} with the org's name as
// berth's confirmation. It returns when berth has ended the operation.
func (c *Client) Do(ctx context.Context, org string, op sandbox.Op) error {
	if !op.Valid() {
		return fmt.Errorf("berth: unknown operation %q", op)
	}
	body := struct {
		Confirm string `json:"confirm"`
	}{org}
	var doc struct {
		Org string `json:"org"`
	}
	if err := c.call(ctx, http.MethodPost, orgPath(org, string(op)), body, &doc); err != nil {
		return err
	}
	if doc.Org != org {
		return fmt.Errorf("%w: %s of org %q answered for %q", ErrContract, op, org, doc.Org)
	}
	return nil
}

var _ sandbox.Checkouts = (*Client)(nil)

// Version implements sandbox.Checkouts with GET /v1.
func (c *Client) Version(ctx context.Context) (string, error) {
	s, err := c.Server(ctx)
	return s.Version, err
}

// Checkouts implements sandbox.Checkouts: GET /v1/orgs/{org}/checkouts.
func (c *Client) Checkouts(ctx context.Context, org string) ([]sandbox.Checkout, error) {
	var doc struct {
		Schema    string `json:"schema"`
		Org       string `json:"org"`
		Checkouts []struct {
			Prefix    string `json:"prefix"`
			Repo      string `json:"repo"`
			Relay     string `json:"relay"`
			SocketDir string `json:"socket_dir"`
			Active    bool   `json:"active"`
		} `json:"checkouts"`
	}
	if err := c.call(ctx, http.MethodGet, orgPath(org, "checkouts"), nil, &doc); err != nil {
		return nil, err
	}
	if doc.Schema != SchemaCheckouts || doc.Org != org {
		return nil, fmt.Errorf("%w: asked for org %s's checkouts, answered %s for %q", ErrContract, org, doc.Schema, doc.Org)
	}
	out := make([]sandbox.Checkout, 0, len(doc.Checkouts))
	for _, x := range doc.Checkouts {
		out = append(out, sandbox.Checkout{Prefix: x.Prefix, Repo: x.Repo, Relay: x.Relay, SocketDir: x.SocketDir, Active: x.Active})
	}
	return out, nil
}

// SetCheckout implements sandbox.Checkouts: PUT /v1/orgs/{org}/checkouts/{prefix}, what
// `berth repo checkouts <org> add` does. It restarts nothing, and needs a berth that allows writes.
func (c *Client) SetCheckout(ctx context.Context, org string, co sandbox.Checkout) error {
	if !validPrefix(co.Prefix) {
		return fmt.Errorf("berth: %q is not a checkout prefix: letters, digits, dot, underscore and dash, ending in -", co.Prefix)
	}
	body := struct {
		Repo      string `json:"repo"`
		Relay     string `json:"relay"`
		SocketDir string `json:"socket_dir"`
	}{co.Repo, co.Relay, co.SocketDir}
	var doc struct {
		Schema string `json:"schema"`
		Org    string `json:"org"`
		Prefix string `json:"prefix"`
	}
	if err := c.call(ctx, http.MethodPut, orgPath(org, "checkouts/"+co.Prefix), body, &doc); err != nil {
		return err
	}
	if doc.Schema != SchemaCheckout || doc.Org != org || doc.Prefix != co.Prefix {
		return fmt.Errorf("%w: registered %s for org %s, answered %s for %q of %q", ErrContract, co.Prefix, org, doc.Schema, doc.Prefix, doc.Org)
	}
	return nil
}

// Repos implements sandbox.Checkouts: GET /v1/orgs/{org}/repos. A local repo, which has no host,
// is left out.
func (c *Client) Repos(ctx context.Context, org string) ([]string, error) {
	var doc struct {
		Schema string `json:"schema"`
		Org    string `json:"org"`
		Repos  []struct {
			Repo string `json:"repo"`
		} `json:"repos"`
	}
	if err := c.call(ctx, http.MethodGet, orgPath(org, "repos"), nil, &doc); err != nil {
		return nil, err
	}
	if doc.Schema != SchemaRepos || doc.Org != org {
		return nil, fmt.Errorf("%w: asked for org %s's repos, answered %s for %q", ErrContract, org, doc.Schema, doc.Org)
	}
	out := make([]string, 0, len(doc.Repos))
	for _, r := range doc.Repos {
		if r.Repo != "" {
			out = append(out, r.Repo)
		}
	}
	return out, nil
}

// validPrefix is berth's rule for a checkout's prefix, checked before it goes into a path.
func validPrefix(s string) bool {
	if len(s) < 2 || s[len(s)-1] != '-' || s[0] == '.' || s[0] == '_' || s[0] == '-' {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

var _ sandbox.Inspector = (*Client)(nil)

// Inspect implements sandbox.Inspector: GET /v1/orgs/{org}/inspect. berth classifies each value
// where it reads it and never sends one; lucy decodes only names, kinds, targets and flags.
func (c *Client) Inspect(ctx context.Context, org string) (sandbox.Inspection, error) {
	var doc struct {
		Schema    string `json:"schema"`
		Org       string `json:"org"`
		State     string `json:"state"`
		Inspected bool   `json:"inspected"`
		Reason    string `json:"reason"`
		Sources   []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Reason string `json:"reason"`
		} `json:"sources"`
		Environment []struct {
			Name    string `json:"name"`
			Source  string `json:"source"`
			Process string `json:"process"`
			Kind    string `json:"kind"`
		} `json:"environment"`
		Mounts []struct {
			Kind   string   `json:"kind"`
			Target string   `json:"target"`
			Flags  []string `json:"flags"`
		} `json:"mounts"`
	}
	if err := c.call(ctx, http.MethodGet, orgPath(org, "inspect"), nil, &doc); err != nil {
		return sandbox.Inspection{}, err
	}
	if doc.Schema != SchemaInspect || doc.Org != org {
		return sandbox.Inspection{}, fmt.Errorf("%w: asked to inspect org %s, answered %s for %q", ErrContract, org, doc.Schema, doc.Org)
	}
	switch doc.State {
	case "running", "stopped", "unknown":
	default:
		return sandbox.Inspection{}, fmt.Errorf("%w: org %s is in unknown state %q", ErrContract, org, doc.State)
	}
	// An inspected container has lists, if empty ones: a missing one is not "nothing there".
	if doc.Inspected && (doc.Sources == nil || doc.Environment == nil || doc.Mounts == nil) {
		return sandbox.Inspection{}, fmt.Errorf("%w: org %s is inspected without its sources, environment and mounts", ErrContract, org)
	}
	out := sandbox.Inspection{Org: org, State: doc.State, Inspected: doc.Inspected, Reason: doc.Reason}
	for _, s := range doc.Sources {
		out.Sources = append(out.Sources, sandbox.InspectedSource{Name: s.Name, Status: s.Status, Reason: s.Reason})
	}
	for _, v := range doc.Environment {
		if v.Name == "" || v.Kind == "" {
			return sandbox.Inspection{}, fmt.Errorf("%w: org %s has a variable without a name or a kind", ErrContract, org)
		}
		out.Environment = append(out.Environment, sandbox.InspectedVar{Name: v.Name, Source: v.Source, Process: v.Process, Kind: v.Kind})
	}
	for _, m := range doc.Mounts {
		if m.Target == "" || m.Flags == nil {
			return sandbox.Inspection{}, fmt.Errorf("%w: org %s has a mount without a target or its flags", ErrContract, org)
		}
		out.Mounts = append(out.Mounts, sandbox.InspectedMount{Kind: m.Kind, Target: m.Target, Flags: m.Flags})
	}
	return out, nil
}

var _ sandbox.Processes = (*Client)(nil)

// processDoc is berth.process/v1.
type processDoc struct {
	Schema    string   `json:"schema"`
	Org       string   `json:"org"`
	Name      string   `json:"name"`
	Argv      []string `json:"argv"`
	State     string   `json:"state"`
	PID       *int     `json:"pid"`
	StartedAt *string  `json:"started_at"`
	ExitCode  *int     `json:"exit_code"`
	Restarts  int      `json:"restarts"`
}

func (d processDoc) process(org, name string) (sandbox.Process, error) {
	if d.Schema != SchemaProcess || d.Org != org || d.Name != name {
		return sandbox.Process{}, fmt.Errorf("%w: asked for process %s of org %s, answered %s for %s of %s", ErrContract, name, org, d.Schema, d.Name, d.Org)
	}
	switch d.State {
	case "starting", "running", "exited", "backoff":
	default:
		return sandbox.Process{}, fmt.Errorf("%w: process %s is in unknown state %q", ErrContract, name, d.State)
	}
	p := sandbox.Process{Org: org, Name: name, Argv: d.Argv, State: d.State, Restarts: d.Restarts}
	if d.PID != nil {
		p.PID = *d.PID
	}
	if d.ExitCode != nil {
		p.Exited, p.ExitCode = true, *d.ExitCode
	}
	if d.StartedAt != nil {
		t, err := time.Parse(time.RFC3339, *d.StartedAt)
		if err != nil {
			return sandbox.Process{}, fmt.Errorf("%w: process %s's start %q", ErrContract, name, *d.StartedAt)
		}
		p.StartedAt = t
	}
	return p, nil
}

// processPath is /v1/orgs/{org}/processes/{name}, with the name checked.
func processPath(org, name string) (string, error) {
	if !validProcess(name) {
		return "", fmt.Errorf("berth: %q is not a process name: lowercase letters, digits and dashes, up to 32", name)
	}
	return orgPath(org, "processes/"+name), nil
}

func validProcess(name string) bool {
	if name == "" || len(name) > 32 || name[0] == '-' {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

// StartProcess implements sandbox.Processes: POST /v1/orgs/{org}/processes/{name}, never
// restarted, with a placement token when the spec asks for one.
func (c *Client) StartProcess(ctx context.Context, org, name string, spec sandbox.ProcessSpec) (sandbox.Process, error) {
	path, err := processPath(org, name)
	if err != nil {
		return sandbox.Process{}, err
	}
	if len(spec.Argv) == 0 || spec.Argv[0] == "" {
		return sandbox.Process{}, errors.New("berth: a process needs a command")
	}
	body := struct {
		Argv      []string          `json:"argv"`
		Cwd       string            `json:"cwd,omitempty"`
		Env       map[string]string `json:"env,omitempty"`
		Placement bool              `json:"placement,omitempty"`
		Restart   string            `json:"restart"`
		StopGrace int               `json:"stop_grace_seconds,omitempty"`
	}{Argv: spec.Argv, Cwd: spec.Cwd, Env: spec.Env, Placement: spec.Placement, Restart: "never"}
	if spec.StopGrace > 0 {
		body.StopGrace = min(max(int(spec.StopGrace/time.Second), 1), 300)
	}
	var doc processDoc
	if err := c.call(ctx, http.MethodPost, path, body, &doc); err != nil {
		return sandbox.Process{}, err
	}
	return doc.process(org, name)
}

// Process implements sandbox.Processes: GET /v1/orgs/{org}/processes/{name}.
func (c *Client) Process(ctx context.Context, org, name string) (sandbox.Process, error) {
	path, err := processPath(org, name)
	if err != nil {
		return sandbox.Process{}, err
	}
	var doc processDoc
	if err := c.call(ctx, http.MethodGet, path, nil, &doc); err != nil {
		return sandbox.Process{}, err
	}
	return doc.process(org, name)
}

// StopProcess implements sandbox.Processes: DELETE /v1/orgs/{org}/processes/{name}.
func (c *Client) StopProcess(ctx context.Context, org, name string) (sandbox.Process, error) {
	path, err := processPath(org, name)
	if err != nil {
		return sandbox.Process{}, err
	}
	var doc processDoc
	if err := c.call(ctx, http.MethodDelete, path, nil, &doc); err != nil {
		return sandbox.Process{}, err
	}
	return doc.process(org, name)
}

// Mounts implements sandbox.Processes: GET /v1/orgs/{org}/mounts.
func (c *Client) Mounts(ctx context.Context, org string) ([]sandbox.Mount, bool, error) {
	var doc struct {
		Schema  string `json:"schema"`
		Org     string `json:"org"`
		Pending bool   `json:"pending"`
		Mounts  []struct {
			Name    string `json:"name"`
			Source  string `json:"source"`
			Target  string `json:"target"`
			Applied bool   `json:"applied"`
		} `json:"mounts"`
	}
	if err := c.call(ctx, http.MethodGet, orgPath(org, "mounts"), nil, &doc); err != nil {
		return nil, false, err
	}
	if doc.Schema != SchemaMounts || doc.Org != org {
		return nil, false, fmt.Errorf("%w: asked for org %s's mounts, answered %s for %q", ErrContract, org, doc.Schema, doc.Org)
	}
	out := make([]sandbox.Mount, 0, len(doc.Mounts))
	for _, m := range doc.Mounts {
		out = append(out, sandbox.Mount{Name: m.Name, Source: m.Source, Target: m.Target, Applied: m.Applied})
	}
	return out, doc.Pending, nil
}

// Tools implements sandbox.Processes: GET /v1/orgs/{org}/tools.
func (c *Client) Tools(ctx context.Context, org string) ([]sandbox.Tool, error) {
	var doc struct {
		Schema string `json:"schema"`
		Org    string `json:"org"`
		Tools  []struct {
			Name      string `json:"name"`
			Source    string `json:"source"`
			Version   string `json:"version"`
			Installed bool   `json:"installed"`
		} `json:"tools"`
	}
	if err := c.call(ctx, http.MethodGet, orgPath(org, "tools"), nil, &doc); err != nil {
		return nil, err
	}
	if doc.Schema != SchemaTools || doc.Org != org {
		return nil, fmt.Errorf("%w: asked for org %s's tools, answered %s for %q", ErrContract, org, doc.Schema, doc.Org)
	}
	out := make([]sandbox.Tool, 0, len(doc.Tools))
	for _, t := range doc.Tools {
		out = append(out, sandbox.Tool{Name: t.Name, Source: t.Source, Version: t.Version, Installed: t.Installed})
	}
	return out, nil
}

// PlacementKeys implements sandbox.Processes: GET /v1/placement/keys. A key whose alg is not
// Ed25519, or whose bytes or not_after do not parse, is a contract break.
func (c *Client) PlacementKeys(ctx context.Context) ([]sandbox.PlacementKey, error) {
	var doc struct {
		Schema string `json:"schema"`
		Keys   []struct {
			ID        string `json:"id"`
			Alg       string `json:"alg"`
			PublicKey string `json:"public_key"`
			NotAfter  string `json:"not_after"`
		} `json:"keys"`
	}
	if err := c.call(ctx, http.MethodGet, "/v1/placement/keys", nil, &doc); err != nil {
		return nil, err
	}
	if doc.Schema != SchemaKeys {
		return nil, fmt.Errorf("%w: the placement keys are %q, not %s", ErrContract, doc.Schema, SchemaKeys)
	}
	out := make([]sandbox.PlacementKey, 0, len(doc.Keys))
	for _, k := range doc.Keys {
		pub, err := base64.StdEncoding.DecodeString(k.PublicKey)
		na, terr := time.Parse(time.RFC3339, k.NotAfter)
		if k.Alg != "Ed25519" || err != nil || len(pub) != ed25519.PublicKeySize || terr != nil || k.ID == "" {
			return nil, fmt.Errorf("%w: placement key %q is not an Ed25519 key with a not_after", ErrContract, k.ID)
		}
		out = append(out, sandbox.PlacementKey{ID: k.ID, PublicKey: ed25519.PublicKey(pub), NotAfter: na})
	}
	return out, nil
}

// ErrContract is a berth answer that is not the documented one.
var ErrContract = errors.New("berth: the answer does not match berth's documented API")

// Error is berth's berth.error/v1 document.
type Error struct {
	Status  int    `json:"-"`
	Kind    string `json:"kind"`
	Code    int    `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint"`
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("berth: %s (%d): %s", e.Kind, e.Status, e.Message)
	if e.Hint != "" {
		msg += " (" + e.Hint + ")"
	}
	return msg
}

// Unwrap maps berth's documented error kinds onto the sandbox's errors.
func (e *Error) Unwrap() error {
	switch {
	case e.Status == http.StatusNotFound:
		return sandbox.ErrNotFound
	case e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden:
		return sandbox.ErrRefused
	case e.Status == http.StatusConflict:
		return sandbox.ErrState
	case e.Status >= http.StatusInternalServerError:
		return sandbox.ErrUnavailable
	}
	return nil
}

// orgPath is /v1/orgs/{org}[/{op}], with the org checked and escaped.
func orgPath(org, op string) string {
	p := "/v1/orgs/" + url.PathEscape(org)
	if op != "" {
		p += "/" + op
	}
	return p
}

// call sends one request and decodes berth's answer into out, or its error document.
func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	if strings.HasPrefix(path, "/v1/orgs/") {
		org, _, _ := strings.Cut(strings.TrimPrefix(path, "/v1/orgs/"), "/")
		if u, err := url.PathUnescape(org); err != nil || !sandbox.ValidOrg(u) {
			return fmt.Errorf("berth: %q is not an org name", org)
		}
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %s %s: %w", sandbox.ErrUnavailable, method, path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // read fully below
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fmt.Errorf("%w: reading %s %s: %w", sandbox.ErrUnavailable, method, path, err)
	}
	if len(data) > maxBody {
		return fmt.Errorf("%w: %s %s answered more than %d bytes", ErrContract, method, path, maxBody)
	}
	if resp.StatusCode != http.StatusOK {
		e := &Error{Status: resp.StatusCode}
		var doc struct {
			Schema string `json:"schema"`
			*Error
		}
		doc.Error = e
		if json.Unmarshal(data, &doc) != nil || doc.Schema != SchemaError {
			return fmt.Errorf("%w: %s %s answered %d without a %s document", ErrContract, method, path, resp.StatusCode, SchemaError)
		}
		return e
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%w: %s %s: %w", ErrContract, method, path, err)
	}
	return nil
}

// ContractMajor is the major version of the berth contract this client implements: berth's API v1
// and the documents named above. A Sandbox binding of type berth names a 1.x version.
const ContractMajor = 1

// Open is the berth provider's sandbox.Factory. Its binding's config takes `socket`, the absolute
// path of berth's Unix socket, berth's default way in, which needs no token. A TCP listener needs
// a token, and tokens come from the credential gateway (m1 slice 4), never from a binding.
func Open(b sandbox.Binding) (sandbox.Provider, error) {
	if b.Type != Type {
		return nil, fmt.Errorf("berth: binding %s/%s is of type %q", b.Namespace, b.Name, b.Type)
	}
	if err := sandbox.CheckVersion(b, ContractMajor); err != nil {
		return nil, err
	}
	if err := sandbox.CheckConfig(b, "socket"); err != nil {
		return nil, err
	}
	socket, _ := b.Config["socket"].(string)
	if socket == "" {
		return nil, fmt.Errorf("berth: binding %s/%s names no socket", b.Namespace, b.Name)
	}
	return New(Options{Socket: socket})
}
