package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// RunInput is daemon-resolved evidence about a review. Tree identifies the result even when
// separate refresh runs create different commit IDs for identical code.
type RunInput struct {
	Base, Previous, Tree string
	Spec                 string
	Reuse                bool `json:"-"` // take the verdict recorded for this input, when there is one
	Requested            bool `json:"-"` // the owner asked for this review: its verdict replaces the recorded one
}

// SpecDigest identifies the exact goal and acceptance and the revision of the Flight they belong
// to. A spec edited back to its previous wording still has a different revision.
func SpecDigest(goal, acceptance string, revision int64) string {
	return digest(struct {
		Goal, Acceptance string
		Revision         int64
	}{goal, acceptance, revision})
}

func digest(input any) string {
	b, err := json.Marshal(input)
	if err != nil {
		panic(err) // only fixed structs of JSON values are passed here
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// reviewInput identifies a review by everything that can change its verdict: the code, the generated
// prompts, the schema and output limit, and the configured model, route and context. The daily token
// budget decides only whether a review runs.
func reviewInput(cfg Config, pack Pack, implFamily string, input RunInput) string {
	cfg.DailyTokens = 0
	system, user := reviewPrompts(pack)
	var docsUser string
	if pack.Docs != nil {
		docsUser = DocsPrompt(*pack.Docs)
	}
	return digest(struct {
		Input                     RunInput
		Config                    Config
		Mode                      Mode
		Implementer, System, User string
		DocsSystem, DocsUser      string
		Schema                    map[string]any
		MaxReply                  int
	}{
		Input: input, Config: cfg, Mode: pack.mode(), Implementer: implFamily, System: system, User: user,
		DocsSystem: docsSystem(pack), DocsUser: docsUser, Schema: findingsSchema, MaxReply: maxTokensReply,
	})
}

// Recorded reports whether a completed verdict is recorded for the pack and input.
func (r *Reviewer) Recorded(ctx context.Context, cfg Config, pack Pack, implFamily string, input RunInput) (bool, error) {
	_, _, ok, err := reusable(ctx, r.Store, cfg.Org, reviewInput(cfg, pack, implFamily, input))
	return ok, err
}

// ReviewRun reviews the daemon's pack and records its verdict under the input's identity. With
// input.Reuse, a verdict already recorded there, blockers included, is the result.
func (r *Reviewer) ReviewRun(ctx context.Context, cfg Config, run, commit string, pack Pack, implFamily string, input RunInput) (Completed, error) {
	c := newCompleted(cfg, run, commit, pack, implFamily)
	c.Spec, c.Requested, c.Input = input.Spec, input.Requested, reviewInput(cfg, pack, implFamily, input)
	release, err := r.claimInput(ctx, c.Input)
	if err != nil {
		return Completed{}, err
	}
	defer release()
	if input.Reuse {
		prior, seq, ok, err := reusable(ctx, r.Store, cfg.Org, c.Input)
		if err != nil {
			return Completed{}, err
		}
		if ok {
			prior.Run, prior.Commit, prior.ReusedFrom, prior.Requested, prior.Tokens = run, commit, seq, false, 0
			if prior.Docs != nil {
				prior.Docs.Tokens = 0
			}
			return prior, r.record(ctx, cfg.Org, prior)
		}
	}
	return r.review(ctx, cfg, c, pack)
}

// claimInput serializes matching verdicts only; unrelated reviews can run in parallel.
func (r *Reviewer) claimInput(ctx context.Context, input string) (func(), error) {
	for {
		r.inputMu.Lock()
		active := r.active[input]
		if active == nil {
			if r.active == nil {
				r.active = make(map[string]chan struct{})
			}
			active = make(chan struct{})
			r.active[input] = active
			r.inputMu.Unlock()
			return func() {
				r.inputMu.Lock()
				delete(r.active, input)
				close(active)
				r.inputMu.Unlock()
			}, nil
		}
		r.inputMu.Unlock()
		select {
		case <-active:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
