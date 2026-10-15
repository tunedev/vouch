package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
)

type AckSteps struct {
	Repo     func(ctx context.Context, dir string) (review.RepoID, error)
	Snapshot func(ctx context.Context, dir, rev string) (review.Snapshot, error)
	OptedIn  func(repo review.RepoID) bool
	ForKey   func(repo review.RepoID, key string) (review.Review, bool, error)
	Load     func(id string) (review.Review, error)
	Mode     func(repo review.RepoID) review.Mode
	Show     func(rv review.Review)
	Ack      func(id string, at time.Time) error
	Sign     func(ctx context.Context, st review.AckStatement) error
	Policy   func(repo review.RepoID) review.Policy
	Now      func() time.Time
}

// Ack records that a person has seen the findings of review id, or of the review for dir's HEAD when id is empty.
// It shows the review before acting on it. A standard repo records ack.json; a signed repo refuses findings
// at or above the repo's gate severity and has the signer sign.
func Ack(ctx context.Context, s AckSteps, dir, id string) (review.Review, error) {
	rv, err := ackTarget(ctx, s, dir, id)
	if err != nil {
		return rv, err
	}
	s.Show(rv)
	mode := s.Mode(rv.Meta.Repo)
	if mode == review.Signed {
		err = sign(ctx, s, rv)
	} else {
		err = s.Ack(rv.Meta.ID, s.Now())
	}
	if err != nil {
		return rv, err
	}
	slog.InfoContext(ctx, "ack", "review_id", rv.Meta.ID, "key", rv.Meta.Key, "mode", string(mode), "findings", len(rv.Result.Findings))
	return rv, nil
}

func sign(ctx context.Context, s AckSteps, rv review.Review) error {
	min := s.Policy(rv.Meta.Repo).GateSeverity
	if blocking := rv.Result.AtOrAbove(min); len(blocking) > 0 {
		return fmt.Errorf("review %s has %d finding(s) at %s or above: fix them before acking", rv.Meta.ID, len(blocking), min)
	}
	return s.Sign(ctx, review.NewAckStatement(rv.Meta, s.Now()))
}

func ackTarget(ctx context.Context, s AckSteps, dir, id string) (review.Review, error) {
	if id != "" {
		return s.Load(id)
	}
	repo, err := s.Repo(ctx, dir)
	if err != nil {
		return review.Review{}, err
	}
	if !s.OptedIn(repo) {
		return review.Review{}, fmt.Errorf("%s has not opted in: it has no rules.md", repo)
	}
	snap, err := s.Snapshot(ctx, dir, "HEAD")
	if err != nil {
		return review.Review{}, snapshotFailed(repo, err)
	}
	rv, ok, err := s.ForKey(repo, snap.Key())
	if err == nil && !ok {
		err = fmt.Errorf("no review for %s: run vouch review first", snap.Key())
	}
	return rv, err
}
