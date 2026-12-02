package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/remote"
	"github.com/ar4mirez/lucy/internal/web"
)

// The phone-first page (LUCY-VIEW-005, LUCY-VIEW-007), served on the remote transport only.
const (
	// DeviceCookie holds a browser's device credential: HttpOnly, so the page's script never reads
	// it; Secure; SameSite=Strict, so no other site's request carries it.
	DeviceCookie = "lucy_device"
	// CSRFHeader carries the page's CSRF token on every call it makes with the cookie.
	CSRFHeader = "X-Lucy-CSRF"
	// deviceCookieAge is how long a browser stays paired; revoking the device ends it at once.
	deviceCookieAge = 30 * 24 * time.Hour
)

// webPath reports whether path is one of the page's own routes.
func webPath(path string) bool {
	switch path {
	case "/", "/app.js", "/app.css", "/web/v1/session", "/web/v1/pair", "/web/v1/forget":
		return true
	}
	return false
}

// securityHeaders are on every web response.
func securityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", web.CSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

// csrfToken is the page's CSRF token for a device: an HMAC, under a key the daemon makes at start,
// of the device's id. A page that has not read its session cannot know it.
func (s *Server) csrfToken(device string) string {
	m := hmac.New(sha256.New, s.webKey[:])
	m.Write([]byte(device))
	return hex.EncodeToString(m.Sum(nil))
}

// sameOrigin reports whether a request came from this page: its Origin, which browsers send on
// every POST, is this server's own https origin.
func sameOrigin(r *http.Request) bool {
	return r.Header.Get("Origin") == "https://"+r.Host
}

// serveWeb answers the page's routes.
func (s *Server) serveWeb(w http.ResponseWriter, r *http.Request) {
	securityHeaders(w)
	switch r.URL.Path {
	case "/":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "use GET", http.StatusMethodNotAllowed)
			return
		}
		fp := ""
		if s.opts.Remote != nil {
			if info := s.opts.Remote(); info != nil {
				fp = info.Fingerprint
			}
		}
		var b bytes.Buffer
		if err := web.Page(&b, fp); err != nil {
			http.Error(w, "the page could not be made", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(b.Bytes()) // a failed write is the browser gone
	case "/app.js":
		serveAsset(w, r, "app.js")
	case "/app.css":
		serveAsset(w, r, "app.css")
	case "/web/v1/session":
		s.webSession(w, r)
	case "/web/v1/pair":
		s.webPair(w, r)
	case "/web/v1/forget":
		s.webForget(w, r)
	}
}

// serveAsset writes one of the page's embedded assets. The name is a constant at each call, never
// taken from the request.
func serveAsset(w http.ResponseWriter, r *http.Request, name string) {
	body, ct, ok := web.Asset(name)
	if !ok || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(body) // a failed write is the browser gone
}

// webSession tells the page who it is, with its CSRF token, when its cookie names a paired device.
func (s *Server) webSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	d, ok, err := s.cookieDevice(w, r)
	if err != nil {
		s.write(w, http.StatusServiceUnavailable, api.NewErrorResponse([]byte("null"), api.NewError(api.CodeUnavailable, "try again")))
		return
	}
	if !ok {
		s.write(w, http.StatusUnauthorized, api.NewErrorResponse([]byte("null"), api.NewError(api.CodeForbidden, "pair this browser first")))
		return
	}
	resp, err := api.NewResult([]byte("null"), map[string]any{"device_id": d.ID, "name": d.Name, "scopes": d.Scopes, "csrf": s.csrfToken(d.ID)})
	if err != nil {
		http.Error(w, "try again", http.StatusInternalServerError)
		return
	}
	// The page reads the result object itself, not a JSON-RPC envelope.
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(resp.Result) // a failed write is the browser gone
}

// cookieDevice returns the device a request's cookie names, when it is paired and not revoked. A
// cookie that names none spends one of its address's failure tokens and is cleared. A store error
// is returned as is, and the cookie, the browser's only copy of its credential, is kept.
func (s *Server) cookieDevice(w http.ResponseWriter, r *http.Request) (remote.Device, bool, error) {
	c, err := r.Cookie(DeviceCookie)
	if err != nil {
		return remote.Device{}, false, nil
	}
	addr := remoteAddr(r)
	if s.limits.fails.Blocked(addr) {
		return remote.Device{}, false, nil
	}
	d, ok, err := remote.Lookup(r.Context(), s.opts.Store, c.Value)
	if err != nil {
		s.opts.Log.Error("remote: device lookup failed", "err", err)
		return remote.Device{}, false, err
	}
	if !ok {
		s.limits.fails.Allow(addr)
		clearDeviceCookie(w)
		return remote.Device{}, false, nil
	}
	return d, true, nil
}

// webPair pairs this browser: the same code check as /pair/v1, from this page only, and the
// credential goes into the HttpOnly cookie, never into the page.
func (s *Server) webPair(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !sameOrigin(r) {
		s.write(w, http.StatusForbidden, api.NewErrorResponse([]byte("null"), api.NewError(api.CodeForbidden, "pair from lucy's own page")))
		return
	}
	d, cred, ok := s.pairCode(w, r)
	if !ok {
		return
	}
	http.SetCookie(w, &http.Cookie{Name: DeviceCookie, Value: cred, Path: "/", MaxAge: int(deviceCookieAge.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
	resp, err := api.NewResult([]byte("null"), map[string]any{"device_id": d.ID, "name": d.Name, "scopes": d.Scopes})
	if err != nil {
		http.Error(w, "try again", http.StatusInternalServerError)
		return
	}
	s.write(w, http.StatusOK, resp)
}

// webForget clears this browser's cookie. It does not revoke the device: lucy devices revoke does.
func (s *Server) webForget(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost || !sameOrigin(r) {
		s.write(w, http.StatusForbidden, api.NewErrorResponse([]byte("null"), api.NewError(api.CodeForbidden, "forget from lucy's own page")))
		return
	}
	d, ok, err := s.cookieDevice(w, r)
	if err != nil {
		s.write(w, http.StatusServiceUnavailable, api.NewErrorResponse([]byte("null"), api.NewError(api.CodeUnavailable, "try again")))
		return
	}
	if ok && !hmac.Equal([]byte(r.Header.Get(CSRFHeader)), []byte(s.csrfToken(d.ID))) {
		s.write(w, http.StatusForbidden, api.NewErrorResponse([]byte("null"), api.NewError(api.CodeForbidden, "missing or wrong CSRF token")))
		return
	}
	clearDeviceCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func clearDeviceCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: DeviceCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
}

func remoteAddr(r *http.Request) string {
	addr, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return addr
}
