package daemon

import (
	"context"
	"errors"
	"hash/fnv"
	"strconv"
	"time"

	"github.com/ar4mirez/lucy/internal/forge/github"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

// The Tower asks for an open pull request on every step, and it steps whenever the log changes.
// The daemon's forge answers from its last read until the next one is due, so the host is not
// polled as fast as it answers. With the default one-minute Tower poll interval a pull request is
// read again 30s after it changed, then twice as long after each read that saw nothing new, up to
// 60s while its checks run and 5m otherwise, which includes one held for the owner. One closed
// without a merge is read every 5m, and a merged one is final. A failed read is answered with its
// error until the same backoff has passed, and no read is due before the org's rate limit allows.
// The Tower refreshes before it decides a merge (tower.Refresher).

var (
	_ tower.Forge     = (*hostedForge)(nil)
	_ tower.Refresher = (*hostedForge)(nil)
)

type forgePR struct {
	repo   string
	number int
}

type forgeRead struct {
	pr    tower.PullRequest
	err   error
	next  time.Time // the host is not asked again before this
	quiet int       // consecutive reads that saw nothing new
	fails int       // consecutive failed reads
}

// doubled is d doubled n times, at most limit.
func doubled(d time.Duration, n int, limit time.Duration) time.Duration {
	for range n {
		if d >= limit {
			break
		}
		d *= 2
	}
	return min(d, limit)
}

// readAfter is how long after a successful read of key, the quiet-th in a row to see nothing new,
// its pull request is read again.
func (f *hostedForge) readAfter(key forgePR, pr tower.PullRequest, quiet int) time.Duration {
	slow := 5 * f.interval
	if pr.Closed {
		return slow
	}
	limit := slow
	if pr.Checks == policy.ChecksPending || pr.Checks == "" {
		limit = f.interval
	}
	d := doubled(f.interval/2, quiet, limit)
	// Up to a tenth more, so pull requests that changed together are not read together.
	h := fnv.New32a()
	_, _ = h.Write([]byte(key.repo + "#" + strconv.Itoa(key.number) + "/" + strconv.Itoa(quiet)))
	return min(d+d*time.Duration(h.Sum32()%11)/100, limit)
}

// PullRequest implements tower.Forge: the last read until the next one is due.
func (f *hostedForge) PullRequest(ctx context.Context, repo string, number int) (tower.PullRequest, error) {
	key := forgePR{repo, number}
	f.mu.Lock()
	var last forgeRead
	if r := f.reads[key]; r != nil {
		last = *r
	}
	f.mu.Unlock()
	if f.now().Before(last.next) {
		return last.pr, last.err
	}
	host := f.forRepo(ctx, repo)
	pr, err := host.PullRequest(ctx, repo, number)
	// A refusal here asked the host nothing, so none is kept; a cancelled read says nothing.
	if _, stub := host.(stubForge); stub || github.Local(err) || ctx.Err() != nil {
		return pr, err
	}
	now, delay := f.now(), f.client.PollDelay(repo)
	read := forgeRead{pr: pr, err: err}
	if err != nil {
		read.pr, read.fails = last.pr, last.fails+1
		wait := max(doubled(f.interval/2, read.fails-1, 5*f.interval), delay)
		if limited, ok := errors.AsType[*github.RateLimitError](err); ok {
			wait = max(wait, limited.RetryAt.Sub(now))
		}
		read.next = now.Add(wait)
	} else {
		if pr == last.pr {
			read.quiet = last.quiet + 1
		}
		read.next = now.Add(max(f.readAfter(key, pr, read.quiet), delay))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil && pr.Merged {
		delete(f.reads, key) // final: the Tower asks no more
	} else {
		f.reads[key] = &read
	}
	if err != nil {
		return tower.PullRequest{}, err
	}
	return pr, nil
}

// Refresh implements tower.Refresher. It keeps what the last read saw, for the backoff.
func (f *hostedForge) Refresh(repo string, number int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.reads[forgePR{repo, number}]; r != nil {
		r.next = time.Time{}
	}
}
