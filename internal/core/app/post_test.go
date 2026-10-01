package app

import (
	"strings"
	"testing"

	"github.com/tunedev/vouch/internal/core/review"
)

func TestBuildPublicationMovesOutOfDiffFindings(t *testing.T) {
	rv := review.Review{
		Meta: review.Meta{HeadSHA: "abc", Repo: review.RepoID{Host: "github.com", Owner: "acme", Name: "widget"}},
		Result: review.Result{Verdict: "fix two things", Findings: []review.Finding{
			{Path: "calc.go", Line: 4, Severity: review.Major, Body: "in diff", Evidence: "e1"},
			{Path: "calc.go", Line: 90, Severity: review.Minor, Body: "outside diff", Evidence: "e2"},
		}},
	}
	p := BuildPublication(rv, map[string]map[int]bool{"calc.go": {4: true}}, 7)
	if p.PR != 7 || p.CommitSHA != "abc" || len(p.Comments) != 1 || p.Comments[0].Line != 4 {
		t.Fatalf("got %+v", p)
	}
	if !strings.Contains(p.Body, "fix two things") || !strings.Contains(p.Body, "calc.go:90") || !strings.Contains(p.Body, "outside diff") {
		t.Fatalf("body must carry verdict and the out-of-diff finding:\n%s", p.Body)
	}
}
