package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/logx"
)

type RulesMode string

const (
	InitRules  RulesMode = "init"
	AmendRules RulesMode = "amend"
)

// Proposal is a rules draft awaiting the person's decision.
type Proposal struct {
	Repo      review.RepoID
	Mode      RulesMode
	Current   string
	DraftPath string
	Draft     review.RulesDraft
}

type RulesSteps struct {
	Repo       func(ctx context.Context, dir string) (review.RepoID, error)
	Rules      func(repo review.RepoID) (string, error)
	Draft      func(repo review.RepoID) (string, bool, error)
	DraftPath  func(repo review.RepoID) string
	Prepare    func(ctx context.Context, dir string, repo review.RepoID) (string, error)
	Docs       func(ctx context.Context, mirror string) string
	Reviewer   ports.Reviewer
	Retries    int
	WriteDraft func(repo review.RepoID, markdown string) (string, error)
	WriteRaw   func(repo review.RepoID, raw []byte) (string, error)
	Approve    func(ctx context.Context, p Proposal) (bool, error)
	Activate   func(repo review.RepoID) error
}

// DraftRules has the reviewer draft rules.md (init) or change it (amend), writes the draft, and activates it
// only when Approve says so. It refuses while a draft is pending. It reports whether the draft was activated.
func DraftRules(ctx context.Context, s RulesSteps, dir string, mode RulesMode, intent string) (Proposal, bool, error) {
	repo, err := s.Repo(ctx, dir)
	if err != nil {
		return Proposal{}, false, err
	}
	ctx = logx.With(ctx, "repo", repo.String(), "rules_mode", string(mode))
	current, rulesErr := s.Rules(repo)
	hasRules := rulesErr == nil
	if rulesErr != nil && !errors.Is(rulesErr, review.ErrNoRules) {
		return Proposal{}, false, rulesErr
	}
	switch {
	case mode == InitRules && hasRules:
		return Proposal{}, false, fmt.Errorf("%s already has rules: change them with vouch rules amend", repo)
	case mode == AmendRules && !hasRules:
		return Proposal{}, false, fmt.Errorf("%s has no rules yet: draft them with vouch init", repo)
	}
	if _, pending, err := s.Draft(repo); err != nil {
		return Proposal{}, false, err
	} else if pending {
		return Proposal{}, false, fmt.Errorf("a draft is pending at %s: review it with vouch rules accept, or delete it to start over", s.DraftPath(repo))
	}
	var mirror string
	if err := step(ctx, "prepare", func() (err error) { mirror, err = s.Prepare(ctx, dir, repo); return }); err != nil {
		return Proposal{}, false, fmt.Errorf("prepare mirror: %w", err)
	}
	prompt := AmendRulesPrompt(repo, current, intent)
	if mode == InitRules {
		prompt = InitRulesPrompt(repo, s.Docs(ctx, mirror))
	}
	var out ports.ReviewOutput
	if err := step(ctx, "draft", func() (err error) {
		out, err = retryReview(ctx, s.Reviewer, s.Retries, ports.ReviewRequest{Prompt: prompt, WorkDir: mirror, Schema: review.RulesSchema})
		return
	}); err != nil {
		return Proposal{}, false, err
	}
	draft, err := review.ParseRulesDraft(out.Raw)
	if err != nil {
		path, writeErr := s.WriteRaw(repo, out.Raw)
		return Proposal{}, false, errors.Join(fmt.Errorf("%w (raw output in %s)", err, path), writeErr)
	}
	path, err := s.WriteDraft(repo, draft.Markdown)
	if err != nil {
		return Proposal{}, false, err
	}
	p := Proposal{Repo: repo, Mode: mode, Current: current, DraftPath: path, Draft: draft}
	return decideRules(ctx, p, s.Approve, s.Activate)
}

// decideRules asks the person about p and activates it on approval.
func decideRules(ctx context.Context, p Proposal, approve func(context.Context, Proposal) (bool, error),
	activate func(review.RepoID) error) (Proposal, bool, error) {
	ok, err := approve(ctx, p)
	if err != nil || !ok {
		return p, false, err
	}
	if err := activate(p.Repo); err != nil {
		return p, false, err
	}
	slog.InfoContext(ctx, "rules activated", "repo", p.Repo.String(), "mode", string(p.Mode))
	return p, true, nil
}

type AcceptSteps struct {
	Repo     func(ctx context.Context, dir string) (review.RepoID, error)
	Rules    func(repo review.RepoID) (string, error)
	Draft    func(repo review.RepoID) (string, bool, error)
	Approve  func(ctx context.Context, p Proposal) (bool, error)
	Activate func(repo review.RepoID) error
}

// AcceptRules activates the repo's pending draft once the person approves it.
func AcceptRules(ctx context.Context, s AcceptSteps, dir string) (Proposal, bool, error) {
	repo, err := s.Repo(ctx, dir)
	if err != nil {
		return Proposal{}, false, err
	}
	current, err := s.Rules(repo)
	mode := AmendRules
	if errors.Is(err, review.ErrNoRules) {
		mode = InitRules
	} else if err != nil {
		return Proposal{}, false, err
	}
	md, ok, err := s.Draft(repo)
	if err != nil {
		return Proposal{}, false, err
	}
	switch {
	case !ok && mode == AmendRules:
		return Proposal{}, false, fmt.Errorf("%s's rules are already active and no draft is pending: change them with vouch rules amend", repo)
	case !ok:
		return Proposal{}, false, fmt.Errorf("%s has no rules and no pending draft: draft them with vouch init", repo)
	}
	return decideRules(ctx, Proposal{Repo: repo, Mode: mode, Current: current, Draft: review.RulesDraft{Markdown: md}}, s.Approve, s.Activate)
}
