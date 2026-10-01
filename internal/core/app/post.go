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
	HunkLines    func(ctx context.Context, m review.Meta) (map[string]map[int]bool, error)
	Publisher    ports.Publisher
	SetPostedURL func(id, url string) error
}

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
	lines, err := s.HunkLines(ctx, rv.Meta)
	if err != nil {
		return "", fmt.Errorf("diff lines: %w", err)
	}
	url, err := s.Publisher.Publish(ctx, BuildPublication(rv, lines, pr))
	if err != nil {
		return "", err
	}
	return url, s.SetPostedURL(id, url)
}

// BuildPublication anchors each finding to its line when the line is in the diff; the rest go in the body.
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
	p.Body = body.String()
	return p
}
