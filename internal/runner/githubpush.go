package runner

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/gitpush"
)

// pushGitHub runs Git against a private, short-lived smart HTTP endpoint. Discovery is local:
// Git sees only the approved expected tip, and the only request sent to the gateway is the push.
func (pe *processExecution) pushGitHub(dec PushDecision, ref string) error {
	p := dec.Push
	if pe.pushGateway == "" || p.Capability == "" || !gitpush.Repository(p.Repository) ||
		!gitpush.ValidUpdate(ref, p.OldSHA, dec.Commit) {
		return errors.New("the GitHub push instructions are missing or invalid")
	}
	objects, err := runGit(pe.ctx, pe.work, pe.env, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return err
	}
	if !filepath.IsAbs(objects) {
		return errors.New("the checkout has no absolute Git object directory")
	}
	format := "sha1"
	if len(dec.Commit) == 64 {
		format = "sha256"
	}

	// The push uses its own config, with no repository programs or credentials from the checkout.
	control := filepath.Join(pe.dir, "push.git")
	env := append(check.Scrubbed(pe.env), "HOME="+pe.dir)
	if _, err := runGit(pe.ctx, pe.dir, env, "init", "--quiet", "--bare", "--template=", "--object-format="+format, "--", control); err != nil {
		return err
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close() //nolint:errcheck // server closes it too
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	endpoint := "/" + hex.EncodeToString(nonce[:])
	tr := gatewayTransport(pe.pushGateway)
	defer tr.CloseIdleConnections()
	up := &url.URL{Scheme: "http", Host: "gateway", Path: "/" + p.Route + gitpush.Path(p.Repository)}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == endpoint+"/info/refs" && r.URL.RawQuery == "service="+gitpush.Service:
			w.Header().Set("Content-Type", "application/x-git-receive-pack-advertisement")
			advertisedRef := ref
			if gitpush.NullID(p.OldSHA) {
				advertisedRef = "capabilities^{}"
			}
			service := "# service=" + gitpush.Service + "\n"
			advert := p.OldSHA + " " + advertisedRef + "\x00report-status side-band-64k ofs-delta object-format=" + format + "\n"
			_, _ = fmt.Fprintf(w, "%04x%s0000%04x%s0000", len(service)+4, service, len(advert)+4, advert)
		case r.Method == http.MethodPost && r.URL.EscapedPath() == endpoint+"/"+gitpush.Service &&
			r.URL.RawQuery == "" && r.Header.Get("Content-Type") == gitpush.RequestType:
			body := bufio.NewReader(r.Body)
			// Git probes for authentication with a lone flush before streaming a large pack.
			if data, err := body.Peek(5); err == io.EOF && string(data) == "0000" {
				w.Header().Set("Content-Type", gitpush.ResultType)
				return
			}
			req := r.Clone(r.Context())
			req.URL, req.Host, req.RequestURI = up, up.Host, ""
			req.Body = struct {
				io.Reader
				io.Closer
			}{body, r.Body}
			req.Header = http.Header{"Content-Type": {gitpush.RequestType}, capabilityHeader: {p.Capability}}
			req.Trailer = nil
			resp, err := tr.RoundTrip(req)
			if err != nil {
				http.Error(w, "the org's gateway is not reachable", http.StatusBadGateway)
				return
			}
			defer resp.Body.Close() //nolint:errcheck // read below
			w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
			w.WriteHeader(resp.StatusCode)
			_, _ = io.Copy(w, resp.Body)
		default:
			http.NotFound(w, r)
		}
	})
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	defer srv.Close() //nolint:errcheck // cancels requests when Git exits
	go func() { _ = srv.Serve(ln) }()

	_, err = runGitWithEnv(pe.ctx, pe.dir, env, []string{"GIT_OBJECT_DIRECTORY=" + objects, "GIT_ALLOW_PROTOCOL=http"},
		"--git-dir="+control, "-c", "http.proxy=", "-c", "http.followRedirects=false", "-c", "credential.helper=",
		"push", "--quiet", "--no-verify", "--no-signed", "--recurse-submodules=no", "--",
		"http://"+ln.Addr().String()+endpoint, dec.Commit+":"+ref)
	if err != nil {
		return errors.New(strings.ReplaceAll(err.Error(), endpoint, "/push"))
	}
	return nil
}
