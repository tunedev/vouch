package app

import (
	"context"
	"log/slog"

	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/logx"
)

// BackgroundSteps start a review of a checkout's HEAD in a detached process.
// Start takes the key's lock and spawns the review, reporting false when the key is already locked.
type BackgroundSteps struct {
	Repo     func(ctx context.Context, dir string) (review.RepoID, error)
	Snapshot func(ctx context.Context, dir, rev string) (review.Snapshot, error)
	OptedIn  func(repo review.RepoID) bool
	Cached   func(repo review.RepoID, key string) (review.Review, bool, error)
	Start    func(ctx context.Context, dir, key string) (bool, error)
}

// StartBackground starts a detached review of dir's HEAD and reports what it did: "no repo", "not opted in",
// "snapshot failed", "lookup failed", "reviewed", "running", "start failed" or "started". With refresh it
// starts one even when HEAD has an archived review. A snapshot failure is logged and reported without an error.
func StartBackground(ctx context.Context, s BackgroundSteps, dir string, refresh bool) (string, error) {
	repo, err := s.Repo(ctx, dir)
	if err != nil {
		return outcome(ctx, "no repo", nil)
	}
	ctx = logx.With(ctx, "repo", repo.String())
	if !s.OptedIn(repo) {
		return outcome(ctx, "not opted in", nil)
	}
	snap, err := s.Snapshot(ctx, dir, "HEAD")
	if err != nil {
		slog.ErrorContext(ctx, "background", "outcome", "snapshot failed", "error", err.Error())
		return "snapshot failed", nil
	}
	key := snap.Key()
	ctx = logx.With(ctx, "key", key)
	if !refresh {
		_, cached, err := s.Cached(repo, key)
		if err != nil {
			return outcome(ctx, "lookup failed", err)
		}
		if cached {
			return outcome(ctx, "reviewed", nil)
		}
	}
	started, err := s.Start(ctx, dir, key)
	switch {
	case err != nil:
		return outcome(ctx, "start failed", err)
	case !started:
		return outcome(ctx, "running", nil)
	}
	return outcome(ctx, "started", nil)
}

func outcome(ctx context.Context, what string, err error) (string, error) {
	if err != nil {
		slog.ErrorContext(ctx, "background", "outcome", what, "error", err.Error())
		return what, err
	}
	slog.InfoContext(ctx, "background", "outcome", what)
	return what, nil
}
