package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/logx"
)

type AwaitSteps struct {
	Load       func(id string) (review.Review, error)
	Policy     func(repo review.RepoID) review.Policy
	PRsForHead func(ctx context.Context, repo review.RepoID, sha string) ([]int, error)
	Post       func(ctx context.Context, id string, pr int) (string, error)
	Sleep      func(ctx context.Context, d time.Duration) error
	Every      time.Duration
}

// AwaitPost polls every Every, for up to the repo's PostWait, for an open PR whose head is review id's head, then
// posts the review to it unless another poster has posted it meanwhile. It reports "already posted", "nothing to post", "posted" or "no pr". A failed lookup
// is logged and polled again.
func AwaitPost(ctx context.Context, s AwaitSteps, id string) (string, error) {
	rv, err := s.Load(id)
	if err != nil {
		return "", err
	}
	ctx = logx.With(ctx, "review_id", id, "repo", rv.Meta.Repo.String())
	switch {
	case rv.Meta.PostedURL != "":
		return awaited(ctx, "already posted")
	case len(rv.Result.Findings) == 0:
		return awaited(ctx, "nothing to post")
	}
	wait := s.Policy(rv.Meta.Repo).PostWait
	for waited := time.Duration(0); ; waited += s.Every {
		prs, err := s.PRsForHead(ctx, rv.Meta.Repo, rv.Meta.HeadSHA)
		if err != nil {
			slog.WarnContext(ctx, "await post lookup", "error", err.Error())
		}
		if len(prs) > 0 {
			latest, err := s.Load(id)
			if err != nil {
				return "", err
			}
			if latest.Meta.PostedURL != "" {
				return awaited(ctx, "already posted")
			}
			url, err := s.Post(ctx, id, prs[0])
			if err != nil {
				return "post failed", err
			}
			slog.InfoContext(ctx, "await post", "outcome", "posted", "pr", prs[0], "url", url)
			return "posted", nil
		}
		if waited >= wait {
			return awaited(ctx, "no pr")
		}
		if err := s.Sleep(ctx, s.Every); err != nil {
			return "cancelled", err
		}
	}
}

func awaited(ctx context.Context, outcome string) (string, error) {
	slog.InfoContext(ctx, "await post", "outcome", outcome)
	return outcome, nil
}
