package app

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/tunedev/vouch/internal/core/review"
)

type SecureSteps struct {
	Repo    func(ctx context.Context, dir string) (review.RepoID, error)
	OptedIn func(repo review.RepoID) bool
	Ready   func() error
	SetMode func(repo review.RepoID, m review.Mode) error
}

// Secure switches dir's repo to signed acks. The repo must have opted in and the signer must be set up.
func Secure(ctx context.Context, s SecureSteps, dir string) (review.RepoID, error) {
	repo, err := s.Repo(ctx, dir)
	if err != nil {
		return repo, err
	}
	if !s.OptedIn(repo) {
		return repo, fmt.Errorf("%s has not opted in: it has no rules.md", repo)
	}
	if err := s.Ready(); err != nil {
		return repo, err
	}
	if err := s.SetMode(repo, review.Signed); err != nil {
		return repo, err
	}
	slog.InfoContext(ctx, "secure", "repo", repo.String(), "mode", string(review.Signed))
	return repo, nil
}
