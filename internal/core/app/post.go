package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/core/review"
)

type PostSteps struct {
	Load         func(id string) (review.Review, error)
	PRHead       func(ctx context.Context, repo review.RepoID, pr int) (string, error)
	HunkLines    func(ctx context.Context, m review.Meta) (map[string]map[int]bool, error)
	Publisher    ports.Publisher
	SetPostedURL func(id, url string) error
}

// Post publishes review id to its PR, refusing when the PR head is no longer the reviewed head.
func Post(ctx context.Context, s PostSteps, id string, prOverride int) (string, error) {
	rv, err := s.Load(id)
	if err != nil {
		return "", err
	}
	pr := rv.Meta.PR
	if prOverride > 0 {
		pr = prOverride
	}
	if pr == 0 {
		return "", errors.New("review has no pull request: pass --pr <number>")
	}
	head, err := s.PRHead(ctx, rv.Meta.Repo, pr)
	if err != nil {
		return "", err
	}
	if head != rv.Meta.HeadSHA {
		return "", fmt.Errorf("review %s is of %.7s but PR #%d head is %.7s: push, then run vouch review again", id, rv.Meta.HeadSHA, pr, head)
	}
	lines, err := s.HunkLines(ctx, rv.Meta)
	if err != nil {
		return "", fmt.Errorf("diff lines: %w", err)
	}
	url, err := publish(ctx, s.Publisher, rv, lines, pr)
	if err != nil {
		return "", err
	}
	return url, s.SetPostedURL(id, url)
}

// publish anchors findings and observations inline; when the forge rejects the inline comments it posts them all in the body instead.
func publish(ctx context.Context, p ports.Publisher, rv review.Review, lines map[string]map[int]bool, pr int) (string, error) {
	url, err := p.Publish(ctx, BuildPublication(rv, lines, pr))
	if errors.Is(err, ports.ErrCommentsRejected) {
		return p.Publish(ctx, BuildPublication(rv, nil, pr))
	}
	return url, err
}

// BuildPublication anchors each finding and observation to its line when the line is in the diff; the rest go in the body.
func BuildPublication(rv review.Review, inDiff map[string]map[int]bool, pr int) ports.Publication {
	var body strings.Builder
	fmt.Fprintf(&body, "**vouch review** (%s %s): %s\n", rv.Meta.Reviewer, rv.Meta.Model, rv.Result.Verdict)
	p := ports.Publication{Repo: rv.Meta.Repo, PR: pr, CommitSHA: rv.Meta.HeadSHA}
	var outside []review.Finding
	for _, f := range rv.Result.Findings {
		if inDiff[f.Path][f.Line] {
			p.Comments = append(p.Comments, ports.InlineComment{Path: f.Path, Line: f.Line,
				Body: fmt.Sprintf("**%s**: %s\n\n*Evidence:* %s", f.Severity, f.Body, f.Evidence)})
			continue
		}
		outside = append(outside, f)
	}
	if len(outside) > 0 {
		body.WriteString("\n#### Findings outside the diff\n")
		for _, f := range outside {
			fmt.Fprintf(&body, "\n- **%s** `%s:%d`: %s\n  *Evidence:* %s\n", f.Severity, f.Path, f.Line, f.Body, f.Evidence)
		}
	}
	var outsideObs []review.Observation
	for _, o := range rv.Result.Observations {
		if inDiff[o.Path][o.Line] {
			p.Comments = append(p.Comments, ports.InlineComment{Path: o.Path, Line: o.Line,
				Body: fmt.Sprintf("**observation**: %s\n\n*Evidence:* %s", o.Body, o.Evidence)})
			continue
		}
		outsideObs = append(outsideObs, o)
	}
	if len(outsideObs) > 0 {
		body.WriteString("\n#### Observations outside the diff\n")
		for _, o := range outsideObs {
			fmt.Fprintf(&body, "\n- `%s:%d`: %s\n  *Evidence:* %s\n", o.Path, o.Line, o.Body, o.Evidence)
		}
	}
	p.Body = body.String()
	return p
}
