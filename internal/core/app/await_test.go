package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
)

type awaitWorld struct {
	rv      review.Review
	matchAt int
	polls   int
	posted  []int
}

func (w *awaitWorld) steps() AwaitSteps {
	return AwaitSteps{
		Load:   func(string) (review.Review, error) { return w.rv, nil },
		Policy: func(review.RepoID) review.Policy { return review.Policy{PostWait: 30 * time.Second} },
		PRsForHead: func(context.Context, review.RepoID, string) ([]int, error) {
			w.polls++
			if w.polls == 1 {
				return nil, errors.New("gh: timeout")
			}
			if w.matchAt > 0 && w.polls >= w.matchAt {
				return []int{7}, nil
			}
			return nil, nil
		},
		Post: func(_ context.Context, _ string, pr int) (string, error) {
			w.posted = append(w.posted, pr)
			return "u", nil
		},
		Sleep: func(context.Context, time.Duration) error { return nil },
		Every: 10 * time.Second,
	}
}

func minorReview() review.Review {
	return review.Review{Meta: review.Meta{ID: "r1", HeadSHA: "abc"},
		Result: review.Result{Findings: []review.Finding{{Path: "a.go", Line: 1, Severity: review.Minor, Body: "meh"}}}}
}

func TestAwaitPostPostsOnceThePRReachesTheHead(t *testing.T) {
	w := &awaitWorld{rv: minorReview(), matchAt: 3}
	if out, err := AwaitPost(context.Background(), w.steps(), "r1"); err != nil || out != "posted" || len(w.posted) != 1 || w.posted[0] != 7 {
		t.Fatalf("out %q err %v posted %v", out, err, w.posted)
	}
}

func TestAwaitPostGivesUpAfterTheWait(t *testing.T) {
	w := &awaitWorld{rv: minorReview()}
	out, err := AwaitPost(context.Background(), w.steps(), "r1")
	if err != nil || out != "no pr" || len(w.posted) != 0 || w.polls != 4 {
		t.Fatalf("out %q err %v posted %v polls %d (30s wait at 10s: polls at 0,10,20,30)", out, err, w.posted, w.polls)
	}
}

func TestAwaitPostSkipsPostedAndCleanReviews(t *testing.T) {
	posted := minorReview()
	posted.Meta.PostedURL = "https://x"
	for want, rv := range map[string]review.Review{"already posted": posted, "nothing to post": {Meta: review.Meta{ID: "r1"}}} {
		w := &awaitWorld{rv: rv, matchAt: 1}
		if out, err := AwaitPost(context.Background(), w.steps(), "r1"); err != nil || out != want || w.polls != 0 {
			t.Errorf("%s: out %q err %v polls %d", want, out, err, w.polls)
		}
	}
}

func TestAwaitPostSkipsAReviewAnotherPosterPublished(t *testing.T) {
	w := &awaitWorld{rv: minorReview(), matchAt: 2}
	s := w.steps()
	loads := 0
	s.Load = func(string) (review.Review, error) {
		loads++
		rv := minorReview()
		if loads > 1 {
			rv.Meta.PostedURL = "https://x"
		}
		return rv, nil
	}
	if out, err := AwaitPost(context.Background(), s, "r1"); err != nil || out != "already posted" || len(w.posted) != 0 {
		t.Fatalf("out %q err %v posted %v", out, err, w.posted)
	}
}

func TestAwaitPostPostsAReviewWithOnlyObservations(t *testing.T) {
	rv := review.Review{Meta: review.Meta{ID: "r1", HeadSHA: "abc"},
		Result: review.Result{Observations: []review.Observation{{Path: "a.go", Line: 1, Body: "watch"}}}}
	w := &awaitWorld{rv: rv, matchAt: 3}
	if out, err := AwaitPost(context.Background(), w.steps(), "r1"); err != nil || out != "posted" {
		t.Fatalf("out %q err %v", out, err)
	}
}
