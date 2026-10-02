package app

import (
	"context"
	"errors"
	"log/slog"

	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/logx"
)

// BackgroundSteps start a review of a checkout's HEAD in a detached process.
type BackgroundSteps struct {
	Snapshot func(ctx context.Context, dir string) (review.RepoID, review.Snapshot, error)
	OptedIn  func(repo review.RepoID) bool
	Cached   func(repo review.RepoID, key string) (review.Review, bool, error)
	Lock     func(key string) (bool, error)
	Unlock   func(key string) error
	Spawn    func(ctx context.Context, dir, key string) error
}

// StartBackground starts a detached review of dir's HEAD and reports what it did:
// "no repo", "not opted in", "reviewed", "running" or "started".
func StartBackground(ctx context.Context, s BackgroundSteps, dir string) (string, error) {
	repo, snap, err := s.Snapshot(ctx, dir)
	if err != nil {
		return outcome(ctx, "no repo", nil)
	}
	key := snap.Key()
	ctx = logx.With(ctx, "repo", repo.String(), "key", key)
	if !s.OptedIn(repo) {
		return outcome(ctx, "not opted in", nil)
	}
	if _, ok, err := s.Cached(repo, key); err != nil || ok {
		return outcome(ctx, "reviewed", err)
	}
	if locked, err := s.Lock(key); err != nil || !locked {
		return outcome(ctx, "running", err)
	}
	if err := s.Spawn(ctx, dir, key); err != nil {
		return outcome(ctx, "spawn failed", errors.Join(err, s.Unlock(key)))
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
