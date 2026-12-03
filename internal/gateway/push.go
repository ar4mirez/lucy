package gateway

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gitpush"
)

// PushOnly marks a route reserved for a runner's cleared Git push.
const PushOnly = "push"

const pushReason = "git push needs a capability for exactly one cleared branch update"

// ErrPush reports a route that would expose Git push outside the dedicated protocol.
var ErrPush = errors.New("gateway: git-receive-pack needs a push-only route")

// PushUse describes the single Git command checked at the gateway.
type PushUse struct {
	Repository, Ref, OldSHA, NewSHA string
}

type pushConsumer interface {
	ConsumePush(context.Context, *eventstore.Tx, capability.Capability) error
}

// PushRoute finds the single configured GitHub route for this repository.
func (s *StoreRecorder) PushRoute(org, repo string) (string, bool) {
	if !gitpush.Repository(repo) {
		return "", false
	}
	routes, _ := s.Routes(org)
	var name string
	for _, r := range routes {
		if r.For != PushOnly {
			continue
		}
		rt, err := checkRoute(r)
		if err != nil || rt.upstream.Host != "github.com" || !rt.allowed(http.MethodPost, gitpush.Path(repo)) {
			continue
		}
		if name != "" {
			return "", false
		}
		name = r.Name
	}
	return name, name != ""
}

func gitPushRepository(p string) (string, bool) {
	repo, ok := strings.CutSuffix(strings.TrimPrefix(p, "/"), ".git/"+gitpush.Service)
	return repo, ok && p == gitpush.Path(repo) && gitpush.Repository(repo)
}

// inspectPush reads one bounded command packet and the flush before the pack. It peeks without
// consuming so the request reaching Git is byte-for-byte the one the gateway checked.
func inspectPush(r *http.Request, rest string) *PushUse {
	repo, ok := gitPushRepository(rest)
	if !ok || r.Method != http.MethodPost || r.URL.RawQuery != "" || r.URL.ForceQuery ||
		r.URL.RawPath != "" || r.Body == nil || encoded(r.Header) ||
		len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != gitpush.RequestType {
		return nil
	}

	const maxCommandPacket = 1024 // ref, two object IDs, and the supported capability list
	reader := bufio.NewReaderSize(r.Body, maxCommandPacket+8)
	h, err := reader.Peek(4)
	if err != nil || strings.Trim(string(h), "0123456789abcdefABCDEF") != "" {
		return nil
	}
	n, err := strconv.ParseUint(string(h), 16, 16)
	if err != nil || n <= 4 || n > maxCommandPacket {
		return nil
	}
	prefix, err := reader.Peek(int(n) + 8)
	if err != nil || string(prefix[n:]) != "0000PACK" {
		return nil
	}
	command, caps, _ := strings.Cut(strings.TrimSuffix(string(prefix[4:n]), "\n"), "\x00")
	fields := strings.Split(command, " ")
	if len(fields) != 3 || !gitpush.ValidUpdate(fields[2], fields[0], fields[1]) || !pushOptions(caps, len(fields[0])) {
		return nil
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{reader, r.Body}
	return &PushUse{Repository: repo, Ref: fields[2], OldSHA: fields[0], NewSHA: fields[1]}
}

// The permitted capabilities affect pack encoding or status reporting. Push certificates and
// push options use extra protocol sections and are refused.
func pushOptions(caps string, oidLen int) bool {
	for _, c := range strings.Fields(caps) {
		switch c {
		case "report-status", "report-status-v2", "side-band-64k", "quiet", "atomic", "ofs-delta":
		case "object-format=sha1":
			if oidLen != 40 {
				return false
			}
		case "object-format=sha256":
			if oidLen != 64 {
				return false
			}
		default:
			agent, ok := strings.CutPrefix(c, "agent=")
			if !ok || agent == "" || strings.ContainsAny(agent, "\x00\r\n\t") {
				return false
			}
		}
	}
	return true
}
