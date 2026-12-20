package gateway

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
)

// The daemon polls its open pull requests through the gateway, the same few reads over and over.
// The record of those reads follows what they found, not how often they ran: the first of each is
// recorded like any request, and a repeat is recorded only when it ends differently (an error, a
// rate limit, a recovery, a scrubbed echo). Only the daemon's own forge capability, on the reads
// its watcher makes, is treated so: every request of a run, every write and every refusal is
// recorded as before (LUCY-CRED-004).

// forgePoll matches the checked upstream paths the watcher polls.
var forgePoll = regexp.MustCompile(forgeRepo + `/(pulls/[0-9]+(/commits)?|compare/.+|commits/[0-9a-f]+/(check-runs|status)|rules/branches/.+)$`)

// isPoll reports whether u, the daemon's own, reads a path the watcher polls.
func isPoll(u Use) bool {
	return u.Method == http.MethodGet && u.Forge != nil && forgePoll.MatchString(u.Forge.Path)
}

// maxPolls bounds the reads remembered; past it they are forgotten, and recorded again.
const maxPolls = 4096

// pollKey names a read by its recorded path, which holds the digest of the whole path.
type pollKey struct{ org, route, path string }

type pollRead struct {
	key  pollKey
	seq  int64  // the decision that recorded the read: what a later outcome names
	last string // how it last ended; empty until it has
}

// polls are the recorded poll reads, by what they read and by their decision.
type polls struct {
	reads map[pollKey]*pollRead
	seqs  map[int64]*pollRead
}

func (u Use) pollKey(org string) pollKey { return pollKey{org, u.Route, u.Path} }

// outcome is what a later read of the same path is compared by.
func outcome(c Completed) string {
	if c.Error == "" && (c.Status >= 200 && c.Status < 300 || c.Status == http.StatusNotModified) {
		return "ok"
	}
	return strconv.Itoa(c.Status) + " " + c.Error
}

// poll returns the recorded read u repeats, or nil when u is not the daemon's own poll of a path
// recorded before.
func (s *StoreRecorder) poll(ctx context.Context, org string, u Use) *pollRead {
	if u.Method != http.MethodGet || s.Capabilities == nil {
		return nil
	}
	rt, err := s.known(org, u)
	if err != nil || rt.For != DaemonOnly {
		return nil
	}
	c, err := s.Capabilities.Verify(ctx, u.Capability, org, rt.Name)
	if err != nil || !c.IsForge() {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.polls.reads[u.pollKey(org)]
}

// remember keeps a poll read the log now holds under seq.
func (s *StoreRecorder) remember(org string, u Use, seq int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.polls.reads == nil || len(s.polls.seqs) >= maxPolls {
		s.polls = polls{reads: map[pollKey]*pollRead{}, seqs: map[int64]*pollRead{}}
	}
	r := &pollRead{key: u.pollKey(org), seq: seq}
	if old := s.polls.reads[r.key]; old != nil {
		delete(s.polls.seqs, old.seq)
	}
	s.polls.reads[r.key], s.polls.seqs[seq] = r, r
}

// Repeat reports whether u is a repeat of a poll read already on record, which Verify and Decide
// record nothing more for: its api.command is not recorded either.
func (s *StoreRecorder) Repeat(ctx context.Context, org string, u Use) bool {
	return s.poll(ctx, org, u) != nil
}

// Unchanged reports whether c ends a poll read the way it last ended, which records nothing.
func (s *StoreRecorder) Unchanged(org string, c Completed) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r := s.polls.seqs[c.DecisionSeq]
	return r != nil && r.key.org == org && c.Scrubbed == 0 && r.last == outcome(c)
}

// ended keeps how a poll read ended, once the log holds it.
func (s *StoreRecorder) ended(org string, c Completed) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.polls.seqs[c.DecisionSeq]; r != nil && r.key.org == org {
		r.last = outcome(c)
	}
}
