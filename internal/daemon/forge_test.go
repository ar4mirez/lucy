package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/forge/github"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/worktree"
)

type identityTransport func(*http.Request) (*http.Response, error)

func (f identityTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHostedForgeVerifiesEachOrgBeforeUse(t *testing.T) {
	o := opts(shortTempDir(t))
	store, err := openStore(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	bindings := map[string]gateway.Binding{
		"matched": {Forge: "forge", Identity: "example[bot]"},
		"wrong":   {Forge: "forge", Identity: "another[bot]"},
		"stub":    {},
	}
	source := &worktree.Source{}
	source.SetRunways([]spec.Resource{{APIVersion: spec.LucyAPIVersion, Kind: "Runway",
		Metadata: spec.Metadata{Namespace: "matched", Name: "web"}, Spec: map[string]any{"repository": "example/test"}}})
	issuer := &capability.Issuer{Store: store}
	var calls atomic.Int64
	forge := newHostedForge(bindings, source, newTakeoverGates(store, source).forge, issuer, func(org string) http.RoundTripper {
		return identityTransport(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil || r.Method != http.MethodPost || r.URL.Path != "/forge/graphql" ||
				!strings.Contains(string(body), "viewer { login }") || r.Header.Get(gateway.DecisionHeader) != "" {
				t.Errorf("unexpected startup request: %s %s (%v)", r.Method, r.URL.Path, err)
			}
			cap, err := issuer.Verify(r.Context(), r.Header.Get(gateway.CapabilityHeader), org, "forge")
			if err != nil || !cap.IsForge() {
				t.Errorf("startup request has no valid org forge capability: %v", err)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":{"viewer":{"login":"example[bot]"}}}`))}, nil
		})
	}, time.Minute, slog.New(slog.DiscardHandler))
	t.Cleanup(forge.client.Close)
	if _, err := forge.PullRequest(t.Context(), "matched/web", 1); !errors.Is(err, errForgeStartup) {
		t.Fatalf("access before verification: %v", err)
	}
	forge.verify(t.Context())
	if got := forge.Identity("matched/web"); got != "example[bot]" {
		t.Fatalf("verified identity = %q", got)
	}
	for repo, want := range map[string]error{"wrong/web": errForgeStartup, "stub/web": errNoForge} {
		if got := forge.Identity(repo); got != "" {
			t.Errorf("%s got an identity %q", repo, got)
		}
		if _, err := forge.PullRequest(t.Context(), repo, 1); !errors.Is(err, want) || !forgeRefusal(err) {
			t.Errorf("%s error = %v, want refusal %v", repo, err, want)
		}
	}
	if _, err := forge.PullRequest(t.Context(), "matched/web", 1); err == nil || !github.Refusal(err) {
		t.Fatalf("real repository passed the takeover gate: %v", err)
	}
	if count := calls.Load(); count != 2 {
		t.Fatalf("only two identity queries may reach the gateway, got %d calls", count)
	}
}

func TestHostedForgeReprobesAnOrgWhoseGatewayCameUpLate(t *testing.T) {
	o := opts(shortTempDir(t))
	store, err := openStore(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	bindings := map[string]gateway.Binding{
		"late":  {Forge: "forge", Identity: "example[bot]"},
		"wrong": {Forge: "forge", Identity: "another[bot]"},
	}
	source := &worktree.Source{}
	source.SetRunways([]spec.Resource{{APIVersion: spec.LucyAPIVersion, Kind: "Runway",
		Metadata: spec.Metadata{Namespace: "late", Name: "web"}, Spec: map[string]any{"repository": "example/test"}}})
	issuer := &capability.Issuer{Store: store}
	var up atomic.Bool
	calls := map[string]*atomic.Int64{"late": {}, "wrong": {}}
	forge := newHostedForge(bindings, source, newTakeoverGates(store, source).forge, issuer, func(org string) http.RoundTripper {
		return identityTransport(func(r *http.Request) (*http.Response, error) {
			calls[org].Add(1)
			if org == "late" && !up.Load() {
				return nil, errors.New("dial unix: no such file or directory")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":{"viewer":{"login":"example[bot]"}}}`))}, nil
		})
	}, time.Minute, slog.New(slog.DiscardHandler))
	t.Cleanup(forge.client.Close)
	now := time.Unix(1_800_000_000, 0)
	forge.now = func() time.Time { return now }
	ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
	forge.verify(ctx)
	cancel()
	if _, err := forge.PullRequest(t.Context(), "late/web", 1); !errors.Is(err, errForgeStartup) {
		t.Fatalf("an unverified org was used: %v", err)
	}
	up.Store(true)
	before := calls["late"].Load()
	if _, err := forge.PullRequest(t.Context(), "late/web", 1); !errors.Is(err, errForgeStartup) || calls["late"].Load() != before {
		t.Fatalf("re-probed within the poll interval: %v, %d calls", err, calls["late"].Load()-before)
	}
	if got := forge.Identity("late/web"); got != "" {
		t.Fatalf("an unverified org reported identity %q", got)
	}
	now = now.Add(time.Minute)
	_, err = forge.PullRequest(t.Context(), "late/web", 1)
	if errors.Is(err, errForgeStartup) || err == nil || !github.Refusal(err) || calls["late"].Load() != before+1 {
		t.Fatalf("the next use after the interval did not verify and reach the real forge: %v", err)
	}
	if got := forge.Identity("late/web"); got != "example[bot]" {
		t.Fatalf("re-verified identity = %q", got)
	}
	wrong := calls["wrong"].Load()
	for range 3 {
		now = now.Add(time.Hour)
		if _, err := forge.PullRequest(t.Context(), "wrong/web", 1); !errors.Is(err, errForgeStartup) {
			t.Fatalf("an identity mismatch was used: %v", err)
		}
	}
	if calls["wrong"].Load() != wrong {
		t.Fatal("an identity mismatch was probed again")
	}
}
