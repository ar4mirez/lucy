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
	mu       sync.RWMutex
	verified map[string]bool
}

func newHostedForge(bindings map[string]gateway.Binding, source *worktree.Source, issuer *capability.Issuer,
	transport func(string) http.RoundTripper) *hostedForge {
	f := &hostedForge{bindings: make(map[string]github.Binding), verified: make(map[string]bool)}
	for org, b := range bindings {
		if b.Forge != "" {
			f.bindings[org] = github.Binding{Route: b.Forge, Identity: b.Identity}
		}
	}
	f.client = github.New(github.Config{
		RemoteOf: func(org, project string) (string, string, bool, error) {
			remote, method, ok, err := source.ForgeRemote(org, project)
			// Apply the same gate to each forge resolution, including replayed flights and
			// Runways whose repository was changed by a config reload.
			if ok && err == nil {
				err = takeoverGate(remote)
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
func (f *hostedForge) verify(ctx context.Context, log *slog.Logger) {
	var checks sync.WaitGroup
	for org := range f.bindings {
		checks.Go(func() {
			if err := f.verifyOrg(ctx, org); err != nil {
				if ctx.Err() == nil {
					log.Warn("forge startup refused", "org", org, "err", err)
				}
				return
			}
			f.mu.Lock()
			f.verified[org] = true
			f.mu.Unlock()
			log.Info("forge identity verified", "org", org)
		})
	}
	checks.Wait()
}

func (f *hostedForge) verifyOrg(ctx context.Context, org string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		err := f.client.VerifyIdentity(ctx, org)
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

func (f *hostedForge) forRepo(repo string) tower.Forge {
	org, _, _ := strings.Cut(repo, "/")
	if _, ok := f.bindings[org]; !ok {
		return stubForge{errNoForge}
	}
	f.mu.RLock()
	verified := f.verified[org]
	f.mu.RUnlock()
	if !verified {
		return stubForge{errForgeStartup}
	}
	return f.client
}

func (f *hostedForge) Identity(repo string) string { return f.forRepo(repo).Identity(repo) }

func (f *hostedForge) PullRequest(ctx context.Context, repo string, pr int) (tower.PullRequest, error) {
	return f.forRepo(repo).PullRequest(ctx, repo, pr)
}

func (f *hostedForge) Merge(ctx context.Context, order tower.MergeOrder) (string, error) {
	return f.forRepo(order.Repo()).Merge(ctx, order)
}

func (f *hostedForge) OpenPullRequest(ctx context.Context, repo, branch, head, base, title, body string, decision int64) (int, error) {
	return f.forRepo(repo).OpenPullRequest(ctx, repo, branch, head, base, title, body, decision)
}

func (f *hostedForge) Texts(ctx context.Context, repo string, pr int) (string, []string, error) {
	return f.forRepo(repo).Texts(ctx, repo, pr)
}

func (f *hostedForge) ClosedIssues(ctx context.Context, repo string, pr int) ([]int, error) {
	return f.forRepo(repo).ClosedIssues(ctx, repo, pr)
}

func (f *hostedForge) ReopenIssue(ctx context.Context, repo string, issue int, decision int64) error {
	return f.forRepo(repo).ReopenIssue(ctx, repo, issue, decision)
}

func (f *hostedForge) UpdateBranch(ctx context.Context, repo string, pr int, head string, decision int64) (string, error) {
	return f.forRepo(repo).UpdateBranch(ctx, repo, pr, head, decision)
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
