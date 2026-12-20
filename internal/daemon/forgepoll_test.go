package daemon

import (
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/forge/github"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// pollHost is a GitHub with one pull request, behind the daemon's forge.
type pollHost struct {
	calls  int
	state  string // the pull request's: open or closed
	merged bool
	check  string // its check run's status
	status int    // when set, every request is answered with it
	header http.Header
}

func (h *pollHost) RoundTrip(r *http.Request) (*http.Response, error) {
	h.calls++
	reply := func(status int, body string) (*http.Response, error) {
		header := h.header.Clone()
		if header == nil {
			header = http.Header{}
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	switch p := r.URL.Path; {
	case h.status != 0:
		return reply(h.status, `{"message":"refused"}`)
	case strings.HasSuffix(p, "/graphql"):
		return reply(200, `{"data":{"viewer":{"login":"example[bot]"}}}`)
	case strings.HasSuffix(p, "/pulls/1"):
		return reply(200, `{"number":1,"state":"`+h.state+`","merged":`+strconv.FormatBool(h.merged)+
			`,"head":{"sha":"`+head+`","ref":"topic"},"base":{"ref":"main"},"changed_files":0}`)
	case strings.Contains(p, "/compare/"):
		return reply(200, `{"base_commit":{"sha":"`+base+`"},"behind_by":0,"files":[]}`)
	case strings.HasSuffix(p, "/check-runs"):
		return reply(200, `{"total_count":1,"check_runs":[{"name":"ci","status":"`+h.check+`","conclusion":"success","app":{"id":1}}]}`)
	case strings.HasSuffix(p, "/status"):
		return reply(200, `{"state":"pending","total_count":0}`)
	default:
		return reply(200, `[]`)
	}
}

// newPollForge is the daemon's forge on host, verified, on a clock the test moves. Its Tower
// poll interval is the default minute.
func newPollForge(t *testing.T, host *pollHost) (*hostedForge, *time.Time) {
	t.Helper()
	o := opts(shortTempDir(t))
	store, err := openStore(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	source := &worktree.Source{}
	source.SetRunways([]spec.Resource{{APIVersion: spec.LucyAPIVersion, Kind: "Runway",
		Metadata: spec.Metadata{Namespace: "fixture", Name: "web"}, Spec: map[string]any{"repository": "example/test"}}})
	f := newHostedForge(map[string]gateway.Binding{"fixture": {Forge: "forge", Identity: "example[bot]"}}, source,
		func(string, string, string) error { return nil }, &capability.Issuer{Store: store},
		func(string) http.RoundTripper { return host }, time.Minute, slog.New(slog.DiscardHandler))
	t.Cleanup(f.client.Close)
	f.verify(t.Context())
	now := time.Now()
	f.now = func() time.Time { return now }
	return f, &now
}

// pollGap reads the pull request as a Tower step would and returns how long until the host is asked
// again, having checked that a step just before then asks it nothing.
func pollGap(t *testing.T, f *hostedForge, host *pollHost, now *time.Time) time.Duration {
	t.Helper()
	before := host.calls
	first, err := f.PullRequest(t.Context(), "fixture/web", 1)
	if host.calls == before {
		t.Fatal("a due read asked the host nothing")
	}
	read := f.reads[forgePR{"fixture/web", 1}]
	if read == nil {
		return 0
	}
	gap := read.next.Sub(*now)
	before = host.calls
	*now = read.next.Add(-time.Millisecond)
	again, againErr := f.PullRequest(t.Context(), "fixture/web", 1)
	if host.calls != before || again != first || (err == nil) != (againErr == nil) {
		t.Fatalf("a read before it was due asked the host, or answered differently: %v", againErr)
	}
	*now = read.next
	return gap
}

// jittered reports whether gap is want, or up to a tenth more for jitter.
func jittered(gap, want, limit time.Duration) bool {
	return gap >= want && gap <= min(want+want/10, limit)
}

func TestForgePollsBackOffToACapAndResetOnChange(t *testing.T) {
	host := &pollHost{state: "open", check: "completed"}
	f, now := newPollForge(t, host)
	for i, want := range []time.Duration{30, 60, 120, 240, 300, 300} {
		if gap := pollGap(t, f, host, now); !jittered(gap, want*time.Second, 5*time.Minute) {
			t.Fatalf("read %d: next in %s, want about %ds", i, gap, want)
		}
	}
	host.check = "in_progress" // the checks run again: the facts changed
	for i, want := range []time.Duration{30, 60, 60, 60} {
		if gap := pollGap(t, f, host, now); !jittered(gap, want*time.Second, time.Minute) {
			t.Fatalf("pending read %d: next in %s, want about %ds", i, gap, want)
		}
	}
	// A refresh, before a merge decision, asks at once.
	before := host.calls
	f.Refresh("fixture/web", 1)
	if _, err := f.PullRequest(t.Context(), "fixture/web", 1); err != nil || host.calls == before {
		t.Fatalf("a refreshed read did not ask the host: %v", err)
	}
}

func TestForgePollsSlowlyWhenClosedAndStopsWhenMerged(t *testing.T) {
	host := &pollHost{state: "closed", check: "completed"}
	f, now := newPollForge(t, host)
	if pr, err := f.PullRequest(t.Context(), "fixture/web", 1); err != nil || !pr.Closed {
		t.Fatalf("closed pull request = %+v, %v", pr, err)
	}
	f.Refresh("fixture/web", 1)
	if gap := pollGap(t, f, host, now); gap != 5*time.Minute {
		t.Fatalf("a closed pull request is read again in %s, want 5m", gap)
	}
	host.merged = true
	if gap := pollGap(t, f, host, now); gap != 0 || len(f.reads) != 0 {
		t.Fatalf("a merged pull request is still kept: %s, %d", gap, len(f.reads))
	}
}

func TestForgePollsBackOffOnErrors(t *testing.T) {
	host := &pollHost{state: "open"}
	f, now := newPollForge(t, host)
	host.status = http.StatusNotFound // after the identity probe
	for i, want := range []time.Duration{30, 60, 120, 240, 300, 300} {
		if gap := pollGap(t, f, host, now); gap != want*time.Second {
			t.Fatalf("failed read %d: next in %s, want %ds", i, gap, want)
		}
	}
}

func TestForgePollsHonorRateLimits(t *testing.T) {
	in := func(d time.Duration) string { return strconv.FormatInt(time.Now().Add(d).Unix(), 10) }
	for name, tc := range map[string]struct {
		status int
		header http.Header
		want   time.Duration
	}{
		"near zero":       {0, http.Header{"X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Remaining": {"100"}, "X-Ratelimit-Reset": {in(time.Hour)}}, 6 * time.Minute},
		"last few":        {0, http.Header{"X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Remaining": {"3"}, "X-Ratelimit-Reset": {in(time.Hour)}}, time.Hour},
		"healthy":         {0, http.Header{"X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Remaining": {"4000"}, "X-Ratelimit-Reset": {in(time.Hour)}}, 30 * time.Second},
		"exhausted":       {403, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {in(time.Hour)}}, time.Hour},
		"retry after":     {429, http.Header{"Retry-After": {"600"}}, 10 * time.Minute},
		"secondary, 403":  {403, http.Header{"Retry-After": {"900"}}, 15 * time.Minute},
		"secondary, bare": {429, nil, time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			host := &pollHost{state: "open", check: "completed"}
			f, now := newPollForge(t, host)
			host.status, host.header = tc.status, tc.header
			start := time.Now()
			_, err := f.PullRequest(t.Context(), "fixture/web", 1)
			if (err != nil) != (tc.status != 0) || time.Since(start) > 5*time.Second {
				t.Fatalf("read: %v after %s", err, time.Since(start))
			}
			// The limit's times are the wall clock's, truncated to a second by its headers.
			gap := f.reads[forgePR{"fixture/web", 1}].next.Sub(*now)
			if gap < tc.want-10*time.Second || gap > tc.want+tc.want/10+time.Second {
				t.Fatalf("next read in %s, want about %s", gap, tc.want)
			}
		})
	}
}

func TestForgeRetriesAStartupProbeThatWasRateLimited(t *testing.T) {
	host := &pollHost{}
	f, _ := newPollForge(t, host)
	host.status, host.header = 429, http.Header{"Retry-After": {"600"}}
	f.settle("fixture", f.client.VerifyIdentity(t.Context(), "fixture"))
	if state := f.orgs["fixture"]; state.verified || !state.retry {
		t.Fatalf("a rate-limited probe is not retried: %+v", state)
	}
}

// A refusal that asked the host nothing, such as the takeover gate's, is not kept: it can clear at
// any moment.
func TestForgeKeepsNoLocalRefusal(t *testing.T) {
	host := &pollHost{state: "open"}
	f, _ := newPollForge(t, host)
	for range 2 {
		if _, err := f.PullRequest(t.Context(), "fixture/other", 1); !github.Local(err) || len(f.reads) != 0 {
			t.Fatalf("an unknown Runway: %v, %d reads kept", err, len(f.reads))
		}
	}
}
