package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/tunedev/vouch/internal/core/review"
)

type Decision struct {
	Allow  bool
	Reason string
}

type GateSteps struct {
	Head    func(ctx context.Context, dir string) (review.RepoID, string, error)
	Rules   func(repo review.RepoID) (string, error)
	ForHead func(repo review.RepoID, head, slug string) (review.Review, bool, error)
	Min     review.Severity
	Enabled bool
}

// Gate allows a push only when HEAD has an archived review with nothing at or above Min.
// Outside a git repo with an origin there is nothing to gate.
func Gate(ctx context.Context, s GateSteps, dir string) Decision {
	if !s.Enabled {
		return Decision{Allow: true}
	}
	repo, head, err := s.Head(ctx, dir)
	if err != nil {
		return Decision{Allow: true}
	}
	if _, err := s.Rules(repo); err != nil {
		return Decision{Reason: "vouch: " + err.Error()}
	}
	rv, ok, err := s.ForHead(repo, head, "")
	if err != nil {
		return Decision{Reason: "vouch: " + err.Error()}
	}
	if !ok {
		return Decision{Reason: fmt.Sprintf("vouch: no review for %s: run vouch review in the background (it can take many minutes) "+
			"or ask the user to run it, check the findings with the user, then retry", head[:7])}
	}
	blocking := rv.Result.AtOrAbove(s.Min)
	if len(blocking) == 0 {
		return Decision{Allow: true}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "vouch: review %s has %d finding(s) at %s or above:\n", rv.Meta.ID, len(blocking), s.Min)
	for _, f := range blocking {
		fmt.Fprintf(&b, "- %s %s:%d: %s\n", f.Severity, f.Path, f.Line, f.Body)
	}
	b.WriteString("Fix them, commit, run vouch review, then retry.")
	return Decision{Reason: b.String()}
}
