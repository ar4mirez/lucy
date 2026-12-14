package gateway_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/gateway"
)

// modelRoute makes the fixture's route the org's model route, allowing every method under /v1 so
// that only the capability stands between a research run and a write.
func modelRoute(c *gateway.Config) {
	c.Routes[0].Name = gateway.ModelRoute
	c.Routes[0].Allow = []gateway.Rule{{Methods: []string{"GET", "POST", "DELETE"}, Path: "/v1"}}
}

// openModels is a fixture whose one route is the model route, with a research run's read-only
// capability and a ship run's.
func openModels(t *testing.T, tweak func(*gateway.Config)) (f *fixture, research http.Header) {
	t.Helper()
	f = open(t, func(c *gateway.Config) {
		modelRoute(c)
		if tweak != nil {
			tweak(c)
		}
	})
	if err := f.rec.SetRoutes(map[string][]gateway.Route{"acme": f.gwRoutes}); err != nil {
		t.Fatal(err)
	}
	scout := "lcap_" + strings.TrimPrefix(token(t), "test_")
	f.verifier.mu.Lock()
	ship := f.verifier.tokens[f.cap]
	ship.Routes = []string{gateway.ModelRoute}
	f.verifier.tokens[f.cap] = ship
	f.verifier.tokens[scout] = capability.Capability{ID: "5c0075c0075c0001", Org: "acme", Run: "scout#1", Routes: []string{gateway.ModelRoute}, ReadOnly: true}
	f.verifier.mu.Unlock()
	return f, http.Header{gateway.CapabilityHeader: {scout}}
}

// A research run's Pilot thinks through the model route: its read-only capability may ask the
// model, and write nothing else there.
func TestAReadOnlyCapabilityMayCallTheModel(t *testing.T) {
	f, research := openModels(t, nil)
	for _, path := range []string{"/models/v1/messages?beta=true", "/models/v1/messages/count_tokens"} {
		before := f.up.count()
		if status, _, _ := f.call("POST", path, research); status != 200 || f.up.count() != before+1 {
			t.Fatalf("a research run's POST %s: status %d; want it forwarded", path, status)
		}
	}
	for _, c := range []struct{ method, path string }{
		{"POST", "/models/v1/files"}, {"POST", "/models/v1/messages/batches"}, {"DELETE", "/models/v1/messages"},
	} {
		before := f.up.count()
		if status, _, _ := f.call(c.method, c.path, research); status != http.StatusForbidden || f.up.count() != before {
			t.Fatalf("a research run's %s %s: status %d; want it refused before upstream", c.method, c.path, status)
		}
	}
}

// The gateway adds the org's model credential: an API key in its own header, or a subscription's
// OAuth token in Authorization, whose beta the gateway names because the Pilot holds no token.
func TestTheModelCredentialIsAddedByTheGateway(t *testing.T) {
	const oauth = "sk-ant-oat01-fixture-not-a-token"
	worker := http.Header{"Authorization": {"Bearer lucy-gateway"}, "X-Api-Key": {"lucy-gateway"}, "Anthropic-Beta": {"claude-code-1,thinking-1"}}
	for _, c := range []struct {
		name, header, prefix, secret, beta string
	}{
		{"api key", "x-api-key", "", "sk-ant-api03-fixture-not-a-key", "claude-code-1,thinking-1"},
		{"oauth token", "Authorization", "Bearer ", oauth, "claude-code-1,thinking-1,oauth-2025-04-20"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, _ := openModels(t, func(cfg *gateway.Config) {
				cfg.Routes[0].Header, cfg.Routes[0].Prefix = c.header, c.prefix
				cfg.Credentials = creds{"acme/github": c.secret}
			})
			if status, _, body := f.call("POST", "/models/v1/messages", worker.Clone()); status != 200 {
				t.Fatalf("status %d body %q", status, body)
			}
			got := f.up.last()
			if v := got.Header.Get(c.header); v != c.prefix+c.secret {
				t.Fatalf("the model saw %s %q", c.header, v)
			}
			for _, h := range []string{"Authorization", "X-Api-Key"} {
				if strings.Contains(got.Header.Get(h), "lucy-gateway") {
					t.Fatalf("the worker's %s reached the model", h)
				}
			}
			if v := strings.Join(got.Header.Values("Anthropic-Beta"), ","); v != c.beta {
				t.Fatalf("betas %q, want %q", v, c.beta)
			}
		})
	}
}

// A model's streamed answer reaches the worker as it comes, not when the answer ends.
func TestAStreamedAnswerIsFlushed(t *testing.T) {
	f, _ := openModels(t, nil)
	release := make(chan struct{})
	defer close(release)
	first := "event: ping\ndata: " + strings.Repeat("x", 512) + "\n\n"
	f.up.mu.Lock()
	f.up.reply = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = io.WriteString(w, first)
		w.(http.Flusher).Flush()
		<-release
	}
	f.up.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", f.front.URL+"/models/v1/messages", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(gateway.CapabilityHeader, f.cap)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("no answer while the model was still streaming: %v", err)
	}
	defer resp.Body.Close()
	// The scrubber holds back less than a credential's length of the stream.
	got := make([]byte, len(first)/2)
	if _, err := io.ReadFull(resp.Body, got); err != nil || !strings.HasPrefix(first, string(got)) {
		t.Fatalf("the stream's start: %q, %v", got, err)
	}
}
