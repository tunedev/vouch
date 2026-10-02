package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
)

func gateWith(rv review.Review, found bool) GateSteps {
	return GateSteps{
		Snapshot: func(context.Context, string) (review.RepoID, review.Snapshot, error) {
			return review.RepoID{}, review.Snapshot{HeadTree: strings.Repeat("a", 40), BaseTree: strings.Repeat("b", 40)}, nil
		},
		OptedIn: func(review.RepoID) bool { return true },
		ForKey:  func(review.RepoID, string) (review.Review, bool, error) { return rv, found, nil },
		Running: func(string) (time.Time, bool) { return time.Time{}, false },
		Failed:  func(string) (string, bool) { return "", false },
		Now:     time.Now,
		Min:     review.Blocker,
		Enabled: true,
	}
}

func TestGateNoReviewSaysHowToRunIt(t *testing.T) {
	d := Gate(context.Background(), gateWith(review.Review{}, false), "")
	for _, want := range []string{"no review for aaaaaaaaaaaa-bbbbbbbbbbbb", "vouch review --background", "many minutes",
		"ask the user", "Check the findings with the user"} {
		if d.Allow || !strings.Contains(d.Reason, want) {
			t.Errorf("reason missing %q: %s", want, d.Reason)
		}
	}
}

func TestGateArchivedReviewWinsOverRunningLock(t *testing.T) {
	s := gateWith(review.Review{}, true)
	s.Running = func(string) (time.Time, bool) { return time.Now(), true }
	if d := Gate(context.Background(), s, ""); !d.Allow {
		t.Fatalf("an archived clean review must decide: %+v", d)
	}
}

func TestGateAllowsRepoNotOptedIn(t *testing.T) {
	s := gateWith(review.Review{}, false)
	s.OptedIn = func(review.RepoID) bool { return false }
	if d := Gate(context.Background(), s, ""); !d.Allow || d.Rule != "not opted in" {
		t.Fatalf("%+v", d)
	}
}
