package app

import (
	"context"
	"strings"
	"testing"

	"github.com/tunedev/vouch/internal/core/review"
)

func TestGateNoReviewSaysHowToRunIt(t *testing.T) {
	s := GateSteps{
		Snapshot: func(context.Context, string) (review.RepoID, review.Snapshot, error) {
			return review.RepoID{}, review.Snapshot{HeadTree: strings.Repeat("a", 40), BaseTree: strings.Repeat("b", 40)}, nil
		},
		Rules:   func(review.RepoID) (string, error) { return "", nil },
		ForKey:  func(review.RepoID, string) (review.Review, bool, error) { return review.Review{}, false, nil },
		Enabled: true,
	}
	d := Gate(context.Background(), s, "")
	for _, want := range []string{"no review for aaaaaaaaaaaa-bbbbbbbbbbbb", "run vouch review", "background", "many minutes", "ask the user to run it", "check the findings with the user"} {
		if d.Allow || !strings.Contains(d.Reason, want) {
			t.Errorf("reason missing %q: %s", want, d.Reason)
		}
	}
}
