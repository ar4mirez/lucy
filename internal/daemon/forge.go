package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/forge/github"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

var (
	errNoForge      = errors.New("daemon: the org has no forge route")
	errForgeStartup = errors.New("daemon: the org's forge identity has not been verified")
)

func forgeRefusal(err error) bool {
	return errors.Is(err, errNoForge) || errors.Is(err, errForgeStartup) || github.Refusal(err)
}

type hostedForge struct {
	client   *github.Client
	bindings map[string]github.Binding
	log      *slog.Logger
	interval time.Duration
	now      func() time.Time
	mu       sync.Mutex
	orgs     map[string]*forgeOrg
	reads    map[forgePR]*forgeRead // the open pull requests' last reads (forgepoll.go)
}

// forgeOrg is an org's verification: an org whose startup probe failed only on a gateway
// connection or a rate limit is probed again on use, at most once per interval.
type forgeOrg struct {
	verified bool
	retry    bool
	probeAt  time.Time
}

func newHostedForge(bindings map[string]gateway.Binding, source *worktree.Source, gate func(org, project, remote string) error, issuer *capability.Issuer,
	transport func(string) http.RoundTripper, interval time.Duration, log *slog.Logger) *hostedForge {
	f := &hostedForge{bindings: make(map[string]github.Binding), log: log, interval: interval, now: time.Now,
		orgs: make(map[string]*forgeOrg), reads: make(map[forgePR]*forgeRead)}
	for org, b := range bindings {
		if b.Forge != "" {
			f.bindings[org] = github.Binding{Route: b.Forge, Identity: b.Identity}
			f.orgs[org] = &forgeOrg{}
		}
	}
	f.client = github.New(github.Config{
		RemoteOf: func(org, project string) (string, string, bool, error) {
			remote, method, ok, err := source.ForgeRemote(org, project)
			// Ask the takeover gate at each forge resolution, including replayed flights and
			// Runways whose repository was changed by a config reload (D17).
			if ok && err == nil {
				err = gate(org, project, remote)
			}
			return remote, method, ok, err
		},
		Binding: func(org string) (github.Binding, bool) {
			b, ok := f.bindings[org]
			return b, ok
		},
		Transport: transport, Issuer: issuer,
	})
	return f
}

// verify starts each org's forge only after its authenticated login matches. The API is already
// serving because a gateway fetches its routes and records the identity query through it.
func (f *hostedForge) verify(ctx context.Context) {
	var checks sync.WaitGroup
	for org := range f.bindings {
		checks.Go(func() {
			err := f.verifyOrg(ctx, org)
			f.settle(org, err)
			if err != nil {
				if ctx.Err() == nil {
					f.log.Warn("forge startup refused", "org", org, "err", err)
				}
				return
			}
			f.log.Info("forge identity verified", "org", org)
		})
	}
	checks.Wait()
}

// settle records a probe's result: verified, retried on use after a gateway connection failure or
// a rate limit, or refused until restart.
func (f *hostedForge) settle(org string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	state := f.orgs[org]
	_, limited := errors.AsType[*github.RateLimitError](err)
	state.verified, state.retry = err == nil, limited || errors.Is(err, github.ErrGatewayConnection)
	state.probeAt = f.now().Add(f.interval)
}

func (f *hostedForge) verifyOrg(ctx context.Context, org string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		err := f.client.VerifyIdentity(ctx, org)
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return github.ErrGatewayConnection
		}
		if !errors.Is(err, github.ErrGatewayConnection) {
			return err
		}
		// Give a gateway starting alongside the daemon time to connect and load its routes.
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
	}
}

func (f *hostedForge) forRepo(ctx context.Context, repo string) tower.Forge {
	org, _, _ := strings.Cut(repo, "/")
	if _, ok := f.bindings[org]; !ok {
		return stubForge{errNoForge}
	}
	if !f.verified(org) && !f.probe(ctx, org) {
		return stubForge{errForgeStartup}
	}
	return f.client
}

func (f *hostedForge) verified(org string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	state, ok := f.orgs[org]
	return ok && state.verified
}

// probe checks an org's identity again when its last probe failed on the gateway connection and
// an interval has passed since.
func (f *hostedForge) probe(ctx context.Context, org string) bool {
	f.mu.Lock()
	state := f.orgs[org]
	due := state.retry && !f.now().Before(state.probeAt)
	if due {
		state.probeAt = f.now().Add(f.interval)
	}
	f.mu.Unlock()
	if !due {
		return false
	}
	err := f.client.VerifyIdentity(ctx, org)
	if ctx.Err() != nil {
		return false
	}
	f.settle(org, err)
	if err != nil {
		f.log.Warn("forge identity probe refused", "org", org, "err", err)
		return false
	}
	f.log.Info("forge identity verified", "org", org)
	return true
}

func (f *hostedForge) Identity(repo string) string {
	org, _, _ := strings.Cut(repo, "/")
	if !f.verified(org) {
		return ""
	}
	return f.client.Identity(repo)
}

func (f *hostedForge) Merge(ctx context.Context, order tower.MergeOrder) (string, error) {
	defer f.Refresh(order.Repo(), order.Number()) // whatever it answered, the facts may have moved
	return f.forRepo(ctx, order.Repo()).Merge(ctx, order)
}

func (f *hostedForge) OpenPullRequest(ctx context.Context, repo, branch, head, base, title, body string, decision int64) (int, error) {
	return f.forRepo(ctx, repo).OpenPullRequest(ctx, repo, branch, head, base, title, body, decision)
}

func (f *hostedForge) Texts(ctx context.Context, repo string, pr int) (string, []string, error) {
	return f.forRepo(ctx, repo).Texts(ctx, repo, pr)
}

func (f *hostedForge) ClosedIssues(ctx context.Context, repo string, pr int) ([]int, error) {
	return f.forRepo(ctx, repo).ClosedIssues(ctx, repo, pr)
}

func (f *hostedForge) ReopenIssue(ctx context.Context, repo string, issue int, decision int64) error {
	return f.forRepo(ctx, repo).ReopenIssue(ctx, repo, issue, decision)
}

func (f *hostedForge) UpdateBranch(ctx context.Context, repo string, pr int, head string, decision int64) (string, error) {
	defer f.Refresh(repo, pr)
	return f.forRepo(ctx, repo).UpdateBranch(ctx, repo, pr, head, decision)
}

// stubForge keeps an org's forge offline until it has a verified route.
type stubForge struct{ err error }

func (stubForge) Identity(string) string { return "" }

func (f stubForge) PullRequest(context.Context, string, int) (tower.PullRequest, error) {
	return tower.PullRequest{}, f.err
}

func (f stubForge) Merge(context.Context, tower.MergeOrder) (string, error) { return "", f.err }

func (f stubForge) OpenPullRequest(context.Context, string, string, string, string, string, string, int64) (int, error) {
	return 0, f.err
}

func (f stubForge) Texts(context.Context, string, int) (string, []string, error) {
	return "", nil, f.err
}

func (f stubForge) ClosedIssues(context.Context, string, int) ([]int, error) { return nil, f.err }

func (f stubForge) ReopenIssue(context.Context, string, int, int64) error { return f.err }

func (f stubForge) UpdateBranch(context.Context, string, int, string, int64) (string, error) {
	return "", f.err
}
