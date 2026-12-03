package github_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/forge/github"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/sim"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

const simIdentity = sim.DefaultIdentity

type contract struct {
	*tower.Tower
	t      *testing.T
	forge  tower.Forge
	store  *eventstore.Store
	clock  *sim.Clock
	proofs *sim.Proofs
	source *worktree.Source
	number int
	head   string
	sim    *sim.Forge
	github *fakeGitHub
	merges *mergeCalls
}

type mergeCalls struct {
	tower.Forge
	before func()
	orders []tower.MergeOrder
	errs   []error
}

func (f *mergeCalls) Merge(ctx context.Context, order tower.MergeOrder) (string, error) {
	f.orders = append(f.orders, order)
	if f.before != nil {
		f.before()
	}
	sha, err := f.Forge.Merge(ctx, order)
	f.errs = append(f.errs, err)
	return sha, err
}

func newContract(t *testing.T, useGitHub bool) *contract {
	t.Helper()
	w, err := sim.Open(t.Context(), t.TempDir(), 17, sim.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	c := &contract{t: t, clock: w.Clock, proofs: w.Proofs, store: w.Store, forge: w.Forge, sim: w.Forge,
		head: initialHead}
	if useGitHub {
		f := startGatewayFixture(t, c.clock.Now, org)
		c.store, c.forge, c.github, c.sim, c.source = f.store, f.client, f.fake, nil, f.source
	}
	c.merges = &mergeCalls{Forge: c.forge}
	cfg := tower.Config{Store: c.store, Runtime: w.Runtime, Forge: c.merges, Clock: c.clock, Proofs: c.proofs}
	if c.source != nil {
		cfg.RepositoryOf, cfg.Refusal = c.source.RepositoryOf, github.Refusal
	}
	c.Tower, err = tower.New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (c *contract) seed(missingCheck bool) {
	c.t.Helper()
	if c.github != nil {
		c.github.edit(func(f *fakeGitHub) { f.open, f.pinnedCheck = true, !missingCheck })
		c.number = 1
	} else {
		required := "ci"
		if missingCheck {
			required = "required"
		}
		c.sim.AddRepo(runway, required)
		c.number = c.sim.OpenPRBy(runway, bot, branch, "main", []sim.Check{sim.Passing("ci", 0)}, c.clock.True())
	}
	c.head = c.read().HeadSHA
	c.proofs.Prove(c.head)
}

func (c *contract) read() tower.PullRequest {
	c.t.Helper()
	pr, err := c.forge.PullRequest(c.t.Context(), runway, c.number)
	if err != nil {
		c.t.Fatal(err)
	}
	return pr
}

func (c *contract) adopt() {
	c.t.Helper()
	s := tower.Spec{ID: "holder", Org: org, Project: project, Posture: policy.PostureGreen}
	if err := c.Adopt(c.t.Context(), s, c.number, []string{bot}); err != nil {
		c.t.Fatal(err)
	}
}

func (c *contract) step() tower.Status {
	c.t.Helper()
	c.clock.Advance(time.Minute)
	if err := c.Step(c.t.Context()); err != nil {
		c.t.Fatal(err)
	}
	s, ok := c.Flight("holder")
	if !ok {
		c.t.Fatal("the holder flight is missing")
	}
	return s
}

func (c *contract) counts(key string, want int) {
	c.t.Helper()
	if c.github != nil {
		if n := c.github.count(key); n != want {
			c.t.Errorf("%s reached upstream %d times, want %d", key, n, want)
		}
	}
}

func TestForgeContract(t *testing.T) {
	scenarios := []struct {
		name string
		run  func(*contract)
	}{
		{"open twice", func(c *contract) {
			decision := recordDecision(c.t, c.store, policy.KindPush, branch, c.head)
			for range 2 {
				n, err := c.forge.OpenPullRequest(c.t.Context(), runway, branch, c.head, "main", "A change", "A body", decision)
				if err != nil || n != 1 {
					c.t.Fatalf("opened pull request %d: %v", n, err)
				}
			}
			if c.sim != nil && c.sim.PullRequests(runway) != 1 {
				c.t.Error("open created a duplicate pull request")
			}
			c.counts("GET "+repoPath+"/pulls", 2)
			c.counts("POST "+repoPath+"/pulls", 1)
		}},
		{"head moved", func(c *contract) {
			c.seed(false)
			c.adopt()
			c.merges.before = func() {
				if c.github != nil {
					// Move between the client's read and write to exercise GitHub's 409.
					c.github.edit(func(f *fakeGitHub) { f.moveDuringMerge = true })
				} else if _, err := c.sim.Push(runway, c.number); err != nil {
					c.t.Fatal(err)
				}
			}
			c.step()
			if !slices.ContainsFunc(c.merges.errs, func(err error) bool { return errors.Is(err, tower.ErrHeadMoved) }) ||
				c.read().HeadSHA == c.head || c.read().Merged {
				c.t.Fatalf("merge at a moved head returned %v", c.merges.errs)
			}
			c.counts("PUT "+pullPath+"/merge", 1)
		}},
		{"conflict", func(c *contract) {
			c.seed(false)
			c.adopt()
			c.merges.before = func() {
				if c.github != nil {
					c.github.edit(func(f *fakeGitHub) { f.dirty = true })
				} else if err := c.sim.SetConflict(runway, c.number, true); err != nil {
					c.t.Fatal(err)
				}
			}
			c.step()
			pr := c.read()
			if len(c.merges.errs) != 1 || !errors.Is(c.merges.errs[0], tower.ErrConflict) || !pr.Conflict || pr.Merged {
				c.t.Fatalf("merge with a conflict returned %v, pull request %+v", c.merges.errs, pr)
			}
			c.counts("PUT "+pullPath+"/merge", 1)
		}},
		{"required check unreported", func(c *contract) {
			c.seed(true)
			pr := c.read()
			if pr.Checks != policy.ChecksGreen || !pr.RequiredUnreported {
				c.t.Fatalf("required check should be unreported alongside a green aggregate: %+v", pr)
			}
			c.adopt()
			s := c.step()
			if len(c.merges.orders) != 0 || s.Rule != "merge.checks-green" {
				c.t.Fatalf("checks permitted a merge: flight %+v", s)
			}
			c.counts("PUT "+pullPath+"/merge", 0)
		}},
		{"lost merge reply", func(c *contract) {
			c.seed(false)
			c.adopt()
			if c.github != nil {
				c.github.edit(func(f *fakeGitHub) { f.loseMerge = true })
			} else if err := c.sim.LoseMergeReply(runway, c.number); err != nil {
				c.t.Fatal(err)
			}
			c.step()
			if len(c.merges.errs) != 1 || c.merges.errs[0] == nil {
				c.t.Fatalf("expected a lost merge reply, got %v", c.merges.errs)
			}
			pr := c.read()
			sha, err := c.forge.Merge(c.t.Context(), c.merges.orders[0])
			if err != nil || sha == "" || !pr.Merged || sha != pr.MergeSHA || pr.MergedBy != c.forge.Identity(runway) {
				c.t.Fatalf("merge recovery returned %q and %v, pull request %+v", sha, err, pr)
			}
			if s := c.step(); s.State != tower.StateTakeoff {
				c.t.Fatalf("lost merge reply did not recover the flight: %+v", s)
			}
			if c.sim != nil && len(c.sim.Merges()) != 1 {
				c.t.Error("recovering the reply performed another merge")
			}
			c.counts("PUT "+pullPath+"/merge", 1)
		}},
		{"merge refused three times", func(c *contract) {
			c.seed(false)
			c.adopt()
			if c.github != nil {
				c.github.edit(func(f *fakeGitHub) { f.refuseMerge = true })
			} else if err := c.sim.FailMerge(runway, c.number, -1, errors.New("forge: HTTP 405")); err != nil {
				c.t.Fatal(err)
			}
			var state tower.Status
			for range 8 {
				state = c.step()
			}
			if len(c.merges.orders) != 3 || state.State != tower.StateHolding || c.read().Merged {
				c.t.Fatalf("expected three attempts and a hold, got %d attempts, flight %+v", len(c.merges.orders), state)
			}
			for i, order := range c.merges.orders {
				if order.Decision() != c.merges.orders[0].Decision() || c.merges.errs[i] == nil ||
					errors.Is(c.merges.errs[i], tower.ErrConflict) || errors.Is(c.merges.errs[i], tower.ErrHeadMoved) {
					c.t.Fatalf("attempt %d changed the clearance or was misclassified: %v", i+1, c.merges.errs[i])
				}
			}
			c.counts("PUT "+pullPath+"/merge", 3)
		}},
		{"reopen", func(c *contract) {
			c.seed(false)
			c.adopt()
			if c.github != nil {
				c.github.edit(func(f *fakeGitHub) { f.linkedIssue = true })
			} else if err := c.sim.AlsoCloses(runway, c.number, 7); err != nil {
				c.t.Fatal(err)
			}
			if s := c.step(); s.State != tower.StateTakeoff {
				c.t.Fatalf("did not land the pull request: %+v", s)
			}
			if issues, err := c.forge.ClosedIssues(c.t.Context(), runway, c.number); err != nil || !slices.Equal(issues, []int{7}) {
				c.t.Fatalf("closed issues = %v, %v", issues, err)
			}
			decision := recordDecision(c.t, c.store, policy.KindReopen, "#7", "")
			for range 2 {
				if err := c.forge.ReopenIssue(c.t.Context(), runway, 7, decision); err != nil {
					c.t.Fatal(err)
				}
			}
			if c.sim != nil && c.sim.Closed(runway, 7) {
				c.t.Error("the issue is still closed")
			}
			c.counts("GET "+repoPath+"/issues/7", 2)
			c.counts("PATCH "+repoPath+"/issues/7", 1)
		}},
		{"update branch moves the head", func(c *contract) {
			c.seed(false)
			if c.github != nil {
				c.github.edit(func(f *fakeGitHub) { f.behind = true })
			} else if _, err := c.sim.MoveBase(runway, "main"); err != nil {
				c.t.Fatal(err)
			}
			if !c.read().Behind {
				c.t.Fatal("the pull request should be behind")
			}
			decision := recordDecision(c.t, c.store, policy.KindUpdateBranch, "pr/1", c.head)
			newHead, err := c.forge.UpdateBranch(c.t.Context(), runway, c.number, c.head, decision)
			pr := c.read()
			if err != nil || newHead == c.head || newHead != pr.HeadSHA || pr.Behind {
				c.t.Fatalf("update returned head %q and %v, pull request %+v", newHead, err, pr)
			}
			c.counts("PUT "+pullPath+"/update-branch", 1)
		}},
	}
	for _, backend := range []string{"sim", "github"} {
		t.Run(backend, func(t *testing.T) {
			for _, s := range scenarios {
				t.Run(s.name, func(t *testing.T) {
					s.run(newContract(t, backend == "github"))
				})
			}
		})
	}
}

func TestMergeRateLimitDoesNotCountAsAFailedAttempt(t *testing.T) {
	c := newContract(t, true)
	c.seed(false)
	c.adopt()
	c.merges.before = func() {
		c.github.edit(func(f *fakeGitHub) {
			limited := fakeReply{status: http.StatusTooManyRequests, header: http.Header{"Retry-After": {"0"}}}
			f.fault["GET "+pullPath] = []fakeReply{limited, limited, limited}
		})
	}
	for range tower.MaxMergeErrors {
		c.clock.Advance(time.Minute)
		err := c.Step(t.Context())
		if _, ok := errors.AsType[*github.RateLimitError](err); !ok {
			t.Fatalf("merge pre-read after retries: %v, want rate limit", err)
		}
		status, _ := c.Flight("holder")
		if status.State != tower.StateReview || status.RetryAt.IsZero() {
			t.Fatalf("rate limit should back off in review: %+v", status)
		}
	}
	c.counts("PUT "+pullPath+"/merge", 0)
	c.merges.before = nil
	if status := c.step(); status.State != tower.StateTakeoff {
		t.Fatalf("merge did not resume: %+v", status)
	}
	c.counts("PUT "+pullPath+"/merge", 1)
	for _, order := range c.merges.orders {
		if order.Decision() != c.merges.orders[0].Decision() {
			t.Fatal("rate-limited merge did not reuse its clearance")
		}
	}
}

func TestMergeRefusalHoldsAfterTheStrikes(t *testing.T) {
	c := newContract(t, true)
	c.seed(false)
	c.adopt()
	c.merges.before = func() {
		c.github.edit(func(f *fakeGitHub) {
			f.fault["PUT "+pullPath+"/merge"] = []fakeReply{{status: http.StatusForbidden}}
		})
	}
	var status tower.Status
	for range tower.MaxMergeErrors {
		c.clock.Advance(time.Hour)
		if err := c.Step(t.Context()); err != nil {
			t.Fatal(err)
		}
		status, _ = c.Flight("holder")
	}
	c.counts("PUT "+pullPath+"/merge", tower.MaxMergeErrors)
	if status.State != tower.StateHolding {
		t.Fatalf("a refused merge did not hold after %d strikes: %+v", tower.MaxMergeErrors, status)
	}
	for _, err := range c.merges.errs {
		if !github.Refusal(err) {
			t.Fatalf("merge error %v is not a permanent refusal", err)
		}
	}
}

func TestGitHubMergeUsesRunwayMethodAndRepository(t *testing.T) {
	c := newContract(t, true)
	c.source.SetRunways([]spec.Resource{{APIVersion: spec.LucyAPIVersion, Kind: "Runway",
		Metadata: spec.Metadata{Namespace: org, Name: project},
		Spec:     map[string]any{"repository": ownerRepo, "mergeMethod": "merge"}}})
	c.seed(false)
	c.github.edit(func(f *fakeGitHub) {
		f.body, f.mergeMethod = "Closes "+runway+"#7", "merge"
	})
	task := tower.Spec{ID: "holder", Org: org, Project: project, Posture: policy.PostureGreen, Closes: []int{7}}
	if err := c.Adopt(t.Context(), task, c.number, []string{bot}); err != nil {
		t.Fatal(err)
	}
	if status := c.step(); status.Rule != "merge.closing-refs" || status.Outcome != policy.Denied {
		t.Fatalf("Runway name let a closing reference to another repository through: %+v", status)
	}
	c.github.edit(func(f *fakeGitHub) { f.body = "Closes " + ownerRepo + "#7" })
	status, err := c.MergeNow(t.Context(), "holder")
	if err != nil || status.State != tower.StateTakeoff {
		t.Fatalf("merge at the configured repository: %+v, %v", status, err)
	}
	c.counts("PUT "+pullPath+"/merge", 1)
}
