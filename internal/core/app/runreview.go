// Package app holds the vouch use cases, composed from steps injected at the composition root.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/logx"
)

var ErrInvalidOutput = errors.New("reviewer output failed schema validation")

type ReviewSteps struct {
	Resolve     func(ctx context.Context, cwd, arg string) (review.Target, error)
	Snapshot    func(ctx context.Context, dir, base, head string) (review.Snapshot, error)
	Cached      func(repo review.RepoID, key string) (review.Review, bool, error)
	Previous    func(repo review.RepoID, slug, excludeHead string) (review.Review, bool, error)
	Rules       func(repo review.RepoID) (string, error)
	Prepare     func(ctx context.Context, t review.Target) (review.Target, string, error) // syncs the mirror; returns the target with its default branch, and the mirror dir
	EnsureIndex func(ctx context.Context, t review.Target, mirror string) error
	Facts       func(ctx context.Context, t review.Target, mirror string) string
	Diff        func(ctx context.Context, t review.Target, mirror string) (string, error)
	Save        func(rv review.Review) (string, error)
	SaveInvalid func(m review.Meta, prompt string, raw []byte) (string, error)
	Reviewer    ports.Reviewer
	Retries     int
	Now         func() time.Time
}

func RunReview(ctx context.Context, s ReviewSteps, cwd, arg string, refresh bool) (review.Review, bool, error) {
	var t review.Target
	if err := step(ctx, "resolve", func() (err error) { t, err = s.Resolve(ctx, cwd, arg); return }); err != nil {
		return review.Review{}, false, fmt.Errorf("resolve target: %w", err)
	}
	ctx = logx.With(ctx, "repo", t.Repo.String(), "kind", string(t.Kind), "slug", t.Slug(), "head_sha", t.HeadSHA)
	key, ok := checkoutKey(ctx, s, t)
	if ok {
		ctx = logx.With(ctx, "key", key)
	}
	if ok && !refresh {
		rv, hit, err := s.Cached(t.Repo, key)
		slog.InfoContext(ctx, "cache lookup", "hit", hit)
		if err != nil || hit {
			return rv, hit, err
		}
	}
	rules, err := s.Rules(t.Repo)
	if err != nil {
		return review.Review{}, false, err
	}
	var mirror string
	if err := step(ctx, "prepare", func() (err error) { t, mirror, err = s.Prepare(ctx, t); return }); err != nil {
		return review.Review{}, false, fmt.Errorf("prepare mirror: %w", err)
	}
	var snap review.Snapshot
	if err := step(ctx, "snapshot", func() (err error) { snap, err = s.Snapshot(ctx, mirror, t.BaseSHA, t.HeadSHA); return }); err != nil {
		return review.Review{}, false, fmt.Errorf("snapshot: %w", err)
	}
	t.MergeBase = snap.MergeBase
	ctx = logx.With(ctx, "base_sha", t.BaseSHA, "merge_base", t.MergeBase, "key", snap.Key())
	if err := step(ctx, "index", func() error { return s.EnsureIndex(ctx, t, mirror) }); err != nil {
		return review.Review{}, false, fmt.Errorf("index: %w", err)
	}
	var diff, facts string
	if err := step(ctx, "diff", func() (err error) { diff, err = s.Diff(ctx, t, mirror); return }); err != nil {
		return review.Review{}, false, fmt.Errorf("diff: %w", err)
	}
	step(ctx, "facts", func() error { facts = s.Facts(ctx, t, mirror); return nil })
	prompt := BuildPrompt(PromptInput{Target: t, Rules: rules, Diff: diff, Facts: facts, Previous: previous(s, t)})

	started := s.Now()
	id := review.NewID(started, t.Slug(), t.HeadSHA)
	ctx = logx.With(ctx, "review_id", id, "reviewer", s.Reviewer.Name())
	var out ports.ReviewOutput
	if err := step(ctx, "review", func() (err error) {
		out, err = retryReview(ctx, s.Reviewer, s.Retries, ports.ReviewRequest{Prompt: prompt, WorkDir: mirror, Schema: review.Schema})
		return
	}); err != nil {
		return review.Review{}, false, err
	}
	meta := newMeta(t, snap, id, s.Reviewer.Name(), out, started, s.Now())
	meta.RulesHash = review.RulesHash(rules)
	var result review.Result
	if err := step(ctx, "parse", func() (err error) { result, err = review.ParseResult(out.Raw); return }); err != nil {
		dir, saveErr := s.SaveInvalid(meta, prompt, out.Raw)
		return review.Review{}, false, errors.Join(fmt.Errorf("%w (raw output in %s): %v", ErrInvalidOutput, dir, err), saveErr)
	}
	rv := review.Review{Meta: meta, Result: result, Markdown: review.Render(meta, result), Prompt: prompt}
	err = step(ctx, "save", func() (err error) { _, err = s.Save(rv); return })
	return rv, false, err
}

func previous(s ReviewSteps, t review.Target) string {
	rv, ok, _ := s.Previous(t.Repo, t.Slug(), t.HeadSHA)
	if !ok {
		return ""
	}
	return rv.Markdown
}

func retryReview(ctx context.Context, r ports.Reviewer, retries int, req ports.ReviewRequest) (ports.ReviewOutput, error) {
	var err error
	for attempt := 0; attempt <= retries; attempt++ {
		var out ports.ReviewOutput
		out, err = r.Review(ctx, req)
		if err == nil || !errors.Is(err, ports.ErrTransient) {
			return out, err
		}
		if attempt < retries {
			slog.WarnContext(ctx, "reviewer retry", "attempt", attempt+1, "error", err.Error())
		}
	}
	return ports.ReviewOutput{}, fmt.Errorf("reviewer failed after %d attempt(s): %w", retries+1, err)
}

func newMeta(t review.Target, snap review.Snapshot, id, reviewer string, out ports.ReviewOutput, started, finished time.Time) review.Meta {
	return review.Meta{
		ID: id, Repo: t.Repo, Kind: t.Kind, Label: t.Label, Slug: t.Slug(),
		PR: t.PR, BaseSHA: t.BaseSHA, HeadSHA: t.HeadSHA, MergeBase: t.MergeBase,
		Key: snap.Key(), HeadTree: snap.HeadTree, BaseTree: snap.BaseTree,
		Reviewer: reviewer, ReviewerVersion: out.Version, Model: out.Model,
		StartedAt: started, DurationMS: finished.Sub(started).Milliseconds(),
	}
}

// checkoutKey is the review key computed in the checkout. A key the checkout cannot compute, such as for
// a PR head that was never fetched locally, is reported unavailable, so the archive is not consulted.
func checkoutKey(ctx context.Context, s ReviewSteps, t review.Target) (string, bool) {
	snap, err := s.Snapshot(ctx, t.Checkout, t.BaseSHA, t.HeadSHA)
	if err != nil {
		slog.WarnContext(ctx, "cache key unavailable", "error", err.Error())
		return "", false
	}
	return snap.Key(), true
}
