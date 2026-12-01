package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/remote"
)

// RemoteListener is the remote transport's listener (LUCY-VIEW-006): TLS with the daemon's own
// certificate, on an address remote.Binds accepted, at most maxConns connections open. Its
// connections carry the transport "https" and no device yet: each request names its device with a
// credential, which the server checks before anything else.
type RemoteListener struct {
	net.Listener
	slots     chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

// NewRemoteListener wraps ln in TLS 1.3 with cert.
func NewRemoteListener(ln net.Listener, cert tls.Certificate, maxConns int) *RemoteListener {
	if maxConns <= 0 {
		maxConns = DefaultMaxConns
	}
	cfg := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
	return &RemoteListener{Listener: tls.NewListener(ln, cfg), slots: make(chan struct{}, maxConns), done: make(chan struct{})}
}

// Accept returns the next connection, waiting while maxConns are open.
func (l *RemoteListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &callerConn{Conn: c, caller: api.Caller{Transport: "https"}, release: func() { <-l.slots }}, nil
}

// Close closes the listener and wakes an Accept waiting for a free slot. It is safe to call twice.
func (l *RemoteListener) Close() error {
	l.closeOnce.Do(func() {
		close(l.done)
		l.closeErr = l.Listener.Close()
	})
	return l.closeErr
}

// remoteLimits are the remote transport's rate limits (LUCY-SEC-006).
type remoteLimits struct {
	device *remote.Limiter // each device's calls
	fails  *remote.Limiter // each address's failed authentications
}

// authenticate names the device on a remote request from its credential, an "Authorization:
// Bearer lucy_dev_..." header, and gives it its recorded scopes. A request from an address that
// failed too often is refused before its credential is looked at; a device past its rate is
// refused. ok is false when the request was answered here.
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request, caller api.Caller) (context.Context, bool) {
	refuse := func(status int, e *api.Error) (context.Context, bool) {
		s.write(w, status, api.NewErrorResponse([]byte("null"), e))
		return nil, false
	}
	addr, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		addr = r.RemoteAddr
	}
	if s.limits.fails.Blocked(addr) {
		return refuse(http.StatusTooManyRequests, api.NewError(api.CodeRateLimited, "too many failed authentications from this address; wait a minute"))
	}
	cred, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	d, found := remote.Device{}, false
	if ok {
		if d, found, err = remote.Lookup(r.Context(), s.opts.Store, cred); err != nil {
			s.opts.Log.Error("remote: device lookup failed", "err", err)
			return refuse(http.StatusServiceUnavailable, api.NewError(api.CodeUnavailable, "try again"))
		}
	}
	if !found {
		s.limits.fails.Allow(addr)
		s.opts.Log.Warn("remote: a request without a paired device's credential", "addr", addr)
		w.Header().Set("WWW-Authenticate", `Bearer realm="lucy"`)
		return refuse(http.StatusUnauthorized, api.NewError(api.CodeForbidden, "pair this device with lucy first"))
	}
	if !s.limits.device.Allow(d.ID) {
		return refuse(http.StatusTooManyRequests, api.NewError(api.CodeRateLimited, "this device is calling too often; slow down"))
	}
	if err := remote.MarkUsed(r.Context(), s.opts.Store, d, s.opts.Now()); err != nil {
		s.opts.Log.Warn("remote: a device's last use was not recorded", "device", d.ID, "err", err)
	}
	caller.Device, caller.Scopes = d.ID, d.Scopes
	return api.WithCaller(r.Context(), caller), true
}

// pairDevice answers POST /pair/v1 on the remote transport: the one request that needs no
// credential. A device that pinned the certificate's fingerprint sends the owner's one-time code
// and gets its credential, once. Every refusal looks the same to the device and spends one of its
// address's failure tokens; an address out of them is refused before the code is looked at.
func (s *Server) pairDevice(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, e *api.Error) {
		s.write(w, status, api.NewErrorResponse([]byte("null"), e))
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		refuse(http.StatusMethodNotAllowed, api.NewError(api.CodeInvalidRequest, "use POST"))
		return
	}
	addr, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		addr = r.RemoteAddr
	}
	if s.limits.fails.Blocked(addr) {
		refuse(http.StatusTooManyRequests, api.NewError(api.CodeRateLimited, "too many failed attempts from this address; wait a minute"))
		return
	}
	var p struct {
		Code string `json:"code"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil || p.Code == "" || len(p.Code) > 64 {
		s.limits.fails.Allow(addr)
		refuse(http.StatusBadRequest, api.NewError(api.CodeInvalidRequest, `send {"code": "<the code lucy devices pair printed>"}`))
		return
	}
	id, cred, err := remote.Pair(r.Context(), s.opts.Store, "https/pair/"+addr, p.Code, s.opts.Now())
	switch {
	case errors.Is(err, remote.ErrNoOffer), errors.Is(err, remote.ErrWrongCode), errors.Is(err, remote.ErrExpired):
		s.limits.fails.Allow(addr)
		s.opts.Log.Warn("remote: a pairing attempt failed", "addr", addr, "why", err)
		refuse(http.StatusForbidden, api.NewError(api.CodeForbidden, "the code did not pair: ask for a new one with lucy devices pair"))
		return
	case err != nil:
		s.opts.Log.Error("remote: pairing failed", "err", err)
		refuse(http.StatusServiceUnavailable, api.NewError(api.CodeUnavailable, "try again"))
		return
	}
	d, _, err := remote.Lookup(r.Context(), s.opts.Store, cred)
	if err != nil {
		s.opts.Log.Error("remote: the paired device does not read back", "err", err)
	}
	s.opts.Log.Info("remote: a device paired", "device", id, "name", d.Name, "addr", addr)
	w.Header().Set("Cache-Control", "no-store")
	resp, err := api.NewResult([]byte("null"), api.Pairing{DeviceID: id, Credential: cred, Name: d.Name, Scopes: d.Scopes})
	if err != nil {
		refuse(http.StatusInternalServerError, api.NewError(api.CodeInternal, "try again"))
		return
	}
	s.write(w, http.StatusOK, resp)
}

func (s *Server) pairOffer(ctx context.Context, p *api.PairOfferParams) (api.PairOffer, error) {
	var info *api.RemoteInfo
	if s.opts.Remote != nil {
		info = s.opts.Remote()
	}
	if info == nil {
		return api.PairOffer{}, api.NewError(api.CodeUnavailable, "turn the remote transport on first: [remote] listen in config.toml")
	}
	caller, _ := api.CallerFrom(ctx)
	code, expires, err := remote.Offer(ctx, s.opts.Store, caller.Actor(), p.Name, p.Scopes, s.opts.Now())
	if errors.Is(err, remote.ErrInvalid) {
		return api.PairOffer{}, api.FieldError(api.CodeInvalidParams, "scopes", "a device holds only read, decide, steer, attach-view and attach-input, and needs a name")
	}
	if err != nil {
		return api.PairOffer{}, err
	}
	scopes := slices.Clone(p.Scopes)
	if len(scopes) == 0 {
		scopes = slices.Clone(remote.DefaultPairScopes)
	}
	slices.Sort(scopes)
	scopes = slices.Compact(scopes)
	return api.PairOffer{Code: remote.FormatCode(code), Expires: expires, Fingerprint: info.Fingerprint, Listen: info.Listen,
		Name: p.Name, Scopes: scopes}, nil
}

// OwnerAndDevices grants every scope to the local owner (the user the daemon runs as, over the
// socket) and, over the remote transport, a paired device exactly the scopes recorded for it that
// a device may hold (remote.DeviceScopes). Anyone else holds nothing.
type OwnerAndDevices struct {
	UID int
}

// Scopes implements Authorizer.
func (o OwnerAndDevices) Scopes(ctx context.Context, c api.Caller) []api.Scope {
	if c.Transport == "https" && c.Device != "" {
		var out []api.Scope
		for _, sc := range c.Scopes {
			if slices.Contains(remote.DeviceScopes, sc) {
				out = append(out, sc)
			}
		}
		return out
	}
	return OwnerOnly{UID: o.UID}.Scopes(ctx, c)
}

// Authorize implements Authorizer.
func (o OwnerAndDevices) Authorize(ctx context.Context, c api.Caller, m api.Method) *api.Error {
	if slices.Contains(o.Scopes(ctx, c), m.Scope) {
		return nil
	}
	return api.NewError(api.CodeForbidden, "this caller lacks the "+string(m.Scope)+" scope")
}

func (s *Server) devices(ctx context.Context, _ *api.NoParams) (api.DeviceList, error) {
	ds, err := remote.List(ctx, s.opts.Store)
	if err != nil {
		return api.DeviceList{}, err
	}
	out := api.DeviceList{Devices: []api.DeviceInfo{}}
	for _, d := range ds {
		out.Devices = append(out.Devices, api.DeviceInfo{ID: d.ID, Name: d.Name, Scopes: d.Scopes, Revoked: d.Revoked, Paired: d.Paired,
			PairedAt: d.PairedAt.UTC(), LastUsed: d.LastUsed.UTC()})
	}
	return out, nil
}

func (s *Server) devRevoke(ctx context.Context, p *api.DeviceRevokeParams) (api.DeviceRevokeResult, error) {
	caller, _ := api.CallerFrom(ctx)
	already, err := remote.Revoke(ctx, s.opts.Store, caller.Actor(), p.ID)
	if errors.Is(err, remote.ErrNoDevice) {
		return api.DeviceRevokeResult{}, api.FieldError(api.CodeInvalidParams, "id", "no such device; lucy devices ls lists them")
	}
	if err != nil {
		return api.DeviceRevokeResult{}, err
	}
	return api.DeviceRevokeResult{ID: p.ID, Already: already}, nil
}
