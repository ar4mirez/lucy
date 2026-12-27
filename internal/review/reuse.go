package review

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// RunInput is daemon-resolved evidence about a review. Tree identifies the result even when
// separate refresh runs create different commit IDs for identical code.
type RunInput struct {
	Base, Previous, Tree string
	Spec                 string
	Reuse                bool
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

// ReviewRun reviews the daemon's pack. An identical refresh input keeps the first completed
// verdict, including blockers. A failed attempt can be retried in a later run.
func (r *Reviewer) ReviewRun(ctx context.Context, cfg Config, run, commit string, pack Pack, implFamily string, input RunInput) (Completed, error) {
	c := Completed{Run: run, Commit: commit, Model: cfg.Model, Family: cfg.Family, SameFamily: strings.EqualFold(cfg.Family, implFamily),
		Security: pack.Security, Pack: pack.included(), Mode: cmp.Or(pack.Mode, Full), Spec: input.Spec}
	system := systemPrompt
	if c.Mode == Refresh {
		system = refreshPrompt
	}
	if pack.Security {
		system += securityLens
		if c.Mode == Refresh {
			system += " Apply those criteria to defects introduced by this refresh."
		}
	}
	user := Prompt(pack)
	if !input.Reuse {
		return r.review(ctx, cfg, c, pack, system, user)
	}
	var docsPrompt string
	if pack.Docs != nil {
		docsPrompt = DocsPrompt(*pack.Docs)
	}
	// The generated prompts, schema and output limit keep cached verdicts tied to the actual
	// review contract as well as its configured model, route, and context. The daily token budget
	// decides only whether a review runs, never its verdict.
	settings := cfg
	settings.DailyTokens = 0
	c.Input = digest(struct {
		Input                     RunInput
		Config                    Config
		Mode                      Mode
		Implementer, System, User string
		DocsSystem, DocsUser      string
		Schema                    map[string]any
		MaxReply                  int
	}{
		Input: input, Config: settings, Mode: c.Mode, Implementer: implFamily, System: system, User: user,
		DocsSystem: docsSystemPrompt, DocsUser: docsPrompt, Schema: findingsSchema, MaxReply: maxTokensReply,
	})
	release, err := r.claimInput(ctx, c.Input)
	if err != nil {
		return Completed{}, err
	}
	defer release()
	prior, seq, ok, err := reusable(ctx, r.Store, cfg.Org, c.Input)
	if err != nil {
		return Completed{}, err
	}
	if !ok {
		return r.review(ctx, cfg, c, pack, system, user)
	}
	prior.Run, prior.Commit, prior.ReusedFrom, prior.Tokens = run, commit, seq, 0
	if prior.Docs != nil {
		prior.Docs.Tokens = 0
	}
	return prior, r.record(ctx, cfg.Org, prior)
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
