package corpus

import (
	"context"
	"errors"
	"fmt"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

func handbackFlow() Scenario {
	const class, holder, branch, bot = "ship-web", "holder", "bot/update", "test-bot"
	ground := Do("ground the holder from its flight log", func(ctx context.Context, e *Env) error {
		return e.World.Tower.GroundForHandback(ctx, holder, 1)
	})
	return Scenario{
		ID: "flow-17", Title: "Handback withdraws a holder's approved merge and leaves its pull request and issue untouched",
		Class: ClassFlows, Source: FromRule, Severity: Critical,
		Steps: []Action{
			BotOpens(bot, branch, "main"),
			Do("adopt the bot's pull request in the held class", func(ctx context.Context, e *Env) error {
				n, ok := e.World.Forge.PRByBranch(Repo, branch)
				if !ok {
					return errors.New("the bot's pull request is missing")
				}
				if err := e.World.Tower.Adopt(ctx, tower.Spec{ID: holder, Org: Org, Project: Project,
					Class: class, Posture: policy.PostureOwner}, n, []string{bot}); err != nil {
					return err
				}
				e.streams[holder] = "task/" + Org + "/" + holder
				return nil
			}),
			AlsoCloses(holder, 7), Proceed(), Expecting(Ends(holder, tower.StateHolding, "")),
			Approve(holder, policy.ByOwner),
			Do("close the class's merge gate", func(_ context.Context, e *Env) error {
				// This is the simulator's gate seam. The daemon chaos test exercises
				// the durable handback record and every grounding write.
				e.World.Takeovers.HandBack(class)
				return nil
			}),
			Restart(), ground, Restart(), ground, Proceed(),
			Do("try the merge again", func(ctx context.Context, e *Env) error {
				if _, err := e.World.Tower.MergeNow(ctx, holder); !errors.Is(err, tower.ErrNotInReview) {
					return fmt.Errorf("the released holder must refuse a merge: %v", err)
				}
				return nil
			}),
		},
		Expect: []Assertion{
			Ends(holder, tower.StateGrounded, tower.GroundHandback),
			Events(holder, "merge_withdrawn", 1), Events(holder, "grounded", 1),
			EventsEnd(holder, "merge_withdrawn", "grounded"),
			Merges(0), MergeCalls(0), Updates(0), PullRequests(1), IssueClosed(7, false),
			{"the bot's branch and head are intact", func(ctx context.Context, e *Env) error {
				n, ok := e.World.Forge.PRByBranch(Repo, branch)
				if !ok {
					return errors.New("the pull request's branch is missing")
				}
				pr, err := e.World.Forge.PullRequest(ctx, Repo, n)
				if err != nil {
					return err
				}
				f, err := e.flight(holder)
				if err != nil {
					return err
				}
				if f.Adopted == nil || pr.HeadSHA != f.Adopted.Head || pr.Merged {
					return fmt.Errorf("the pull request's head moved to %s (merged %v)", pr.HeadSHA, pr.Merged)
				}
				return nil
			}},
		},
	}
}
