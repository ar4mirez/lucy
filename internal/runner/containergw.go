package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// ErrContainerUnsupported refuses container placement where the runner cannot tell which mount
// namespace a socket's peer is in: anywhere but Linux.
var ErrContainerUnsupported = errors.New("runner: container placement needs Linux: the runner admits a run's sockets only to its org's container, by the peer's mount namespace, which only Linux reports")

// containerGateway is a container run's gateway socket (LUCY-CRED-003, D16): in the runs directory,
// named to the Pilot by its path in the container (LUCY_RUN_GATEWAY). It forwards to the org's
// gateway socket with the run's current capability, and drops any the run sent, as a host run's
// does. It is served only once the Pilot's placement is proven, and only to peers in the Pilot's
// own mount namespace.
type containerGateway struct {
	ln       net.Listener
	upstream string
	token    func() string
	log      *slog.Logger
	srv      *http.Server // set when served
}

// newContainerGateway listens on name's gateway socket in runsDir; it serves nothing yet.
func newContainerGateway(runsDir, name, upstream string, token func() string, log *slog.Logger) (*containerGateway, error) {
	sock := filepath.Join(runsDir, name+".gw")
	if len(sock) > maxSocketPath() {
		return nil, fmt.Errorf("runner: the run's gateway socket %s is %d bytes, past the %d a Unix socket path may be; choose a shorter runs directory",
			sock, len(sock), maxSocketPath())
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, fmt.Errorf("runner: the run's gateway socket: %w", err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		return nil, errors.Join(err, ln.Close())
	}
	return &containerGateway{ln: ln, upstream: upstream, token: token, log: log}, nil
}

// serve serves the proxy on ln, the gateway's listener as the placement allows it.
func (g *containerGateway) serve(ln net.Listener) {
	g.srv = &http.Server{Handler: newRunGatewayHandler(g.upstream, g.token), ReadHeaderTimeout: 10 * time.Second}
	srv := g.srv
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			g.log.Warn("a container run's gateway stopped", "error", err)
		}
	}()
}

// close stops serving; closing the listener removes its socket.
func (g *containerGateway) close() {
	if g.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = g.srv.Shutdown(ctx)
	}
	_ = g.ln.Close()
}
