// Package server serves lucy's typed API (package api) over HTTP/1.1: today on the daemon's unix
// socket, behind a PeerListener that admits only the owner; from m1 the same handler serves HTTPS
// for paired devices, behind their own authentication. The handler never trusts the transport
// alone: every call is authorized against the caller on its context (LUCY-API-004), decoded
// strictly (LUCY-API-006), and, if it mutates anything, recorded as an api.command event before it
// runs (LUCY-API-005).
package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"reflect"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/audit"
	"github.com/ar4mirez/lucy/internal/backup"
	"github.com/ar4mirez/lucy/internal/bench"
	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/remote"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/shadow"
	"github.com/ar4mirez/lucy/internal/takeover"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// Timeouts. They bound how long one slow or stuck client can hold a connection or a handler.
const (
	DefaultCallTimeout = 10 * time.Second
	ReadHeaderTimeout  = 5 * time.Second
	ReadTimeout        = 15 * time.Second
	WriteTimeout       = 30 * time.Second
	IdleTimeout        = 60 * time.Second
	MaxHeaderBytes     = 8 << 10
)

// CommandStream is the event stream api.command events are appended to.
const CommandStream = "api"

// CommandEvent records one mutating call, appended before the call runs (LUCY-API-005). The params
// are bound by digest: a command's own events carry whatever of its input must be kept.
type CommandEvent struct {
	Method       string `json:"method"`
	RequestID    string `json:"request_id"` // the JSON-RPC id, as sent
	Transport    string `json:"transport"`
	UID          int    `json:"uid"`
	PID          int    `json:"pid,omitempty"`
	Device       string `json:"device"`
	ParamsSHA256 string `json:"params_sha256"`
}

// EventType implements eventstore.Payload.
func (CommandEvent) EventType() string { return "api.command" }

// EventVersion implements eventstore.Payload.
func (CommandEvent) EventVersion() int { return 1 }

// Options configures a Server.
type Options struct {
	Store       *eventstore.Store // required; registry: CommandEvent, policy.DecisionRecord, spec.Payloads; projectors: spec.StatusProjector, audit.Projector
	Authorizer  Authorizer        // OwnerOnly for the current user when nil
	Version     string            // lucy's version, reported by hello and status.get
	Log         *slog.Logger      // slog.Default when nil
	Now         func() time.Time  // time.Now when nil
	CallTimeout time.Duration     // DefaultCallTimeout when zero
	OnShutdown  func()            // called by daemon.shutdown once it is recorded; must not block
	Refused     func() int64      // the socket's refused-connection count, for status.get
	// Supervisors reports each opted-in org's model supervisor, for status.get; none when nil.
	Supervisors func(ctx context.Context) ([]api.SupervisorUsage, error)
	// PolicyFacts gathers the facts policy.evaluate decides on, from the daemon's trusted sources.
	// Nil means no facts are known, so every privileged action is denied or escalated.
	PolicyFacts func(ctx context.Context, req policy.Request) (policy.Facts, error)
	// Runs is the runner protocol's broker, which the runner and runs methods serve. Nil means
	// this daemon serves no runners: those methods answer unavailable. Its store must be Store.
	Runs *runner.Broker
	// Questions is the Tower's view of the Pilots' open questions, which questions.list and
	// questions.answer serve: the daemon's hosted Tower. Nil means no Tower is hosted: the list is
	// empty and an answer is unavailable.
	Questions Questions
	// Approvals takes the owner's approval of a flight's merge: the hosted Tower. Nil means none.
	Approvals Approvals
	// Flights lists the Flights the daemon loaded, with the Tower's state of each, which
	// flights.list serves. Nil means none: the list is empty.
	Flights func() []api.FlightInfo
	// Adopt adopts a pull request lucy did not open as a holder flight, which flights.adopt serves:
	// the hosted Tower. Nil means none: the method answers unavailable.
	Adopt func(ctx context.Context, org, runway string, pr int, class string) (tower.Status, error)
	// Reload loads the config directory again, which config.reload serves. Nil means this daemon
	// reloads nothing: the method answers unavailable.
	Reload func(ctx context.Context) (api.ReloadResult, error)
	// LastReload is the last config reload's outcome when it was not applied, which resources.list
	// carries. Nil, or a zero outcome, means none.
	LastReload func() api.ReloadOutcome
	// NewFlight writes a new Flight resource into the config directory and reloads it, recorded under
	// by, which flights.new serves (docs/tech/flight-new.md). Nil means this daemon writes no config:
	// the method answers unavailable.
	NewFlight func(ctx context.Context, p api.FlightNewParams, by string) (api.FlightNewResult, error)
	// Respec re-specifies a flight in flight from its Flight resource in the config the daemon runs on,
	// recorded under by, which flights.respec serves (issue 290): the hosted Tower. Nil means none:
	// the method answers unavailable.
	Respec func(ctx context.Context, p api.RespecParams, by string) (api.RespecResult, error)
	// Containers is the guarded view of the org containers, which sandbox.request, sandbox.held and
	// sandbox.confirm serve: the daemon's, in front of each org's Sandbox binding. Nil means this
	// daemon has no Sandbox binding open: nothing is held, and a request or a confirmation is
	// unavailable.
	Containers Containers
	// Placements gives the Sandbox provider of an org's container that proves a container run's
	// processes are placed there (D16), which runner.placed verifies with: its placement keys and
	// the org's container as it runs now. Nil, or nil for an org, means none: runner.placed answers
	// unavailable, and no run placed in a container gets a capability.
	Placements func(org string) (PlacementSource, error)
	// Gateways records the org gateways' requests and holds their routes, which the gateway
	// methods serve. Nil means this daemon records none: the routes are empty and recording is
	// unavailable, so a gateway forwards nothing. Its store must be Store.
	Gateways *gateway.StoreRecorder
	// Capabilities issues each leased run its capability token and serves capabilities.list and
	// capability.revoke. Nil means no tokens are issued, so the gateway refuses every request.
	Capabilities *capability.Issuer
	// PushFacts gathers a push decision's facts for a leased run's commit from the daemon's own
	// records and the run's worktree slot, and the branch to push to (LUCY-VAL-005); nil means
	// push.request refuses every push.
	PushFacts func(ctx context.Context, ri runner.RunInfo, commit string) (PushTarget, policy.Facts, error)
	// Reviews runs and reads the daemon's reviews of runs' commits; nil means review.request refuses
	// every review.
	Reviews Reviews
	// Proofs signs the proof of each cleared push (LUCY-VAL-007): a push is cleared on the run only
	// once its proof is signed and recorded. Nil clears no push.
	Proofs Proofs
	// Checks gives each Runway's lucy check stages; nil means no Runway has any.
	Checks func(org, runway string) (check.Config, bool)
	// Shadow records shadow mode's imports; nil means shadow.import refuses every task.
	Shadow *shadow.Recorder
	// Bench records the validation benchmark's imports (LUCY-VAL-008); nil refuses every case.
	Bench *bench.Recorder
	// BenchRun replays the benchmark's cases; nil refuses bench.run.
	BenchRun BenchRunner
	// Worktrees reserves each run a slot of its project's repository when the run is
	// leased, reports how its preparation stands on each heartbeat, gives it back when the run
	// finishes, and serves worktree.list and worktree.discard (LUCY-RUN-007). Nil means runs get no
	// checkout and the pool has no slots.
	Worktrees Worktrees
	// Remote reports the remote transport for status.get; nil, or a nil result, when it is off.
	Remote func() *api.RemoteInfo
	// Backups takes, lists and copies the database backups (LUCY-OPS-003); nil keeps none.
	Backups Backups
	// Audit exports the audit chain off the machine (audit.export); nil answers unavailable.
	Audit AuditExporter
	// Takeovers is where takeover.take reads a class's evidence (D17); nil answers unavailable.
	// takeover.list reads Store, which must register takeover.Payloads and its Projector.
	Takeovers *takeover.Sources
	// Handback closes a class and returns its recorded hand-off table.
	Handback func(ctx context.Context, org, class, actor string) (api.HandbackResult, error)
}

// Worktrees places runs in the worktree pool: a *worktree.Source.
type Worktrees interface {
	// Acquire reserves run its slot, prepared in the background; ok is false when the project
	// names no repository. With head set, a validation run's slot is at that pull request's head.
	Acquire(ctx context.Context, org, project, run, base, head string, pr int, refresh bool) (l worktree.Lease, ok bool, err error)
	// State is how the run's slot stands: worktree.Prep*, with why when failed; empty when none.
	State(ctx context.Context, org, project, run string) (state, reason string, err error)
	// Release gives the run's slot back, in the background, if its work landed, else quarantines it.
	Release(ctx context.Context, org, project, run string) error
	// List returns every slot, of org only when it is not empty.
	List(ctx context.Context, org string) ([]worktree.SlotInfo, error)
	// Discard discards a quarantined or broken slot, for by.
	Discard(ctx context.Context, org, repo string, slot int, by string) (worktree.SlotInfo, error)
}

// Server is the API's HTTP handler.
type Server struct {
	opts     Options
	started  time.Time
	handlers map[string]handler
	limits   remoteLimits
	webKey   [32]byte // keys the page's CSRF tokens; made at start
}

type handler struct {
	params reflect.Type
	call   func(ctx context.Context, params any) (any, error)
}

func bind[P, R any](fn func(context.Context, *P) (R, error)) handler {
	return handler{
		params: reflect.TypeFor[P](),
		call:   func(ctx context.Context, p any) (any, error) { return fn(ctx, p.(*P)) },
	}
}

// New returns a Server. It fails if a method in the API's table has no handler, or a handler's
// params type differs from the table's.
func New(opts Options) (*Server, error) {
	if opts.Store == nil {
		return nil, errors.New("server: Options.Store is required")
	}
	if opts.Authorizer == nil {
		opts.Authorizer = OwnerAndDevices{UID: os.Getuid()}
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = DefaultCallTimeout
	}
	s := &Server{opts: opts, started: opts.Now(), limits: remoteLimits{
		device: remote.NewLimiter(remote.DeviceRate, remote.DeviceBurst, opts.Now),
		fails:  remote.NewLimiter(remote.FailRate, remote.FailBurst, opts.Now)}}
	if _, err := rand.Read(s.webKey[:]); err != nil {
		return nil, err
	}
	s.handlers = s.bindAll()
	for _, m := range api.Methods() {
		h, ok := s.handlers[m.Name]
		if !ok {
			return nil, errors.New("server: no handler for " + m.Name)
		}
		if h.params != m.Params {
			return nil, errors.New("server: handler params for " + m.Name + " differ from the API table")
		}
	}
	if len(s.handlers) != len(api.Methods()) {
		return nil, errors.New("server: a handler is bound to a method the API table does not declare")
	}
	return s, nil
}

// HTTPServer returns an http.Server for this handler with lucy's timeouts and size limits. Serve it
// on a PeerListener so each connection carries its caller.
func (s *Server) HTTPServer() *http.Server {
	return &http.Server{
		Handler:           s,
		ReadHeaderTimeout: ReadHeaderTimeout,
		ReadTimeout:       ReadTimeout,
		WriteTimeout:      WriteTimeout,
		IdleTimeout:       IdleTimeout,
		MaxHeaderBytes:    MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(s.opts.Log.Handler(), slog.LevelWarn),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if cc, ok := c.(*callerConn); ok {
				return api.WithCaller(ctx, cc.caller)
			}
			return ctx // no caller: every call is refused
		},
	}
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	nullID := json.RawMessage("null")
	if caller, ok := api.CallerFrom(r.Context()); ok && caller.Transport == "https" {
		switch {
		case r.URL.Path == api.PairPath:
			s.pairDevice(w, r)
			return
		case webPath(r.URL.Path):
			s.serveWeb(w, r)
			return
		}
	}
	if r.URL.Path != api.Path {
		s.write(w, http.StatusNotFound, api.NewErrorResponse(nullID, api.NewError(api.CodeMethodNotFound, "POST requests to "+api.Path)))
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		s.write(w, http.StatusMethodNotAllowed, api.NewErrorResponse(nullID, api.NewError(api.CodeInvalidRequest, "use POST")))
		return
	}
	// A remote request names its device before any of its body is read (LUCY-VIEW-006).
	ctx := r.Context()
	if caller, ok := api.CallerFrom(ctx); ok && caller.Transport == "https" {
		if ctx, ok = s.authenticate(w, r, caller); !ok {
			return
		}
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		s.write(w, http.StatusUnsupportedMediaType, api.NewErrorResponse(nullID, api.NewError(api.CodeInvalidRequest, "Content-Type must be application/json")))
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, api.MaxRequestBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.write(w, http.StatusRequestEntityTooLarge, api.NewErrorResponse(nullID, api.NewError(api.CodeTooLarge, "requests are limited to 64 KiB")))
			return
		}
		s.write(w, http.StatusBadRequest, api.NewErrorResponse(nullID, api.NewError(api.CodeParseError, "the body could not be read")))
		return
	}
	id, req, derr := api.DecodeRequest(body)
	if derr != nil {
		s.write(w, http.StatusOK, api.NewErrorResponse(id, derr))
		return
	}
	if req.Method == api.MethodBackupTake || req.Method == api.MethodBackupCopy || req.Method == api.MethodAuditExport {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(api.BackupTimeout + WriteTimeout))
	}
	if req.Method == api.MethodAudit {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(api.AuditVerifyTimeout + WriteTimeout))
	}
	s.write(w, http.StatusOK, s.dispatch(ctx, req))
}

// dispatch runs one decoded request: authorize, decode params, record if mutating, call.
func (s *Server) dispatch(ctx context.Context, req *api.Request) *api.Response {
	fail := func(e *api.Error) *api.Response { return api.NewErrorResponse(req.ID, e) }
	caller, ok := api.CallerFrom(ctx)
	if !ok {
		return fail(api.NewError(api.CodeForbidden, "the connection carries no caller identity"))
	}
	m, ok := api.Lookup(req.Method)
	if !ok {
		return fail(api.FieldError(api.CodeMethodNotFound, "method", "call rpc.discover for the method list"))
	}
	if e := s.opts.Authorizer.Authorize(ctx, caller, m); e != nil {
		s.opts.Log.Warn("api call refused", "method", m.Name, "actor", caller.Actor(), "pid", caller.PID)
		return fail(e)
	}
	caller.Scopes = s.opts.Authorizer.Scopes(ctx, caller)
	ctx = api.WithCaller(ctx, caller)
	params := m.NewParams()
	if e := api.DecodeParams(req.Params, params); e != nil {
		return fail(e)
	}
	timeout := s.opts.CallTimeout
	if m.Name == api.MethodAudit {
		timeout = api.AuditVerifyTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if m.Mutating && !s.repeatedPoll(ctx, m.Name, params) {
		if err := s.record(ctx, caller, m, req); err != nil {
			return fail(s.internal(m, err))
		}
	}
	result, err := s.call(ctx, m, params)
	if err != nil {
		var ae *api.Error
		switch {
		case errors.As(err, &ae):
			return fail(ae)
		case errors.Is(err, context.DeadlineExceeded):
			return fail(api.NewError(api.CodeTimeout, "the call took longer than its deadline"))
		}
		return fail(s.internal(m, err))
	}
	resp, err := api.NewResult(req.ID, result)
	if err != nil {
		return fail(s.internal(m, err))
	}
	return resp
}

// call runs a handler, turning a panic into an internal error so one bad call cannot take the
// daemon down.
func (s *Server) call(ctx context.Context, m api.Method, params any) (result any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errors.New("panic in handler")
			s.opts.Log.Error("api handler panicked", "method", m.Name, "panic", r)
		}
	}()
	return s.handlers[m.Name].call(ctx, params)
}

// record appends the api.command event for a mutating call. If it cannot be recorded, the call
// does not run.
func (s *Server) record(ctx context.Context, c api.Caller, m api.Method, req *api.Request) error {
	sum := sha256.Sum256(req.Params)
	ev := CommandEvent{
		Method: m.Name, RequestID: string(req.ID), Transport: c.Transport, UID: c.UID, PID: c.PID,
		Device: c.Device, ParamsSHA256: hex.EncodeToString(sum[:]),
	}
	_, err := s.opts.Store.Append(ctx, CommandStream, eventstore.AnyVersion, c.Actor(), ev)
	return err
}

// internal logs err with a fresh correlation id and returns an error that carries only the id.
func (s *Server) internal(m api.Method, err error) *api.Error {
	var b [8]byte
	_, _ = rand.Read(b[:])
	rid := hex.EncodeToString(b[:])
	s.opts.Log.Error("api call failed", "method", m.Name, "request_id", rid, "err", err)
	e := api.NewError(api.CodeInternal, "the daemon's log has the details under request_id")
	e.Data.RequestID = rid
	return e
}

func (s *Server) write(w http.ResponseWriter, status int, resp *api.Response) {
	data, err := json.Marshal(resp)
	if err != nil {
		s.opts.Log.Error("api response encoding failed", "err", err)
		data = []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32603,"message":"internal error"}}`)
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n'))
}

// AuditExporter writes a signed export of the audit chain to a directory the owner names.
type AuditExporter interface {
	Export(ctx context.Context, org, to, actor string) (audit.Exported, error)
}

// Backups takes, lists and copies the database backups: the daemon's.
type Backups interface {
	Take(ctx context.Context, actor string) (backup.Info, error)
	List() ([]backup.Info, error)
	Dir() string
	Copy(ctx context.Context, to, actor string) (backup.Info, string, error)
}
