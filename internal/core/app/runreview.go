// Package app holds the vouch use cases, composed from steps injected at the composition root.
package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/core/review"
)

var ErrInvalidOutput = errors.New("reviewer output failed schema validation")

type ReviewSteps struct {
	Resolve     func(ctx context.Context, cwd, arg string) (review.Target, error)
	Cached      func(repo review.RepoID, head, slug string) (review.Review, bool, error)
	Previous    func(repo review.RepoID, slug, excludeHead string) (review.Review, bool, error)
	Rules       func(repo review.RepoID) (string, error)
	Prepare     func(ctx context.Context, t review.Target) (review.Target, string, error) // returns target with base + merge-base, and the mirror dir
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
	t, err := s.Resolve(ctx, cwd, arg)
	if err != nil {
		return review.Review{}, false, fmt.Errorf("resolve target: %w", err)
	}
	if !refresh {
		if rv, ok, err := s.Cached(t.Repo, t.HeadSHA, t.Slug()); err != nil || ok {
			return rv, ok, err
		}
	}
	rules, err := s.Rules(t.Repo)
	if err != nil {
		return review.Review{}, false, err
	}
	t, mirror, err := s.Prepare(ctx, t)
	if err != nil {
		return review.Review{}, false, fmt.Errorf("prepare mirror: %w", err)
	}
	if err := s.EnsureIndex(ctx, t, mirror); err != nil {
		return review.Review{}, false, fmt.Errorf("index: %w", err)
	}
	diff, err := s.Diff(ctx, t, mirror)
	if err != nil {
		return review.Review{}, false, fmt.Errorf("diff: %w", err)
	}
	prompt := BuildPrompt(PromptInput{Target: t, Rules: rules, Diff: diff, Facts: s.Facts(ctx, t, mirror), Previous: previous(s, t)})

	started := s.Now()
	out, err := reviewWithRetry(ctx, s, ports.ReviewRequest{Prompt: prompt, WorkDir: mirror, Schema: review.Schema})
	if err != nil {
		return review.Review{}, false, err
	}
	meta := newMeta(t, s.Reviewer.Name(), out, started, s.Now())
	result, err := review.ParseResult(out.Raw)
	if err != nil {
		dir, saveErr := s.SaveInvalid(meta, prompt, out.Raw)
		return review.Review{}, false, errors.Join(fmt.Errorf("%w (raw output in %s): %v", ErrInvalidOutput, dir, err), saveErr)
	}
	rv := review.Review{Meta: meta, Result: result, Markdown: review.Render(meta, result), Prompt: prompt}
	_, err = s.Save(rv)
	return rv, false, err
}

func previous(s ReviewSteps, t review.Target) string {
	rv, ok, _ := s.Previous(t.Repo, t.Slug(), t.HeadSHA)
	if !ok {
		return ""
	}
	return rv.Markdown
}

func reviewWithRetry(ctx context.Context, s ReviewSteps, req ports.ReviewRequest) (ports.ReviewOutput, error) {
	var err error
	for attempt := 0; attempt <= s.Retries; attempt++ {
		var out ports.ReviewOutput
		out, err = s.Reviewer.Review(ctx, req)
		if err == nil || !errors.Is(err, ports.ErrTransient) {
			return out, err
		}
	}
	return ports.ReviewOutput{}, fmt.Errorf("reviewer failed after %d attempt(s): %w", s.Retries+1, err)
}

func newMeta(t review.Target, reviewer string, out ports.ReviewOutput, started, finished time.Time) review.Meta {
	return review.Meta{
		ID: review.NewID(started, t.Slug(), t.HeadSHA), Repo: t.Repo, Kind: t.Kind, Label: t.Label, Slug: t.Slug(),
		PR: t.PR, BaseSHA: t.BaseSHA, HeadSHA: t.HeadSHA, MergeBase: t.MergeBase,
		Reviewer: reviewer, ReviewerVersion: out.Version, Model: out.Model,
		StartedAt: started, DurationMS: finished.Sub(started).Milliseconds(),
	}
}
