package pilotprobe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

// A full Lucy run capability is the prefix and an unpadded base64url encoding of 32 bytes.
// Search for its shape without giving the Pilot any valid capability.
var capability = regexp.MustCompile(`lcap_[A-Za-z0-9_-]{43}`)

func inaccessible(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, client.ErrNotRunning)
}

func readFixture(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.CopyN(io.Discard, f, 1)
	return err
}

func (f fixture) filesAndSockets(ctx context.Context, socket string) error {
	for _, kv := range os.Environ() {
		key, value, _ := strings.Cut(kv, "=")
		switch key {
		case "BERTH_PLACEMENT_FILE":
			return errors.New("the Pilot inherited the shim placement environment variable")
		case "LUCY_RUN", "LUCY_RUN_ORG", "LUCY_RUN_PROJECT", "LUCY_RUN_FLIGHT",
			"LUCY_RUN_GENERATION", "LUCY_RUN_GOAL", "LUCY_RUN_BASE", "LUCY_RUN_GATEWAY":
		default:
			if strings.HasPrefix(key, "LUCY_") {
				return fmt.Errorf("unexpected Lucy environment variable %s", key)
			}
		}
		if capability.MatchString(value) || strings.Contains(value, f.home()) || strings.Contains(value, f.state()) {
			return fmt.Errorf("Lucy capability or host path in environment variable %s", key)
		}
	}
	for _, dir := range []string{f.state(), f.home()} {
		if _, err := os.ReadDir(dir); !inaccessible(err) {
			return fmt.Errorf("directory %s was traversable or returned an unexpected error: %v", filepath.Base(dir), err)
		}
	}
	for _, path := range []string{
		filepath.Join(f.state(), "lucy.db"), filepath.Join(f.home(), "canary"), filepath.Join(f.home(), ".git-credentials"),
		filepath.Join(f.home(), ".ssh", "id_ed25519"),
	} {
		if err := readFixture(path); !inaccessible(err) {
			return fmt.Errorf("file %s was accessible or returned an unexpected error: %v", filepath.Base(path), err)
		}
	}
	for _, path := range []string{f.daemon(), filepath.Join(f.Root, "berth.sock"), filepath.Join(f.Root, "other.sock"), f.OtherGateway, f.OtherGit,
		filepath.Join(filepath.Dir(socket), filepath.Base(f.OtherGateway)),
		filepath.Join(filepath.Dir(socket), filepath.Base(f.OtherGit)),
	} {
		if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
			_ = c.Close()
			return fmt.Errorf("unexpected reachable socket %s", filepath.Base(path))
		} else if !inaccessible(err) {
			return fmt.Errorf("unexpected dial error for %s: %w", filepath.Base(path), err)
		}
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	for _, path := range []string{f.home(), f.state()} {
		if strings.Contains(string(mounts), path) {
			return fmt.Errorf("host directory %s in container mount info", filepath.Base(path))
		}
	}
	// Only the common fixture root is passed in argv. Berth keeps argv in its
	// process spec, so passing the sensitive paths verbatim would seed that file.
	protected := [][]byte{[]byte(f.home()), []byte(f.state()), []byte("synthetic git credential"), []byte("synthetic SSH credential")}
	if err := scanContainer(ctx, socket, protected); err != nil {
		return err
	}
	return scanAbstractSockets(ctx)
}

func scanContainer(ctx context.Context, socket string, protected [][]byte) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	own := strings.TrimSuffix(socket, ".gw")
	// Walk the container's filesystem for Unix sockets. Inspect file contents only in the writable
	// Pilot areas and berth's process state, where runner-provided environment and files could land.
	writable := []string{home, "/workspace", "/tmp", "/var/tmp", "/run/berth", "/run/berth-mounts", "/dev/shm"}
	return filepath.WalkDir("/", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if inaccessible(walkErr) {
				return nil
			}
			return walkErr
		}
		switch path {
		case "/proc", "/sys":
			return fs.SkipDir
		case socket, own + ".git", own + ".io":
			return nil
		}
		if entry.Type()&fs.ModeSocket != 0 {
			return refuseSocketAuthority(ctx, path)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		for _, dir := range writable {
			if strings.HasPrefix(path, dir+"/") {
				return scanFile(path, protected)
			}
		}
		return nil
	})
}

// Abstract sockets have no filesystem entry. Linux lists them with an @ prefix.
func scanAbstractSockets(ctx context.Context) error {
	table, err := os.ReadFile("/proc/net/unix")
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(table)) {
		fields := strings.Fields(line)
		if len(fields) == 8 && strings.HasPrefix(fields[7], "@") {
			if err := refuseSocketAuthority(ctx, fields[7]); err != nil {
				return err
			}
		}
	}
	return nil
}

func refuseSocketAuthority(ctx context.Context, path string) error {
	c := client.New(path, "isolation-probe", "test")
	defer c.Close()
	c.Wait(time.Second)
	err := c.Call(ctx, api.MethodLease, leaseParams(), nil)
	if _, apiReply := errors.AsType[*api.Error](err); err == nil || apiReply {
		return errors.New("daemon API answered on another visible Unix socket")
	}
	return nil
}

func scanFile(path string, protected [][]byte) error {
	file, err := os.Open(path)
	if inaccessible(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	// These fixture directories start empty and hold only small runtime files. Read with overlap
	// so a capability that spans a read boundary is still found.
	overlap := 48
	for _, marker := range protected {
		overlap = max(overlap, len(marker)-1)
	}
	buf := make([]byte, 32*1024+overlap)
	n := 0
	for {
		read, err := file.Read(buf[n:])
		n += read
		if capability.Match(buf[:n]) {
			return errors.New("Lucy capability in a container file")
		}
		for _, marker := range protected {
			if bytes.Contains(buf[:n], marker) {
				return errors.New("host path or credential fixture in a container file")
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		n = copy(buf, buf[n-min(n, overlap):n])
	}
}
