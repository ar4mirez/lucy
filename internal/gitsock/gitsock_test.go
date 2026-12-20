package gitsock

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test binary is also the ext:: transport's command, `<test binary> relay <socket> <service>`,
// and lucy's memory-bound helper, `<test binary> git-limit <bytes> -- git <args...>`.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == LimitCommand {
		os.Stderr.WriteString(ExecLimited(os.Args[2:]).Error() + "\n")
		os.Exit(2)
	}
	if len(os.Args) == 4 && os.Args[1] == "relay" {
		if err := Relay(os.Args[2], os.Args[3], os.Stdin, os.Stdout); err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func run(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(gitEnv(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@localhost")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func must(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := run(t, dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return out
}

func commit(t *testing.T, dir, name, msg string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(msg+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	must(t, dir, "add", "-A")
	must(t, dir, "commit", "--quiet", "-m", msg)
	return must(t, dir, "rev-parse", "HEAD")
}

// commitRandom commits n bytes of random data, which no pack compresses.
func commitRandom(t *testing.T, dir, name string, n int) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), randomBytes(t, n), 0o600); err != nil {
		t.Fatal(err)
	}
	must(t, dir, "add", "-A")
	must(t, dir, "commit", "--quiet", "-m", name)
	return must(t, dir, "rev-parse", "HEAD")
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

var ext = []string{"-c", "protocol.ext.allow=always"}

// newRun makes a source repository with its base commit, and the run's repositories prepared from it.
func newRun(t *testing.T) (dir, src, baseCommit string, r Repos) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir = t.TempDir()
	src = filepath.Join(dir, "src")
	must(t, dir, "init", "--quiet", "--initial-branch=main", src)
	baseCommit = commit(t, src, "a.txt", "the base")
	r, err := Prepare(context.Background(), filepath.Join(dir, "run"), src, baseCommit, "lucy/f1-1")
	if err != nil {
		t.Fatal(err)
	}
	return dir, src, baseCommit, r
}

type refusal struct{ service, why string }

// served is a run's socket being served.
type served struct {
	sock, url string
	l         net.Listener
	cancel    context.CancelFunc
	done      chan error
	refusals  chan refusal
}

func serve(t *testing.T, r Repos, lim limits) *served {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "gs") // short: a Unix socket's path is limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) }) // a temp dir this test made
	s := &served{sock: filepath.Join(sockDir, "run.git"), done: make(chan error, 1), refusals: make(chan refusal, 16)}
	if s.l, err = net.Listen("unix", s.sock); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s.url = "ext::" + exe + " relay " + s.sock + " %S"
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	o := Options{OnRefuse: func(service, why string) { s.refusals <- refusal{service, why} }, lim: lim}
	go func() { s.done <- Serve(ctx, s.l, r, o) }()
	t.Cleanup(func() {
		cancel()
		<-s.done
	})
	return s
}

// refusal waits for the next refusal recorded.
func (s *served) refusal(t *testing.T) refusal {
	t.Helper()
	select {
	case r := <-s.refusals:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("no refusal was recorded")
		return refusal{}
	}
}

func dial(t *testing.T, sock, line string) net.Conn {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if line != "" {
		if _, err := io.WriteString(c, line); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// A container Pilot's git over the run's socket (D16): it clones the run's base and nothing else,
// fetches no other commit, and its push lands in the quarantine on the run's branch only, never in
// the real repository; any other service, ref or a delete is refused.
func TestTheGitSocketServesTheBaseAndQuarantinesPushes(t *testing.T) {
	ctx := context.Background()
	base, src, baseCommit, r := newRun(t)
	later := commit(t, src, "b.txt", "a later commit on main")
	must(t, src, "checkout", "--quiet", "-b", "other")
	secret := commit(t, src, "secret.txt", "another branch")
	must(t, src, "checkout", "--quiet", "main")
	s := serve(t, r, limits{})
	url, sock := s.url, s.sock

	work := filepath.Join(base, "work")
	must(t, base, append(ext, "clone", "--quiet", url, work)...)
	if got := must(t, work, "rev-parse", "HEAD"); got != baseCommit {
		t.Fatalf("the clone is at %s, want the base %s", got, baseCommit)
	}
	for _, c := range []string{later, secret} {
		if _, err := run(t, work, "cat-file", "-e", c+"^{commit}"); err == nil {
			t.Errorf("the clone holds %s, which is not the base's history", c)
		}
		if out, err := run(t, work, append(ext, "fetch", "--quiet", "origin", c)...); err == nil {
			t.Errorf("fetching %s was served: %s", c, out)
		}
	}
	if refs := must(t, work, append(ext, "ls-remote", "--refs", "origin")...); strings.Count(refs, "\n") != 0 || !strings.HasSuffix(refs, "refs/heads/lucy/f1-1") {
		t.Fatalf("the remote advertises %q, want the run's branch alone", refs)
	}

	// Pushes are served only where the memory bound holds (TestWithoutAMemoryBoundPushesAreRefused).
	if memoryBounded(runtime.GOOS) {
		work2 := commit(t, work, "c.txt", "the Pilot's work")
		must(t, work, append(ext, "push", "--quiet", "origin", "HEAD:refs/heads/lucy/f1-1")...)
		if got, err := r.Pushed(ctx); err != nil || got != work2 {
			t.Fatalf("the quarantine holds %q (%v), want the Pilot's commit %s", got, err, work2)
		}
		if _, err := run(t, src, "cat-file", "-e", work2+"^{commit}"); err == nil {
			t.Fatal("the Pilot's commit reached the real repository")
		}
		for name, args := range map[string][]string{
			"another branch": {"push", "origin", "HEAD:refs/heads/main"},
			"a tag":          {"push", "origin", "HEAD:refs/tags/v1"},
			"a delete":       {"push", "origin", ":refs/heads/lucy/f1-1"},
		} {
			if out, err := run(t, work, append(ext, args...)...); err == nil {
				t.Errorf("%s was accepted: %s", name, out)
			}
		}
		if got, _ := r.Pushed(ctx); got != work2 {
			t.Fatalf("the run's branch moved to %s after refused pushes", got)
		}
	}
	b, _ := io.ReadAll(dial(t, sock, "git-upload-archive\n"))
	if !strings.Contains(string(b), "only git-upload-pack and git-receive-pack are served") {
		t.Fatalf("another service: %q", b)
	}
	if got := s.refusal(t); got.service != "git-upload-archive" {
		t.Fatalf("the refusal recorded is %+v", got)
	}
	if err := Relay(sock, "git-upload-archive", strings.NewReader(""), new(strings.Builder)); err == nil {
		t.Fatal("the relay asked for another service")
	}
}

// pushesServed skips a test that pushes where the socket refuses every push: a host whose memory
// bound cannot be enforced (TestWithoutAMemoryBoundPushesAreRefused covers that refusal).
func pushesServed(t *testing.T) {
	t.Helper()
	if !memoryBounded(runtime.GOOS) {
		t.Skip("pushes are refused on " + runtime.GOOS + ": RLIMIT_AS is not enforced")
	}
}

// packedOnly fails the test if the quarantine holds any loose object, as git counts them.
func packedOnly(t *testing.T, r Repos) {
	t.Helper()
	out := must(t, r.Quarantine, "count-objects", "-v")
	if !strings.Contains("\n"+out+"\n", "\ncount: 0\n") {
		t.Fatalf("the quarantine holds loose objects: %s", out)
	}
}

// The quarantine keeps every push a pack: a thin push of a delta against a large blob it borrows
// from the export is not unpacked into a full loose copy. And no gc runs in it, as git reads its
// config.
func TestTheQuarantineKeepsPushesPacked(t *testing.T) {
	pushesServed(t)
	dir := t.TempDir()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	src := filepath.Join(dir, "src")
	must(t, dir, "init", "--quiet", "--initial-branch=main", src)
	baseCommit := commitRandom(t, src, "big.bin", 256<<10)
	r, err := Prepare(context.Background(), filepath.Join(dir, "run"), src, baseCommit, "lucy/f1-1")
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"gc.auto": "0", "receive.autogc": "false", "receive.unpackLimit": "1", "transfer.unpackLimit": "1"} {
		if got := must(t, r.Quarantine, "config", "--get", key); got != want {
			t.Errorf("the quarantine's %s is %q, want %q", key, got, want)
		}
	}
	s := serve(t, r, limits{})
	work := filepath.Join(dir, "work")
	must(t, dir, append(ext, "clone", "--quiet", s.url, work)...)
	f, err := os.OpenFile(filepath.Join(work, "big.bin"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("a small change\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	must(t, work, "commit", "--quiet", "-am", "a delta")
	pushed := must(t, work, "rev-parse", "HEAD")
	must(t, work, append(ext, "push", "--quiet", "origin", "HEAD:refs/heads/lucy/f1-1")...)
	if got, err := r.Pushed(context.Background()); err != nil || got != pushed {
		t.Fatalf("the quarantine holds %q (%v), want %s", got, err, pushed)
	}
	packedOnly(t, r)
}

// A push is not capped by how the service is named: 2 MiB of new objects land in the quarantine.
func TestALargePushLands(t *testing.T) {
	pushesServed(t)
	base, _, _, r := newRun(t)
	s := serve(t, r, limits{})
	work := filepath.Join(base, "work")
	must(t, base, append(ext, "clone", "--quiet", s.url, work)...)
	pushed := commitRandom(t, work, "big.bin", 2<<20)
	must(t, work, append(ext, "push", "--quiet", "origin", "HEAD:refs/heads/lucy/f1-1")...)
	if got, err := r.Pushed(context.Background()); err != nil || got != pushed {
		t.Fatalf("the quarantine holds %q (%v), want %s", got, err, pushed)
	}
	packedOnly(t, r)
}

// A push larger than its bound, or than the quarantine's room left, is refused and the run's
// branch does not move; a full quarantine refuses the next push at once, and records it.
func TestPushesAreBounded(t *testing.T) {
	pushesServed(t)
	ctx := context.Background()
	base, _, _, r := newRun(t)
	s := serve(t, r, limits{push: 16 << 10})
	work := filepath.Join(base, "work")
	must(t, base, append(ext, "clone", "--quiet", s.url, work)...)
	small := commit(t, work, "c.txt", "a small change")
	must(t, work, append(ext, "push", "--quiet", "origin", "HEAD:refs/heads/lucy/f1-1")...)
	commitRandom(t, work, "big.bin", 64<<10)
	if out, err := run(t, work, append(ext, "push", "origin", "HEAD:refs/heads/lucy/f1-1")...); err == nil {
		t.Fatalf("a push over its bound was accepted: %s", out)
	}
	if got, _ := r.Pushed(ctx); got != small {
		t.Fatalf("the run's branch is at %q after a refused push, want %s", got, small)
	}

	used, err := dirSize(filepath.Join(r.Quarantine, "objects"))
	if err != nil {
		t.Fatal(err)
	}
	roomy := serve(t, r, limits{quarantine: used + 16<<10})
	if out, err := run(t, work, append(ext, "push", roomy.url, "HEAD:refs/heads/lucy/f1-1")...); err == nil {
		t.Fatalf("a push past the quarantine's room was accepted: %s", out)
	}
	full := serve(t, r, limits{quarantine: used})
	if out, err := run(t, work, append(ext, "push", full.url, "HEAD:refs/heads/lucy/f1-1")...); err == nil {
		t.Fatalf("a push into a full quarantine was accepted: %s", out)
	}
	if got := full.refusal(t); got.service != ReceivePack || !strings.Contains(got.why, "quarantine is full") {
		t.Fatalf("the refusal recorded is %+v", got)
	}
	if got, _ := r.Pushed(ctx); got != small {
		t.Fatalf("the run's branch is at %q after refused pushes, want %s", got, small)
	}
}

// A fifth connection at once is refused at once, and recorded.
func TestTooManyConnectionsAreRefused(t *testing.T) {
	_, _, _, r := newRun(t)
	s := serve(t, r, limits{})
	for range MaxConns {
		dial(t, s.sock, "")
	}
	c := dial(t, s.sock, "")
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	b, _ := io.ReadAll(c)
	if !strings.Contains(string(b), "at most 4 connections") {
		t.Fatalf("a fifth connection: %q", b)
	}
	if got := s.refusal(t); got.service != "" || !strings.Contains(got.why, "at most 4 connections") {
		t.Fatalf("the refusal recorded is %+v", got)
	}
}

// A served git past its time bound is killed and its connection closed, and that is recorded.
func TestAServicePastItsBoundIsEnded(t *testing.T) {
	_, _, _, r := newRun(t)
	s := serve(t, r, limits{service: 300 * time.Millisecond})
	c := dial(t, s.sock, UploadPack+"\n")
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadAll(c); err != nil {
		t.Fatalf("the connection was not closed: %v", err)
	}
	if got := s.refusal(t); got.service != UploadPack || !strings.Contains(got.why, "ended after") {
		t.Fatalf("the refusal recorded is %+v", got)
	}
}

// Serve returns only once its connections have ended, and a connection that never closes its write
// side does not keep it from returning once its context ends.
func TestServeWaitsForItsConnections(t *testing.T) {
	_, _, _, r := newRun(t)
	s := serve(t, r, limits{})
	c := dial(t, s.sock, UploadPack+"\n")
	if _, err := c.Read(make([]byte, 1)); err != nil { // git is serving it
		t.Fatal(err)
	}
	_ = s.l.Close()
	select {
	case err := <-s.done:
		t.Fatalf("Serve returned (%v) while a connection was served", err)
	case <-time.After(300 * time.Millisecond):
	}
	_ = c.Close()
	select {
	case <-s.done:
		s.done <- nil // for the cleanup
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return once its connection ended")
	}

	s = serve(t, r, limits{})
	c = dial(t, s.sock, ReceivePack+"\n")
	if _, err := c.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	s.cancel()
	select {
	case <-s.done:
		s.done <- nil
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return once its context ended")
	}
}

func TestPrepareRefusesBadInput(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ base, branch string }{
		{"abc", "lucy/f1-1"},
		{strings.Repeat("a", 40), "../x"},
		{strings.Repeat("a", 40), "-x"},
		{strings.Repeat("a", 40), "a b"},
	} {
		if _, err := Prepare(ctx, t.TempDir(), t.TempDir(), c.base, c.branch); err == nil {
			t.Errorf("%+v was prepared", c)
		}
	}
}

// varint is a delta header's size: seven bits a byte, least significant first.
func varint(n uint64) []byte {
	var b []byte
	for n >= 0x80 {
		b = append(b, byte(n)|0x80)
		n >>= 7
	}
	return append(b, byte(n))
}

// thinDeltaPack is a pack of one blob, a delta against base (a blob of baseSize bytes the
// quarantine borrows) that copies all of base copies times: a few bytes that expand to
// baseSize*copies.
func thinDeltaPack(t *testing.T, base string, baseSize, copies int) []byte {
	t.Helper()
	delta := append(varint(uint64(baseSize)), varint(uint64(baseSize*copies))...)
	op := []byte{0x80}
	for i := range 3 {
		if b := byte(baseSize >> (8 * i)); b != 0 {
			op[0] |= 0x10 << i
			op = append(op, b)
		}
	}
	for range copies {
		delta = append(delta, op...)
	}
	var pack bytes.Buffer
	pack.WriteString("PACK")
	_ = binary.Write(&pack, binary.BigEndian, uint32(2))
	_ = binary.Write(&pack, binary.BigEndian, uint32(1))
	size := len(delta)
	c := byte(7<<4 | size&0x0f) // a delta by its base's id
	for size >>= 4; size > 0; size >>= 7 {
		pack.WriteByte(c | 0x80)
		c = byte(size & 0x7f)
	}
	pack.WriteByte(c)
	id, err := hex.DecodeString(base)
	if err != nil {
		t.Fatal(err)
	}
	pack.Write(id)
	z := zlib.NewWriter(&pack)
	_, _ = z.Write(delta)
	_ = z.Close()
	sum := sha1.Sum(pack.Bytes())
	return append(pack.Bytes(), sum[:]...)
}

// rawPush speaks receive-pack over the socket itself: it sets the run's branch to commit, sending
// pack, and returns what receive-pack answered.
func rawPush(t *testing.T, sock, commit string, pack []byte) string {
	t.Helper()
	c := dial(t, sock, ReceivePack+"\n")
	_ = c.SetDeadline(time.Now().Add(2 * time.Minute))
	br := bufio.NewReader(c)
	for { // the advertisement, to its flush
		var n [4]byte
		if _, err := io.ReadFull(br, n[:]); err != nil {
			t.Fatalf("the advertisement: %v", err)
		}
		size, err := strconv.ParseUint(string(n[:]), 16, 16)
		if err != nil {
			t.Fatalf("the advertisement: %q", n)
		}
		if size == 0 {
			break
		}
		if _, err := br.Discard(int(size) - 4); err != nil {
			t.Fatal(err)
		}
	}
	cmd := strings.Repeat("0", 40) + " " + commit + " refs/heads/lucy/f1-1\x00report-status\n"
	if _, err := fmt.Fprintf(c, "%04x%s0000", len(cmd)+4, cmd); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write(pack); err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(br)
	return string(out)
}

// A served git carries its memory bound: a push of a few bytes whose delta expands past it is
// refused and the run's branch does not move, while one that stays under it lands.
func TestAPushPastTheMemoryBoundIsRefused(t *testing.T) {
	if !memoryBounded(runtime.GOOS) {
		t.Skip("RLIMIT_AS is not enforced on " + runtime.GOOS)
	}
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	src := filepath.Join(dir, "src")
	must(t, dir, "init", "--quiet", "--initial-branch=main", src)
	baseCommit := commitRandom(t, src, "big.bin", 1<<20)
	blob := must(t, src, "rev-parse", "HEAD:big.bin")
	r, err := Prepare(ctx, filepath.Join(dir, "run"), src, baseCommit, "lucy/f1-1")
	if err != nil {
		t.Fatal(err)
	}
	s := serve(t, r, limits{memory: 512 << 20})

	out := rawPush(t, s.sock, baseCommit, thinDeltaPack(t, blob, 1<<20, 2048)) // 2 GiB
	if strings.Contains(out, "unpack ok") {
		t.Fatalf("a push expanding past the bound was unpacked: %q", out)
	}
	if got, _ := r.Pushed(ctx); got != "" {
		t.Fatalf("the run's branch moved to %s", got)
	}
	out = rawPush(t, s.sock, baseCommit, thinDeltaPack(t, blob, 1<<20, 16)) // 16 MiB
	if !strings.Contains(out, "unpack ok") {
		t.Fatalf("a push under the bound was refused: %q", out)
	}
	if got, _ := r.Pushed(ctx); got != baseCommit {
		t.Fatalf("the run's branch is at %q, want %s", got, baseCommit)
	}
}

// Where the memory bound cannot be enforced, a push is refused and recorded, and the export is
// still served.
func TestWithoutAMemoryBoundPushesAreRefused(t *testing.T) {
	base, _, baseCommit, r := newRun(t)
	s := serve(t, r, limits{goos: "darwin"})
	work := filepath.Join(base, "work")
	must(t, base, append(ext, "clone", "--quiet", s.url, work)...)
	if got := must(t, work, "rev-parse", "HEAD"); got != baseCommit {
		t.Fatalf("the clone is at %s, want %s", got, baseCommit)
	}
	commit(t, work, "c.txt", "the Pilot's work")
	if out, err := run(t, work, append(ext, "push", "origin", "HEAD:refs/heads/lucy/f1-1")...); err == nil {
		t.Fatalf("a push was accepted without a memory bound: %s", out)
	}
	if got := s.refusal(t); got.service != ReceivePack || got.why != "the memory bound cannot be enforced on this host" {
		t.Fatalf("the refusal recorded is %+v", got)
	}
	if got, _ := r.Pushed(context.Background()); got != "" {
		t.Fatalf("the run's branch moved to %s", got)
	}
}

// The memory-bound helper runs git alone, and only with a number of bytes.
func TestTheLimitHelperRefusesBadArguments(t *testing.T) {
	for _, args := range [][]string{{}, {"1024"}, {"1024", "--", "sh"}, {"x", "--", "git"}, {"0", "--", "git"}, {"1024", "git"}} {
		if err := ExecLimited(args); err == nil {
			t.Errorf("%q was run", args)
		}
	}
}

// CheckSizes refuses a push with a file since the base over its bound, even one a later commit
// deletes, or files together over theirs, and passes a normal one; the base's own files are not
// counted.
func TestCheckSizes(t *testing.T) {
	ctx := context.Background()
	_, src, baseCommit, _ := newRun(t)
	if err := CheckSizes(ctx, src, baseCommit, baseCommit, MaxBlob, MaxTree); err != nil {
		t.Fatalf("nothing since the base: %v", err)
	}
	normal := commit(t, src, "b.txt", "the Pilot's work")
	if err := CheckSizes(ctx, src, baseCommit, normal, MaxBlob, MaxTree); err != nil {
		t.Fatalf("a normal commit: %v", err)
	}
	big := commitRandom(t, src, "big.bin", 8<<10)
	if err := CheckSizes(ctx, src, baseCommit, big, 4<<10, MaxTree); err == nil || !strings.Contains(err.Error(), "big.bin") {
		t.Fatalf("a file over its bound: %v", err)
	}
	must(t, src, "rm", "--quiet", "big.bin")
	must(t, src, "commit", "--quiet", "-m", "big.bin gone")
	gone := must(t, src, "rev-parse", "HEAD")
	if err := CheckSizes(ctx, src, baseCommit, gone, 4<<10, MaxTree); err == nil || !strings.Contains(err.Error(), "big.bin") {
		t.Fatalf("a file over its bound, deleted by a later commit: %v", err)
	}
	if err := CheckSizes(ctx, src, big, gone, 4<<10, MaxTree); err != nil {
		t.Fatalf("a base's own file was counted: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(src, "d"), 0o700); err != nil {
		t.Fatal(err)
	}
	commitRandom(t, src, "d/one.bin", 3<<10)
	many := commitRandom(t, src, "d/two.bin", 3<<10)
	if err := CheckSizes(ctx, src, gone, many, 16<<10, 5<<10); err == nil || !strings.Contains(err.Error(), "together") {
		t.Fatalf("files together over their bound: %v", err)
	}
	if err := CheckSizes(ctx, src, gone, many, 16<<10, 8<<10); err != nil {
		t.Fatalf("files under their bounds: %v", err)
	}
	if err := CheckSizes(ctx, src, baseCommit, "HEAD", MaxBlob, MaxTree); err == nil {
		t.Fatal("a commit not named by its full id was checked")
	}
	if err := CheckSizes(ctx, src, "HEAD", many, MaxBlob, MaxTree); err == nil {
		t.Fatal("a base not named by its full id was used")
	}
}

// Checkout makes a run's checkout only in a fresh, absolute, clean directory, through lucy and a
// socket named by absolute paths git's ext:: transport can carry.
func TestCheckoutRefusesBadInput(t *testing.T) {
	ctx := context.Background()
	existing := t.TempDir()
	fresh := filepath.Join(t.TempDir(), "checkout")
	for name, c := range map[string]struct{ self, socket, dir string }{
		"an existing directory": {"/usr/bin/lucy", "/run/x.git", existing},
		"a relative directory":  {"/usr/bin/lucy", "/run/x.git", "checkout"},
		"an unclean directory":  {"/usr/bin/lucy", "/run/x.git", fresh + "/../checkout"},
		"a relative lucy":       {"lucy", "/run/x.git", fresh},
		"a space in the socket": {"/usr/bin/lucy", "/run/a b.git", fresh},
		"a % in lucy's path":    {"/usr/bin/lu%cy", "/run/x.git", fresh},
	} {
		if err := Checkout(ctx, c.self, c.socket, c.dir, io.Discard); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := os.Lstat(fresh); err == nil {
		t.Fatal("a refused checkout left its directory")
	}
}

// An export-only socket (PrepareExport, a run's check in its org's container) serves the commit it
// holds and refuses every push.
func TestAnExportOnlySocketRefusesPushes(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	ctx := context.Background()
	base := t.TempDir()
	src := filepath.Join(base, "src")
	must(t, base, "init", "--quiet", "--initial-branch=main", src)
	head := commit(t, src, "a.txt", "the head")
	r, err := PrepareExport(ctx, filepath.Join(base, "run"), src, head, "lucy/check")
	if err != nil {
		t.Fatal(err)
	}
	if r.Quarantine != "" {
		t.Fatalf("an export-only socket has a quarantine: %+v", r)
	}
	sockDir, err := os.MkdirTemp("", "gs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) }) // a temp dir this test made
	sock := filepath.Join(sockDir, "check.git")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var refused []string
	var mu sync.Mutex
	sctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = Serve(sctx, l, r, Options{OnRefuse: func(service, why string) {
			mu.Lock()
			refused = append(refused, service+": "+why)
			mu.Unlock()
		}})
	}()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	url := "ext::" + exe + " relay " + sock + " %S"
	ext := []string{"-c", "protocol.ext.allow=always"}
	work := filepath.Join(base, "work")
	must(t, base, append(ext, "clone", "--quiet", url, work)...)
	if got := must(t, work, "rev-parse", "HEAD"); got != head {
		t.Fatalf("the clone is at %s, want %s", got, head)
	}
	commit(t, work, "b.txt", "more")
	if out, err := run(t, work, append(ext, "push", "origin", "HEAD:refs/heads/lucy/check")...); err == nil {
		t.Fatalf("a push was accepted: %s", out)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(refused) != 1 || refused[0] != ReceivePack+": this socket serves fetch only" {
		t.Fatalf("refusals %q", refused)
	}
}

// A refresh run's export holds, beside the run's branch, the base commit the run merges (issues 283
// and 284), and nothing else of the repository.
func TestExportAlsoServesTheCommitARefreshRunMerges(t *testing.T) {
	ctx := context.Background()
	base, src, _, r := newRun(t)
	onto := commit(t, src, "b.txt", "a later commit on main")
	for _, bad := range []string{r.Branch, "a..b", "-x"} {
		if err := r.ExportAlso(ctx, src, onto, bad); err == nil {
			t.Errorf("branch %q was accepted", bad)
		}
	}
	if err := r.ExportAlso(ctx, src, "main", "lucy/base"); err == nil {
		t.Error("a ref name was accepted for a commit")
	}
	if err := r.ExportAlso(ctx, src, onto, "lucy/base"); err != nil {
		t.Fatal(err)
	}
	s := serve(t, r, limits{})
	work := filepath.Join(base, "work")
	must(t, base, append(ext, "clone", "--quiet", s.url, work)...)
	if got := must(t, work, "rev-parse", "origin/lucy/base"); got != onto {
		t.Fatalf("the clone's base to merge is %s, want %s", got, onto)
	}
}
