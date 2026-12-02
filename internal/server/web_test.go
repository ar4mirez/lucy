package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/remote"
	"github.com/ar4mirez/lucy/internal/web"
)

// The oracle is LUCY-VIEW-005, LUCY-VIEW-007 and the pairing decision: the page is served on the
// remote transport only, under a CSP with no inline script and no third-party asset, shows the
// certificate's fingerprint before a code is entered, keeps the device credential in an HttpOnly,
// Secure, SameSite=Strict cookie it never reads, and every call it makes needs its CSRF token and
// its own origin.

func (r *remoteFixture) web(t *testing.T, method, path string, body []byte, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	base := strings.TrimSuffix(r.url, api.Path)
	req, err := http.NewRequest(method, base+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	hc := pinned(r.fingerprint)
	defer hc.CloseIdleConnections()
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp, data
}

func TestThePageIsServedStrictly(t *testing.T) {
	r := startRemote(t, nil)
	resp, page := r.web(t, http.MethodGet, "/", nil, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Security-Policy") != web.CSP ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("X-Frame-Options") != "DENY" ||
		!strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("GET /: %d %v", resp.StatusCode, resp.Header)
	}
	// The CSP allows only lucy's own script and style, and nothing inline.
	for _, want := range []string{"default-src 'none'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(web.CSP, want) {
			t.Errorf("CSP lacks %q", want)
		}
	}
	if strings.Contains(web.CSP, "unsafe-inline") || strings.Contains(web.CSP, "unsafe-eval") || strings.Contains(web.CSP, "http") {
		t.Errorf("CSP allows too much: %s", web.CSP)
	}
	// The served page: every script is an external file of lucy's, with no inline code or handler.
	html := string(page)
	for _, m := range regexp.MustCompile(`(?is)<script([^>]*)>(.*?)</script>`).FindAllStringSubmatch(html, -1) {
		if !strings.Contains(m[1], `src="/app.js"`) || strings.TrimSpace(m[2]) != "" {
			t.Errorf("an inline or foreign script: %q", m[0])
		}
	}
	if regexp.MustCompile(`(?i)\son[a-z]+\s*=`).MatchString(html) || regexp.MustCompile(`(?i)(src|href)="https?:`).MatchString(html) {
		t.Error("an inline handler or a third-party asset")
	}
	if !strings.Contains(html, r.fingerprint) {
		t.Fatal("the page does not show the certificate's fingerprint")
	}
	if resp, _ := r.web(t, http.MethodGet, "/app.js", nil, nil); resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/javascript") ||
		resp.Header.Get("Content-Security-Policy") != web.CSP {
		t.Fatalf("app.js: %d %v", resp.StatusCode, resp.Header)
	}
	// Over the socket there is no page.
	if code, _, _ := r.raw(t, http.MethodGet, "/", "", nil); code != http.StatusNotFound {
		t.Fatalf("the page over the socket: %d", code)
	}
}

func TestBrowserPairingAndCalls(t *testing.T) {
	r := startRemote(t, nil)
	base := strings.TrimSuffix(r.url, api.Path)
	origin := map[string]string{"Origin": base, "Content-Type": "application/json"}
	var offer api.PairOffer
	if err := r.client.Call(ctx, api.MethodPairOffer, api.PairOfferParams{Name: "phone"}, &offer); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"code": offer.Code})
	// Not from the page itself: refused before the code is looked at, so the offer still stands.
	if resp, _ := r.web(t, http.MethodPost, "/web/v1/pair", body, map[string]string{"Origin": "https://evil.example", "Content-Type": "application/json"}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("pairing from another origin: %d", resp.StatusCode)
	}
	resp, data := r.web(t, http.MethodPost, "/web/v1/pair", body, origin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pairing from the page: %d %s", resp.StatusCode, data)
	}
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == DeviceCookie {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" || cookie.MaxAge <= 0 {
		t.Fatalf("the device cookie %+v", cookie)
	}
	if strings.Contains(string(data), cookie.Value) || strings.Contains(string(data), "lucy_dev_") {
		t.Fatal("the credential reached the page's script")
	}
	jar := map[string]string{"Cookie": DeviceCookie + "=" + cookie.Value}
	resp, data = r.web(t, http.MethodGet, "/web/v1/session", nil, jar)
	var sess struct {
		Name string `json:"name"`
		CSRF string `json:"csrf"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(data, &sess) != nil || sess.Name != "phone" || len(sess.CSRF) != 64 {
		t.Fatalf("session: %d %s", resp.StatusCode, data)
	}
	call := func(hdr map[string]string) int {
		h := map[string]string{"Content-Type": "application/json"}
		for k, v := range hdr {
			h[k] = v
		}
		resp, _ := r.web(t, http.MethodPost, api.Path, rpc(api.MethodStatus, ""), h)
		return resp.StatusCode
	}
	if c := call(map[string]string{"Cookie": jar["Cookie"], "Origin": base}); c != http.StatusForbidden {
		t.Fatalf("the cookie without a CSRF token: %d", c)
	}
	if c := call(map[string]string{"Cookie": jar["Cookie"], CSRFHeader: sess.CSRF, "Origin": "https://evil.example"}); c != http.StatusForbidden {
		t.Fatalf("another origin with the token: %d", c)
	}
	if c := call(map[string]string{"Cookie": jar["Cookie"], CSRFHeader: strings.Repeat("0", 64), "Origin": base}); c != http.StatusForbidden {
		t.Fatalf("a wrong token: %d", c)
	}
	if c := call(map[string]string{"Cookie": jar["Cookie"], CSRFHeader: sess.CSRF, "Origin": base}); c != http.StatusOK {
		t.Fatalf("the page's call: %d", c)
	}
	// Forgetting clears the cookie; it does not revoke the device.
	resp, _ = r.web(t, http.MethodPost, "/web/v1/forget", nil, map[string]string{"Cookie": jar["Cookie"], CSRFHeader: sess.CSRF, "Origin": base})
	cleared := false
	for _, c := range resp.Cookies() {
		cleared = cleared || (c.Name == DeviceCookie && c.MaxAge < 0)
	}
	if resp.StatusCode != http.StatusNoContent || !cleared {
		t.Fatalf("forget: %d %v", resp.StatusCode, resp.Cookies())
	}
	// Revoked over the socket, the browser's session ends at once.
	var list api.DeviceList
	if err := r.client.Call(ctx, api.MethodDevices, api.NoParams{}, &list); err != nil || len(list.Devices) != 1 {
		t.Fatalf("devices %v %v", list, err)
	}
	if err := r.client.Call(ctx, api.MethodDevRevoke, api.DeviceRevokeParams{ID: list.Devices[0].ID}, &api.DeviceRevokeResult{}); err != nil {
		t.Fatal(err)
	}
	if resp, _ := r.web(t, http.MethodGet, "/web/v1/session", nil, jar); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a revoked browser's session: %d", resp.StatusCode)
	}
}

// A store error while reading the cookie is the daemon's trouble, not the browser's: the answer is
// try again, the cookie stays, and no failure token is spent.
func TestBrowserSessionKeepsItsCookieOnAStoreError(t *testing.T) {
	r := startRemote(t, nil)
	base := strings.TrimSuffix(r.url, api.Path)
	var offer api.PairOffer
	if err := r.client.Call(ctx, api.MethodPairOffer, api.PairOfferParams{Name: "phone"}, &offer); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"code": offer.Code})
	resp, data := r.web(t, http.MethodPost, "/web/v1/pair", body, map[string]string{"Origin": base, "Content-Type": "application/json"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pairing: %d %s", resp.StatusCode, data)
	}
	var jar map[string]string
	for _, c := range resp.Cookies() {
		if c.Name == DeviceCookie {
			jar = map[string]string{"Cookie": DeviceCookie + "=" + c.Value}
		}
	}
	if jar == nil {
		t.Fatal("no device cookie")
	}
	r.store.Close()
	// More tries than an address's failure tokens: were any spent, the last would be refused unread.
	for i := 0; i <= remote.FailBurst; i++ {
		for _, path := range []string{"/web/v1/session", "/web/v1/forget"} {
			method, hdr := http.MethodGet, jar
			if path == "/web/v1/forget" {
				method, hdr = http.MethodPost, map[string]string{"Cookie": jar["Cookie"], "Origin": base}
			}
			resp, _ := r.web(t, method, path, nil, hdr)
			if resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("%s on a store error, try %d: %d", path, i, resp.StatusCode)
			}
			for _, c := range resp.Cookies() {
				if c.Name == DeviceCookie {
					t.Fatalf("%s cleared the cookie on a store error", path)
				}
			}
		}
	}
}
