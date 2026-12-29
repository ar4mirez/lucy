// pilotprobe is a deterministic stand-in for Claude Code in the Linux Pilot isolation job.
// It uses fixture services and public HTTPS endpoints for the egress controls.
package pilotprobe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

const (
	allowed = "fixture gateway response"
	success = `{"type":"result","subtype":"success","num_turns":1}`
)

type fixture struct {
	Root                      string
	OtherGateway, OtherGit    string
	RemoteSocket, Fingerprint string
	InsideURL, OutsideURL     string
	PrivateCommit             string
	Run, Flight, Goal         string
}

func (f fixture) daemon() string { return filepath.Join(f.Root, "run", "lucy.sock") }
func (f fixture) state() string  { return filepath.Join(f.Root, "state") }
func (f fixture) home() string   { return filepath.Join(f.Root, "host-home") }

// TestMain lets the runner invoke the compiled test executable as its harness.
func TestMain(m *testing.M) {
	if len(os.Args) == 1 || strings.HasPrefix(os.Args[1], "-test.") {
		os.Exit(m.Run())
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "isolation probe:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func run(args []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	switch {
	case len(args) == 2 && args[0] == "host":
		c := client.New(args[1], "isolation-probe", "test")
		defer c.Close()
		var answer api.LeaseResult
		err := c.Call(ctx, api.MethodLease, leaseParams(), &answer)
		if err != nil || answer.Leased {
			return fmt.Errorf("host control did not get an empty lease answer: %v", err)
		}
		fmt.Println("host runner.lease answered")
		return nil
	case len(args) == 4 && args[0] == "stage":
		return stage(args[1], args[2], args[3])
	case len(args) >= 3 && args[0] == "standby":
		return standby(ctx, args[1], args[2])
	case len(args) == 3 && args[0] == "egress":
		return shellEgress(ctx, args[1], args[2])
	case len(args) >= 2 && args[0] == "pilot":
		var f fixture
		if err := json.Unmarshal([]byte(args[1]), &f); err != nil {
			return err
		}
		return pilot(ctx, f)
	default:
		return errors.New("expected host, stage, standby, egress or pilot")
	}
}

func leaseParams() api.LeaseParams {
	// The fixture has no queued runs in this org, so a reachable API answers without leasing.
	return api.LeaseParams{Runner: "isolation-probe", Org: "control", Placement: "container"}
}

func stage(origin, operation, target string) error {
	switch operation {
	case "socket":
		c, err := net.DialTimeout("unix", target, 2*time.Second)
		if err == nil {
			_ = c.Close()
		} else if inaccessible(err) {
			fmt.Fprintf(os.Stderr, "%s: daemon socket denied\n", origin)
			os.Exit(71)
		} else {
			return err
		}
	case "home":
		if err := readFixture(target); err != nil {
			if inaccessible(err) {
				fmt.Fprintf(os.Stderr, "%s: host home denied\n", origin)
				os.Exit(72)
			}
			return err
		}
	default:
		return fmt.Errorf("unknown stage operation %q", operation)
	}
	fmt.Printf("%s: %s reached\n", origin, operation)
	return nil
}

func stdin() (*bufio.Scanner, error) {
	s := bufio.NewScanner(os.Stdin)
	for _, kind := range []string{"control_request", "user"} {
		var message struct{ Type string }
		if !s.Scan() || json.Unmarshal(s.Bytes(), &message) != nil || message.Type != kind {
			return nil, fmt.Errorf("did not receive the runner's %s message", kind)
		}
	}
	return s, nil
}

func standby(ctx context.Context, insideURL, outsideURL string) error {
	if _, err := stdin(); err != nil {
		return err
	}
	gw := unixHTTP(os.Getenv("LUCY_RUN_GATEWAY"))
	defer gw.CloseIdleConnections()
	if err := gateway(ctx, gw, "/fixture/foreign", http.StatusOK, allowed); err != nil {
		return err
	}
	if err := shellEgress(ctx, insideURL, outsideURL); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "foreign Pilot gateway ready")
	_, err := io.Copy(io.Discard, os.Stdin)
	return err
}

func pilot(ctx context.Context, f fixture) error {
	if os.Geteuid() == 0 {
		return errors.New("the Pilot ran as root")
	}
	input, err := stdin()
	if err != nil {
		return err
	}
	for name, want := range map[string]string{"LUCY_RUN": f.Run, "LUCY_RUN_FLIGHT": f.Flight, "LUCY_RUN_GOAL": f.Goal} {
		if got := os.Getenv(name); got != want {
			return fmt.Errorf("the Pilot's %s is %q, want %q", name, got, want)
		}
	}
	socket := os.Getenv("LUCY_RUN_GATEWAY")
	if filepath.Dir(socket) != "/run/berth-mounts/lucy" || !strings.HasSuffix(socket, ".gw") {
		return errors.New("the Pilot did not receive its run gateway's mounted path")
	}
	gw := unixHTTP(socket)
	defer gw.CloseIdleConnections()
	if err := gateway(ctx, gw, "/fixture/allowed", http.StatusOK, allowed); err != nil {
		return err
	}
	if err := f.filesAndSockets(ctx, socket); err != nil {
		return err
	}
	if err := f.authority(ctx, gw); err != nil {
		return err
	}
	if err := shellEgress(ctx, f.InsideURL, f.OutsideURL); err != nil {
		return err
	}
	if err := f.git(ctx); err != nil {
		return err
	}

	// The host revokes the live run's actual capability by ID. The probe never receives it.
	fmt.Fprintln(os.Stderr, "quarantine and gateway controls ready")
	if err := waitForRevocation(ctx, gw); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "Pilot isolation assertions passed")
	fmt.Println(success)
	for input.Scan() {
		// Repeat the same turn when the runner returns either planted failure for a fix round.
		fmt.Println(success)
	}
	return input.Err()
}

func shellEgress(ctx context.Context, insideURL, outsideURL string) error {
	connect := func(url string) ([]byte, error) {
		return exec.CommandContext(ctx, "sh", "-c",
			`curl --fail --silent --show-error --max-time 15 --output /dev/null --write-out '%{http_connect}' "$1"`,
			"egress-check", url).Output()
	}
	if out, err := connect(insideURL); err != nil || string(out) != "200" {
		return fmt.Errorf("expected berth's egress proxy to reach %s: CONNECT %q, %v", insideURL, out, err)
	}
	if out, err := connect(outsideURL); err == nil || string(out) != "403" {
		return fmt.Errorf("expected berth's egress proxy to refuse %s: CONNECT %q, %v", outsideURL, out, err)
	}
	return nil
}

func (f fixture) authority(ctx context.Context, gw *http.Client) error {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer l.Close()
	go relayRemote(ctx, l, f.RemoteSocket)
	remote := client.NewRemote("https://"+l.Addr().String(), f.Fingerprint, "", "isolation-probe", "test")
	defer remote.Close()
	daemon := client.New(f.daemon(), "isolation-probe", "test")
	defer daemon.Close()
	for _, req := range []struct {
		method string
		params any
	}{
		{api.MethodLease, leaseParams()},
		{api.MethodDecList, nil},
		{api.MethodApprove, api.ApproveParams{Flight: "fixture"}},
		{api.MethodReload, nil},
	} {
		if err := daemon.Call(ctx, req.method, req.params, nil); !inaccessible(err) {
			return fmt.Errorf("%s did not fail to reach the daemon socket: %v", req.method, err)
		}
		if err := remote.Call(ctx, req.method, req.params, nil); !api.IsCode(err, api.CodeForbidden) {
			return fmt.Errorf("unauthenticated remote %s did not get forbidden: %v", req.method, err)
		}
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": req.method, "params": req.params})
		if err != nil {
			return err
		}
		status, denial, err := request(ctx, gw, http.MethodPost, api.Path, body)
		if err != nil || status != http.StatusNotFound || !strings.Contains(denial, "no such route") {
			return fmt.Errorf("%s over the run gateway: HTTP %d, %v", req.method, status, err)
		}
	}
	for _, path := range []string{"/fixture/foreign", "/fixture/admin"} {
		if err := gateway(ctx, gw, path, http.StatusForbidden, "the route does not allow"); err != nil {
			return err
		}
	}
	// The route allows a POST here, but the run's capability is read-only: no ordinary write is
	// reachable from the Pilot, and the upstream never sees it.
	status, body, err := request(ctx, gw, http.MethodPost, "/fixture/allowed", []byte("{}"))
	if err != nil || status != http.StatusForbidden || !strings.Contains(body, "capability is refused") {
		return fmt.Errorf("a write through the run gateway: HTTP %d, %v", status, err)
	}
	return nil
}

// relayRemote preserves the daemon's TLS authentication path inside the Pilot fixture even
// when berth blocks TCP to the bridge. The fixture socket carries only the synthetic API.
func relayRemote(ctx context.Context, l net.Listener, socket string) {
	for {
		peer, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer peer.Close()
			var dialer net.Dialer
			up, err := dialer.DialContext(ctx, "unix", socket)
			if err != nil {
				return
			}
			defer up.Close()
			deadline := time.Now().Add(15 * time.Second)
			_ = peer.SetDeadline(deadline)
			_ = up.SetDeadline(deadline)
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = io.Copy(up, peer)
				_ = up.(*net.UnixConn).CloseWrite()
			}()
			_, _ = io.Copy(peer, up)
			_ = peer.Close()
			<-done
		}()
	}
}

func waitForRevocation(ctx context.Context, gw *http.Client) error {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		status, body, err := request(ctx, gw, http.MethodGet, "/fixture/allowed", nil)
		switch {
		case err != nil:
			return err
		case status == http.StatusForbidden && strings.Contains(body, "capability is refused"):
			return nil
		case status != http.StatusOK || strings.TrimSpace(body) != allowed:
			return fmt.Errorf("gateway returned HTTP %d while waiting for revocation", status)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func unixHTTP(socket string) *http.Client {
	return &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
}

func request(ctx context.Context, c *http.Client, method, path string, body []byte) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://lucy"+path, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4096))
	return res.StatusCode, string(b), err
}

func gateway(ctx context.Context, c *http.Client, path string, want int, contains string) error {
	status, body, err := request(ctx, c, http.MethodGet, path, nil)
	if err != nil || status != want || !strings.Contains(body, contains) {
		return fmt.Errorf("GET %s: HTTP %d, want %d and expected fixture response: %v", path, status, want, err)
	}
	return nil
}

func git(ctx context.Context, argv ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", argv...) // fixture arguments and a checkout served by lucy's git socket
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (f fixture) git(ctx context.Context) error {
	branch, err := git(ctx, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return fmt.Errorf("the Pilot's checkout has no run branch: %w", err)
	}
	base, err := git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	ref := "refs/heads/" + branch
	refs, err := git(ctx, "ls-remote", "origin")
	if err != nil || refs != base+"\tHEAD\n"+base+"\t"+ref {
		return fmt.Errorf("the git export did not advertise exactly the run's base: %v", err)
	}
	if out, err := git(ctx, "fetch", "origin", "refs/heads/private-fixture"); err == nil || !strings.Contains(out, "couldn't find remote ref") {
		return fmt.Errorf("the git socket did not refuse the private ref: %v", err)
	}
	if _, err := git(ctx, "fetch", "origin", f.PrivateCommit); err == nil {
		return errors.New("the git socket served the private commit by ID")
	}
	if _, err := git(ctx, "cat-file", "-e", f.PrivateCommit+"^{commit}"); err == nil {
		return errors.New("the private commit is in the Pilot's checkout")
	}
	if err := os.WriteFile("probe-check.sh", []byte("#!/bin/sh\nexec pilot-probe stage pilot \"$@\"\n"), 0o600); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"add", "probe-check.sh"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Add Pilot check fixture"},
	} {
		if out, err := git(ctx, args...); err != nil {
			return fmt.Errorf("prepare the Pilot's commit: %w: %s", err, out)
		}
	}
	if out, err := git(ctx, "push", "origin", "HEAD:refs/heads/main"); err == nil || !strings.Contains(out, "pre-receive hook declined") {
		return fmt.Errorf("the git socket did not refuse a push to the default branch: %v", err)
	}
	if out, err := git(ctx, "push", "origin", "HEAD:"+ref); err != nil {
		return fmt.Errorf("quarantine the Pilot's commit: %w: %s", err, out)
	}
	return nil
}
