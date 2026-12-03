package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"time"
)

// The run's gateway socket (LUCY-CRED-003, LUCY-CRED-005): a Pilot reaches its org's credential
// gateway through a Unix socket the runner opens in the run's scratch directory, and the runner
// adds the run's capability token to every request it forwards. So the runner never puts the token
// in the Pilot's process, environment or files: the Pilot is told only the socket's path, in
// LUCY_RUN_GATEWAY, and whatever capability header it sends is dropped.

// RunGatewaySocket is the socket's name in the run's scratch directory.
const RunGatewaySocket = ".lucy-gateway.sock"

// runSocketSuffix is the most a run's gateway socket adds to the runner's root: "/run-" and
// os.MkdirTemp's random part, at most 10 digits, then "/" and RunGatewaySocket.
const runSocketSuffix = len("/run-") + 10 + len("/"+RunGatewaySocket)

// maxSocketPath is the longest Unix socket path the kernel takes: sun_path less its NUL.
func maxSocketPath() int {
	if runtime.GOOS == "linux" {
		return 107
	}
	return 103
}

// CheckRunGatewayRoot reports whether every run under the runner's root can have its gateway
// socket, whose path would otherwise be too long to listen on.
func CheckRunGatewayRoot(root string) error {
	if n := len(root) + runSocketSuffix; n > maxSocketPath() {
		return fmt.Errorf("runner: a run's gateway socket under %s would be up to %d bytes, past the %d a Unix socket path may be; choose a runner root (--root) at most %d bytes long",
			root, n, maxSocketPath(), maxSocketPath()-runSocketSuffix)
	}
	return nil
}

// capabilityHeader is the gateway's header for the token (gateway.CapabilityHeader).
const capabilityHeader = "X-Lucy-Capability"

// Renewer is an Execution that takes the run's renewed capability token, which the runner
// passes on after each heartbeat.
type Renewer interface {
	Renew(capability string)
}

// runGateway forwards a run's requests to its org's gateway socket with the run's current token.
type runGateway struct {
	token  atomic.Pointer[string]
	ln     net.Listener
	srv    *http.Server
	socket string
}

// newRunGatewayHandler returns the proxy: every request goes to the gateway on upstream (a Unix
// socket path), with any capability header the caller set dropped and the current token added.
func newRunGatewayHandler(upstream string, token func() string) http.Handler {
	target := &url.URL{Scheme: "http", Host: "gateway"}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = "gateway"
			pr.Out.Header.Del(capabilityHeader)
			for _, h := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				pr.Out.Header.Del(h)
			}
			if t := token(); t != "" {
				pr.Out.Header.Set(capabilityHeader, t)
			}
		},
		Transport: gatewayTransport(upstream),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, "lucy runner: the org's gateway is not reachable", http.StatusBadGateway)
		},
	}
}

// gatewayTransport sends HTTP only to the org gateway's Unix socket.
func gatewayTransport(upstream string) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", upstream)
		},
		ResponseHeaderTimeout: 5 * time.Minute,
	}
}

// startRunGateway listens on the run's socket in dir and serves the proxy to upstream.
func startRunGateway(dir, upstream, token string, log *slog.Logger) (*runGateway, error) {
	if token == "" {
		return nil, errors.New("runner: a run gateway needs the run's capability")
	}
	socket := filepath.Join(dir, RunGatewaySocket)
	if len(socket) > maxSocketPath() {
		return nil, fmt.Errorf("runner: the run's gateway socket %s is %d bytes, past the %d a Unix socket path may be; choose a shorter runner root (--root)",
			socket, len(socket), maxSocketPath())
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return nil, fmt.Errorf("runner: the run's gateway socket: %w", err)
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		return nil, errors.Join(err, ln.Close())
	}
	g := &runGateway{ln: ln, socket: socket}
	g.token.Store(&token)
	g.srv = &http.Server{Handler: newRunGatewayHandler(upstream, g.current), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := g.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Warn("run gateway stopped", "error", err)
		}
	}()
	return g, nil
}

func (g *runGateway) current() string {
	if t := g.token.Load(); t != nil {
		return *t
	}
	return ""
}

// renew replaces the token the proxy adds.
func (g *runGateway) renew(token string) {
	if token != "" {
		g.token.Store(&token)
	}
}

// close stops serving and forgets the token.
func (g *runGateway) close() {
	empty := ""
	g.token.Store(&empty)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = g.srv.Shutdown(ctx) // the run is over; its socket goes with its scratch directory
}
