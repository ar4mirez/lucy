package berth_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
)

// Managed checkouts (berth 0.17.0): the client registers one with berth's documented request, and
// the fake's answers fit berth's documented schemas.
func TestCheckouts(t *testing.T) {
	f := berthtest.Start(t, "acme")
	f.AddMount("acme", "lucy", "/srv/runs/anchor.sock", "/run/berth-mounts/lucy/anchor.sock", true)
	c := client(t, f)
	ctx := context.Background()
	want := sandbox.Checkout{Prefix: "lucy-0123456789ab-", Repo: "github.com/acme/web", Relay: "/usr/local/bin/lucy", SocketDir: "/run/berth-mounts/lucy"}

	if v, err := c.Version(ctx); err != nil || v != "0.17.0" {
		t.Fatalf("version %q, %v", v, err)
	}
	// A repo the org has not registered is refused, with berth's command; lucy registers no repo.
	var refused *berth.Error
	if err := c.SetCheckout(ctx, "acme", want); !errors.As(err, &refused) || refused.Hint != "run: berth repo add acme github.com/acme/web --no-clone" {
		t.Fatalf("an unregistered repo: %v", err)
	}
	f.RegisterRepo("acme", "github.com/acme/web")
	if repos, err := c.Repos(ctx, "acme"); err != nil || !slices.Equal(repos, []string{"github.com/acme/web"}) {
		t.Fatalf("repos %v, %v", repos, err)
	}
	if err := c.SetCheckout(ctx, "acme", want); err != nil {
		t.Fatal(err)
	}
	ch := f.Changes()[len(f.Changes())-1]
	if ch.Method != "PUT" || ch.Path != "/v1/orgs/acme/checkouts/lucy-0123456789ab-" {
		t.Fatalf("sent %s %s", ch.Method, ch.Path)
	}
	validate(t, schema(t, "/paths/"+esc("/v1/orgs/{org}/checkouts/{prefix}")+"/put/requestBody/content/application~1json/schema"), "checkout body", []byte(ch.Body))
	var body map[string]string
	if err := json.Unmarshal([]byte(ch.Body), &body); err != nil || len(body) != 3 || body["repo"] != want.Repo ||
		body["relay"] != want.Relay || body["socket_dir"] != want.SocketDir {
		t.Fatalf("body %s", ch.Body)
	}
	want.Active = true
	if have, err := c.Checkouts(ctx, "acme"); err != nil || !slices.Equal(have, []sandbox.Checkout{want}) {
		t.Fatalf("checkouts %+v, %v", have, err)
	}
	for _, prefix := range []string{"", "-", "lucy", "../x-", "a/b-", ".x-", "a b-"} {
		if err := c.SetCheckout(ctx, "acme", sandbox.Checkout{Prefix: prefix}); err == nil {
			t.Errorf("prefix %q was sent", prefix)
		}
	}

	for _, g := range []struct{ path, docPath string }{
		{"/v1/orgs/acme/checkouts", "/v1/orgs/{org}/checkouts"},
		{"/v1/orgs/acme/repos", "/v1/orgs/{org}/repos"},
	} {
		status, raw := get(t, f.Socket, "GET", g.path, "")
		if status != 200 {
			t.Fatalf("GET %s: %d %s", g.path, status, raw)
		}
		validate(t, schema(t, response(g.docPath, "get", "200")), g.path, raw)
	}
	status, raw := get(t, f.Socket, "PUT", "/v1/orgs/acme/checkouts/lucy-0123456789ab-",
		`{"repo":"github.com/acme/web","relay":"/usr/local/bin/lucy","socket_dir":"/run/berth-mounts/lucy"}`)
	if status != 200 {
		t.Fatalf("PUT: %d %s", status, raw)
	}
	validate(t, schema(t, response("/v1/orgs/{org}/checkouts/{prefix}", "put", "200")), "PUT checkouts", raw)
}
