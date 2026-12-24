package capability_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/runner"
)

// The oracle is the issue "a run parked on an owner question for more than 4h fails on resume":
// the cap is a hard limit on every token, and an owner's answer, not the passing of time, opens a
// new window with the same scope.

// leaseReadOnly leases a run of org like fixture.lease, but issues the read-only token every real
// run gets.
func (f *fixture) leaseReadOnly(org, flight string, routes ...string) (runner.Lease, string, capability.Capability) {
	f.t.Helper()
	if err := f.b.Submit(ctx, runner.Task{Run: runner.RunID(flight, 1), Org: org, Project: "web", Flight: flight, Generation: 1, Goal: "g"}); err != nil {
		f.t.Fatal(err)
	}
	l, ok, err := f.b.Lease(ctx, "r1", runner.PlacementHost, org, time.Minute)
	if err != nil || !ok {
		f.t.Fatalf("lease: %v %v", ok, err)
	}
	tok, c, err := f.iss.Issue(ctx, org, l.Run, l.Fence, routes, true, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	return l, tok, c
}

// park heartbeats l for d, a heartbeat every four minutes as a runner does, renewing its token as
// the daemon does, and returns the newest token it was given: what the runner holds. The renewal
// stops giving one once the lease is MaxTTL old.
func (f *fixture) park(l runner.Lease, tok string, d time.Duration) string {
	f.t.Helper()
	if _, err := f.b.Heartbeat(ctx, "r1", l.Run, l.Fence, 5*time.Minute, nil, ""); err != nil {
		f.t.Fatal(err) // the lease was one minute: the first heartbeat gives it five
	}
	for end := f.clock.Now().Add(d); f.clock.Now().Before(end); {
		f.clock.add(4 * time.Minute)
		if _, err := f.b.Heartbeat(ctx, "r1", l.Run, l.Fence, 5*time.Minute, nil, ""); err != nil {
			f.t.Fatal(err)
		}
		switch next, _, err := f.iss.Renew(ctx, l.Run, l.Fence); {
		case err == nil:
			tok = next
		case errors.Is(err, capability.ErrExpired):
		default:
			f.t.Fatal(err)
		}
	}
	return tok
}

// A run parked on an owner question past MaxTTL holds a token the gateway refuses; the owner's
// answer reissues it one with the same scope and a MaxTTL of its own, the old token is refused, and
// no token of the run ever outlives MaxTTL from its own lease's start.
func TestReissueAfterAParkLongerThanMaxTTL(t *testing.T) {
	f := open(t)
	l, tok, first := f.leaseReadOnly("acme", "f1", "github", "models")
	held := f.park(l, tok, capability.MaxTTL+90*time.Minute)

	if _, err := f.iss.Verify(ctx, held, "acme", "github"); !errors.Is(err, capability.ErrExpired) {
		t.Fatalf("the token held after the park: %v", err)
	}
	if _, _, err := f.iss.Renew(ctx, l.Run, l.Fence); !errors.Is(err, capability.ErrExpired) {
		t.Fatalf("renewing past MaxTTL: %v", err)
	}

	now := f.clock.Now()
	fresh, c, err := f.iss.Reissue(ctx, l.Run, l.Fence, "q1")
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != capability.ID(fresh) || fresh == held || fresh == tok {
		t.Fatalf("the reissued token %q is not new: %+v", fresh, c)
	}
	if c.Org != "acme" || c.Run != l.Run || c.Fence != l.Fence || !slices.Equal(c.Routes, first.Routes) || c.ReadOnly != first.ReadOnly || !c.ReadOnly {
		t.Fatalf("the reissued scope %+v differs from the original %+v", c, first)
	}
	if !c.Start.Equal(now) || !c.Issued.Equal(now) || c.Expires.Sub(now) != capability.DefaultTTL {
		t.Fatalf("the reissued token has start %v, issued %v, expires %v at %v", c.Start, c.Issued, c.Expires, now)
	}
	for _, route := range []string{"github", "models"} {
		if got, err := f.iss.Verify(ctx, fresh, "acme", route); err != nil || got.ID != c.ID {
			t.Fatalf("the reissued token for %s: %+v, %v", route, got, err)
		}
	}
	if _, err := f.iss.Verify(ctx, fresh, "acme", "npm"); !errors.Is(err, capability.ErrScope) {
		t.Fatalf("a route the run never had: %v", err)
	}
	if _, err := f.iss.Verify(ctx, fresh, "beta", "github"); !errors.Is(err, capability.ErrScope) {
		t.Fatalf("another org: %v", err)
	}
	// The old tokens are refused, and revoked: one live chain.
	for name, old := range map[string]string{"first": tok, "held": held} {
		if _, err := f.iss.Verify(ctx, old, "acme", "github"); err == nil {
			t.Fatalf("the %s token is still accepted after the reissue", name)
		}
	}
	live := 0
	all, err := f.iss.List(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range all {
		if !x.Revoked {
			live++
			if x.ID != c.ID {
				t.Fatalf("a token other than the reissued one is live: %+v", x)
			}
		} else if x.ID != c.ID && x.RevokedReason != capability.ReissueReason && !strings.HasPrefix(x.RevokedReason, "rotated") {
			t.Fatalf("a replaced token was revoked for %q", x.RevokedReason)
		}
	}
	if live != 1 {
		t.Fatalf("%d live tokens after the reissue", live)
	}

	// Heartbeats carry the new window on, to MaxTTL from its start and no further.
	cur := fresh
	var last capability.Capability
	for {
		f.clock.add(4 * time.Minute)
		if _, err := f.b.Heartbeat(ctx, "r1", l.Run, l.Fence, 5*time.Minute, nil, ""); err != nil {
			t.Fatal(err)
		}
		next, nc, err := f.iss.Renew(ctx, l.Run, l.Fence)
		if errors.Is(err, capability.ErrExpired) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		cur, last = next, nc
	}
	if !last.Start.Equal(c.Start) || last.Expires.After(c.Start.Add(capability.MaxTTL)) || f.clock.Now().Before(c.Start.Add(capability.MaxTTL)) {
		t.Fatalf("the new window's last token %+v, began %v, refused at %v", last, c.Start, f.clock.Now())
	}
	if _, err := f.iss.Verify(ctx, cur, "acme", "github"); !errors.Is(err, capability.ErrExpired) {
		t.Fatalf("the last token of the new window past its MaxTTL: %v", err)
	}
	// No token the run ever held lives past MaxTTL from its own start.
	all, err = f.iss.List(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range all {
		if x.Expires.After(x.Start.Add(capability.MaxTTL)) || x.Expires.Sub(x.Issued) > capability.MaxTTL {
			t.Fatalf("token %+v outlives MaxTTL", x)
		}
	}
}

// Reissuing while the old window is still open replaces it: the old token is refused at once and
// only one chain is live, so a reissue never leaves a run two ways in.
func TestReissueReplacesALiveToken(t *testing.T) {
	f := open(t)
	l, tok, _ := f.leaseReadOnly("acme", "f1", "github")
	tok = f.park(l, tok, time.Hour)
	if _, err := f.iss.Verify(ctx, tok, "acme", "github"); err != nil {
		t.Fatalf("before the reissue: %v", err)
	}
	fresh, c, err := f.iss.Reissue(ctx, l.Run, l.Fence, "q1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.iss.Verify(ctx, tok, "acme", "github"); !errors.Is(err, capability.ErrRevoked) {
		t.Fatalf("the replaced token: %v", err)
	}
	if _, err := f.iss.Verify(ctx, fresh, "acme", "github"); err != nil {
		t.Fatalf("the reissued token: %v", err)
	}
	if c.Start.Before(f.clock.Now()) {
		t.Fatalf("the new window began %v, before the answer at %v", c.Start, f.clock.Now())
	}
}

// The reissue is in the log: a capability.reissued event names the new token, the one it replaced,
// the run and the question, beside the issue and the revocations, and no event holds a token.
func TestReissueIsRecorded(t *testing.T) {
	f := open(t)
	l, tok, first := f.leaseReadOnly("acme", "f1", "github")
	held := f.park(l, tok, capability.MaxTTL+time.Hour)
	fresh, c, err := f.iss.Reissue(ctx, l.Run, l.Fence, "q-7")
	if err != nil {
		t.Fatal(err)
	}
	evs, err := f.store.ReadAfter(ctx, 0, 100000)
	if err != nil {
		t.Fatal(err)
	}
	var got []capability.Reissued
	issued, revoked := 0, 0
	for _, e := range evs {
		if bytes.Contains(e.Payload, []byte(fresh)) || bytes.Contains(e.Payload, []byte(strings.TrimPrefix(fresh, capability.Prefix))) {
			t.Fatalf("event %s holds the reissued token", e.Type)
		}
		switch e.Type {
		case (capability.Reissued{}).EventType():
			var r capability.Reissued
			if err := json.Unmarshal(e.Payload, &r); err != nil {
				t.Fatal(err)
			}
			got = append(got, r)
			if e.Stream != capability.Stream("acme") {
				t.Fatalf("reissued on stream %q", e.Stream)
			}
		case (capability.Issued{}).EventType():
			issued++
		case (capability.Revoked{}).EventType():
			var r capability.Revoked
			if err := json.Unmarshal(e.Payload, &r); err != nil {
				t.Fatal(err)
			}
			if r.Reason == capability.ReissueReason {
				revoked++
			}
		}
	}
	if len(got) != 1 || got[0].ID != c.ID || got[0].Previous != capability.ID(held) || got[0].Run != l.Run || got[0].Fence != l.Fence ||
		got[0].Question != "q-7" || !got[0].PreviousStart.Equal(first.Start) {
		t.Fatalf("reissued events %+v for the swap of %s to %s", got, capability.ID(held), c.ID)
	}
	if revoked == 0 || issued < 2 {
		t.Fatalf("%d issued, %d revoked as reissued", issued, revoked)
	}
}

// No reissue is made for a run whose access was ended on purpose, whose lease is gone, or that never
// had a token; each leaves the run's tokens as they were.
func TestReissueRefusals(t *testing.T) {
	count := func(f *fixture) int {
		t.Helper()
		all, err := f.iss.List(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		return len(all)
	}
	t.Run("revoked by the owner", func(t *testing.T) {
		f := open(t)
		l, tok, _ := f.leaseReadOnly("acme", "f1", "github")
		if _, err := f.iss.Revoke(ctx, capability.ID(tok), "owner", "test"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.iss.Reissue(ctx, l.Run, l.Fence, "q"); !errors.Is(err, capability.ErrRevoked) {
			t.Fatalf("%v", err)
		}
		if n := count(f); n != 1 {
			t.Fatalf("%d capabilities after a refused reissue", n)
		}
	})
	t.Run("its lease ended", func(t *testing.T) {
		f := open(t)
		l, _, _ := f.leaseReadOnly("acme", "f1", "github")
		if err := f.b.Finish(ctx, "r1", l.Run, l.Fence, runner.Result{Outcome: runner.OutcomeFailed, Reason: "x"}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.iss.Reissue(ctx, l.Run, l.Fence, "q"); !errors.Is(err, capability.ErrRunEnded) {
			t.Fatalf("%v", err)
		}
		if n := count(f); n != 1 {
			t.Fatalf("%d capabilities after a refused reissue", n)
		}
	})
	t.Run("its lease ran out", func(t *testing.T) {
		f := open(t)
		l, _, _ := f.leaseReadOnly("acme", "f1", "github")
		f.clock.add(time.Hour)
		if _, _, err := f.iss.Reissue(ctx, l.Run, l.Fence, "q"); !errors.Is(err, capability.ErrRunEnded) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("no lease source", func(t *testing.T) {
		f := open(t)
		l, _, _ := f.leaseReadOnly("acme", "f1", "github")
		bare := &capability.Issuer{Store: f.store, Now: f.clock.Now}
		if _, _, err := bare.Reissue(ctx, l.Run, l.Fence, "q"); !errors.Is(err, capability.ErrRunEnded) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("no token", func(t *testing.T) {
		f := open(t)
		l, _, _ := f.leaseReadOnly("acme", "f1", "github")
		if _, _, err := f.iss.Reissue(ctx, l.Run, l.Fence+1, "q"); !errors.Is(err, capability.ErrUnknown) {
			t.Fatalf("%v", err)
		}
	})
}
