package app

import (
	"context"
	"strings"
	"testing"

	"github.com/tunedev/vouch/internal/core/review"
)

func TestGateNoReviewSaysHowToRunIt(t *testing.T) {
	s := GateSteps{
		Head: func(context.Context, string) (review.RepoID, string, error) {
			return review.RepoID{}, "abcdef0123", nil
		},
		Rules:   func(review.RepoID) (string, error) { return "", nil },
		ForHead: func(review.RepoID, string, string) (review.Review, bool, error) { return review.Review{}, false, nil },
		Enabled: true,
	}
	d := Gate(context.Background(), s, "")
	for _, want := range []string{"no review for abcdef0", "run vouch review", "background", "many minutes", "ask the user to run it", "check the findings with the user"} {
		if d.Allow || !strings.Contains(d.Reason, want) {
			t.Errorf("reason missing %q: %s", want, d.Reason)
		}
	}
}
