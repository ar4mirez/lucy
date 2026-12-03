package server

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/remote"
)

// The oracle is LUCY-VIEW-006 and LUCY-SEC-006 as decided: the same API over TLS on loopback or
// tailnet; every call names a paired device by its credential, checked before anything else; a
// device holds only its recorded scopes, never admin; a revoked device's credential stops working
// at once; failed authentications from an address and each device's calls are rate limited; and a
// device pins the certificate's fingerprint.

type remoteFixture struct {
	*fixture
	url         string
	fingerprint string
}

func startRemote(t *testing.T, now func() time.Time, configure ...func(*Options)) *remoteFixture {
	t.Helper()
	dir := filepath.Join(shortTempDir(t), "remote")
	cert, err := remote.LoadOrCreate(dir, []netip.Addr{netip.MustParseAddr("127.0.0.1")}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	info := &api.RemoteInfo{Listen: []string{ln.Addr().String()}, Fingerprint: cert.Fingerprint, NotAfter: cert.NotAfter}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		if now != nil {
			o.Now = now
		}
		o.Remote = func() *api.RemoteInfo { return info }
		for _, set := range configure {
			set(o)
		}
	})
	rl := NewRemoteListener(ln, cert.TLS, 8)
	hs := f.srv.HTTPServer()
	go hs.Serve(rl) //nolint:errcheck // returns ErrServerClosed at cleanup
	t.Cleanup(func() { _ = hs.Close() })
	return &remoteFixture{fixture: f, url: "https://" + ln.Addr().String() + api.Path, fingerprint: cert.Fingerprint}
}

// pinned is an HTTPS client that trusts exactly the certificate whose fingerprint it was given.
func pinned(fingerprint string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, // #nosec G402 -- the test pins the certificate's fingerprint below, as a device does
		MinVersion:         tls.VersionTLS13,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 || remote.Fingerprint(raw[0]) != fingerprint {
				return errors.New("the certificate is not the pinned one")
			}
			return nil
		}}}}
}

func (r *remoteFixture) call(t *testing.T, cred, method, params string) (int, api.Response) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, r.url, bytes.NewReader(rpc(method, params)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if cred != "" {
		req.Header.Set("Authorization", "Bearer "+cred)
	}
	hc := pinned(r.fingerprint)
	defer hc.CloseIdleConnections()
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var out api.Response
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("not JSON-RPC: %q", data)
	}
	return resp.StatusCode, out
}

func TestRemoteCallsNeedAPairedDevice(t *testing.T) {
	r := startRemote(t, nil)
	// No credential, or one no device holds: refused before anything runs.
	for _, cred := range []string{"", "lucy_dev_nope", "not-a-credential"} {
		if code, resp := r.call(t, cred, api.MethodStatus, ""); code != http.StatusUnauthorized || resp.Error == nil || resp.Error.Code != api.CodeForbidden {
			t.Fatalf("%q: %d %+v", cred, code, resp.Error)
		}
	}
	id, cred, err := remote.Register(ctx, r.store, "local/uid/1000", "phone", []api.Scope{api.ScopeRead, api.ScopeDecide})
	if err != nil {
		t.Fatal(err)
	}
	if code, resp := r.call(t, cred, api.MethodStatus, ""); code != http.StatusOK || resp.Error != nil {
		t.Fatalf("status.get from a paired device: %d %+v", code, resp.Error)
	}
	// A device never holds admin: it cannot list or revoke devices, or do anything outside its scopes.
	for _, m := range []string{api.MethodDevices, api.MethodShutdown, api.MethodReload} {
		if _, resp := r.call(t, cred, m, ""); resp.Error == nil || resp.Error.Code != api.CodeForbidden {
			t.Fatalf("%s from a device: %+v", m, resp.Error)
		}
	}
	// A device's mutating call is recorded as the device's, on the https transport.
	r.call(t, cred, api.MethodAnswer, `{"flight":"f1","answer":"yes"}`)
	evs, err := r.store.ReadStream(ctx, CommandStream, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var rec *CommandEvent
	for _, e := range evs {
		c, err := eventstore.DecodeAs[CommandEvent](r.store.Registry(), e)
		if err == nil && c.Method == api.MethodAnswer {
			rec = &c
			if e.Actor != "https/device/"+id {
				t.Fatalf("recorded as %q", e.Actor)
			}
		}
	}
	if rec == nil || rec.Transport != "https" || rec.Device != id {
		t.Fatalf("the device's answer was not recorded as the device's: %+v", rec)
	}
	// Revoked, the device's credential stops working at once.
	if _, err := remote.Revoke(ctx, r.store, "local/uid/1000", id); err != nil {
		t.Fatal(err)
	}
	if code, _ := r.call(t, cred, api.MethodStatus, ""); code != http.StatusUnauthorized {
		t.Fatalf("a revoked device: %d", code)
	}
	// The owner lists and revokes devices over the socket, never a device.
	var list api.DeviceList
	if err := r.client.Call(ctx, api.MethodDevices, api.NoParams{}, &list); err != nil || len(list.Devices) != 1 || !list.Devices[0].Revoked {
		t.Fatalf("devices.list %+v %v", list, err)
	}
	// A client that pins another fingerprint refuses the daemon's certificate.
	other := pinned("sha256:" + strings.Repeat("0", 64))
	defer other.CloseIdleConnections()
	if _, err := other.Post(r.url, "application/json", bytes.NewReader(rpc(api.MethodStatus, ""))); err == nil {
		t.Fatal("a client pinning another fingerprint connected")
	}
}

func TestRemoteRateLimits(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r := startRemote(t, func() time.Time { return at }) // the clock stands still: no bucket refills
	_, cred, err := remote.Register(ctx, r.store, "local/uid/1000", "phone", []api.Scope{api.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	for i := range remote.DeviceBurst {
		if code, _ := r.call(t, cred, api.MethodStatus, ""); code != http.StatusOK {
			t.Fatalf("call %d: %d", i, code)
		}
	}
	if code, resp := r.call(t, cred, api.MethodStatus, ""); code != http.StatusTooManyRequests || resp.Error.Code != api.CodeRateLimited {
		t.Fatalf("past the device's burst: %d %+v", code, resp.Error)
	}
	// Failed authentications from an address: after FailBurst, even a good credential is refused
	// from it until the address earns a try back.
	_, cred2, err := remote.Register(ctx, r.store, "local/uid/1000", "laptop", []api.Scope{api.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	for range remote.FailBurst {
		if code, _ := r.call(t, "lucy_dev_guess", api.MethodStatus, ""); code != http.StatusUnauthorized {
			t.Fatalf("a guess: %d", code)
		}
	}
	if code, resp := r.call(t, cred2, api.MethodStatus, ""); code != http.StatusTooManyRequests || resp.Error.Code != api.CodeRateLimited {
		t.Fatalf("after %d failures: %d %+v", remote.FailBurst, code, resp.Error)
	}
	at = at.Add(time.Minute)
	if code, _ := r.call(t, cred2, api.MethodStatus, ""); code != http.StatusOK {
		t.Fatalf("a minute later: %d", code)
	}
}

// Pairing end to end: the owner offers a code over the socket; the device pins the fingerprint,
// pairs over TLS with the code, and then calls as itself; revoked, it is refused at once.
func TestPairingOverTheRemoteTransport(t *testing.T) {
	r := startRemote(t, nil)
	var offer api.PairOffer
	if err := r.client.Call(ctx, api.MethodPairOffer, api.PairOfferParams{Name: " phone "}, &offer); err != nil {
		t.Fatal(err)
	}
	if offer.Name != "phone" || offer.Fingerprint != r.fingerprint || len(offer.Listen) != 1 || len(offer.Code) != 11 || offer.Code[5] != '-' {
		t.Fatalf("offer %+v", offer)
	}
	base := strings.TrimSuffix(r.url, api.Path)
	// A device that pinned another fingerprint never sends the code: nothing is tried or spent.
	if _, err := client.Pair(ctx, base, "sha256:"+strings.Repeat("1", 64), offer.Code); err == nil {
		t.Fatal("paired with a daemon whose certificate is not the pinned one")
	}
	p, err := client.Pair(ctx, base, offer.Fingerprint, offer.Code)
	if err != nil || p.Name != "phone" || !strings.HasPrefix(p.Credential, remote.CredentialPrefix) {
		t.Fatalf("pair %+v %v", p, err)
	}
	evs, err := r.store.ReadStream(ctx, remote.Stream, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Type == (remote.PairFailed{}).EventType() {
			t.Fatal("the mispinned attempt was counted as a wrong code: it should never have sent one")
		}
		if strings.Contains(string(e.Payload), p.Credential) {
			t.Fatal("the credential was recorded")
		}
	}
	// The same code does not pair twice.
	if _, err := client.Pair(ctx, base, offer.Fingerprint, offer.Code); err == nil {
		t.Fatal("a code paired twice")
	}
	dev := client.NewRemote(base, offer.Fingerprint, p.Credential, "test", "0")
	defer dev.Close()
	if _, err := dev.Status(ctx); err != nil {
		t.Fatalf("status.get as the paired device: %v", err)
	}
	if err := dev.Call(ctx, api.MethodPairOffer, api.PairOfferParams{Name: "another"}, &api.PairOffer{}); err == nil {
		t.Fatal("a device offered a pairing code")
	}
	var list api.DeviceList
	if err := r.client.Call(ctx, api.MethodDevices, api.NoParams{}, &list); err != nil || len(list.Devices) != 1 {
		t.Fatalf("devices %+v %v", list, err)
	}
	if d := list.Devices[0]; d.Name != "phone" || d.PairedAt.IsZero() || d.LastUsed.IsZero() || d.Revoked {
		t.Fatalf("the device as listed %+v", d)
	}
	// Revoked over the socket, its next call is refused.
	if err := r.client.Call(ctx, api.MethodDevRevoke, api.DeviceRevokeParams{ID: p.DeviceID}, &api.DeviceRevokeResult{}); err != nil {
		t.Fatal(err)
	}
	if _, err := dev.Status(ctx); err == nil {
		t.Fatal("a revoked device still calls")
	}
	// Pairing is served on the remote transport only.
	if code, _, _ := r.raw(t, http.MethodPost, api.PairPath, "application/json", []byte(`{"code":"x"}`)); code != http.StatusNotFound {
		t.Fatalf("pairing over the socket: %d", code)
	}
}

// Every refusal of a code looks the same: no offer, a wrong code and an expired one get the same
// status and the same bytes, so a refusal says nothing about why.
func TestPairingRefusalsOfACodeLookTheSame(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r := startRemote(t, func() time.Time { return at })
	pair := func(code string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(r.url, api.Path)+api.PairPath,
			strings.NewReader(`{"code":"`+code+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		hc := pinned(r.fingerprint)
		defer hc.CloseIdleConnections()
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, data
	}
	noOfferStatus, noOffer := pair("ABCDE-FGHIJ")
	var offer api.PairOffer
	if err := r.client.Call(ctx, api.MethodPairOffer, api.PairOfferParams{Name: "phone"}, &offer); err != nil {
		t.Fatal(err)
	}
	wrong := "AAAAA-AAAAA"
	if offer.Code == wrong {
		wrong = "BBBBB-BBBBB"
	}
	wrongStatus, wrongBody := pair(wrong)
	at = at.Add(remote.OfferTTL)
	expiredStatus, expired := pair(offer.Code)
	if noOfferStatus != http.StatusForbidden || wrongStatus != noOfferStatus || expiredStatus != noOfferStatus {
		t.Fatalf("statuses: no offer %d, wrong %d, expired %d", noOfferStatus, wrongStatus, expiredStatus)
	}
	if !bytes.Equal(noOffer, wrongBody) || !bytes.Equal(noOffer, expired) {
		t.Fatalf("refusals differ:\nno offer %s\nwrong    %s\nexpired  %s", noOffer, wrongBody, expired)
	}
}
