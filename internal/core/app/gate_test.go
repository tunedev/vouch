package app

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
)

var head = []string{"HEAD"}

func gateWith(rv review.Review, found bool) GateSteps {
	return GateSteps{
		Repo: func(context.Context, string) (review.RepoID, error) { return review.RepoID{}, nil },
		Snapshot: func(context.Context, string, string) (review.Snapshot, error) {
			return review.Snapshot{HeadTree: strings.Repeat("a", 40), BaseTree: strings.Repeat("b", 40)}, nil
		},
		OptedIn:  func(review.RepoID) bool { return true },
		ForKey:   func(review.RepoID, string) (review.Review, bool, error) { return rv, found, nil },
		Running:  func(string) (time.Time, bool) { return time.Time{}, false },
		Failed:   func(string) (string, bool) { return "", false },
		Now:      time.Now,
		Policy:   func(review.RepoID) review.Policy { return review.Policy{GateSeverity: review.Blocker, AckBelow: true} },
		Enabled:  true,
		Mode:     func(review.RepoID) review.Mode { return review.Standard },
		Verified: func(context.Context, review.Meta) bool { return false },
	}
}

func TestGateNoReviewSaysHowToRunIt(t *testing.T) {
	d := Gate(context.Background(), gateWith(review.Review{}, false), "", head)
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
	if d := Gate(context.Background(), s, "", head); !d.Allow {
		t.Fatalf("an archived clean review must decide: %+v", d)
	}
}

func TestGateAllowsRepoNotOptedIn(t *testing.T) {
	s := gateWith(review.Review{}, false)
	s.OptedIn = func(review.RepoID) bool { return false }
	if d := Gate(context.Background(), s, "", head); !d.Allow || d.Rule != "not opted in" {
		t.Fatalf("%+v", d)
	}
}

func TestGateNeedsAckForNonBlockingFindings(t *testing.T) {
	rv := review.Review{Meta: review.Meta{ID: "r1"}, Result: review.Result{Findings: []review.Finding{
		{Path: "a.go", Line: 3, Severity: review.Minor, Body: "meh"}}}}
	d := Gate(context.Background(), gateWith(rv, true), "", head)
	for _, want := range []string{"meh", "Only the user can acknowledge", "Show these findings to the user. Only the user can acknowledge them, by running: vouch ack (in Claude Code: ! vouch ack)"} {
		if d.Allow || d.Rule != "unacked" || !strings.Contains(d.Reason, want) {
			t.Errorf("unacked: missing %q: %+v", want, d)
		}
	}
	rv.AckedAt = time.Now()
	if d := Gate(context.Background(), gateWith(rv, true), "", head); !d.Allow || d.Rule != "acked" {
		t.Fatalf("acked: %+v", d)
	}
	rv.Result.Findings[0].Severity = review.Blocker
	if d := Gate(context.Background(), gateWith(rv, true), "", head); d.Allow {
		t.Fatal("an ack must not clear a blocker")
	}
}

func TestGateRefusesWhenAnyRevIsUnreviewed(t *testing.T) {
	s := gateWith(review.Review{}, false)
	s.Snapshot = func(_ context.Context, _, rev string) (review.Snapshot, error) {
		return review.Snapshot{HeadTree: strings.Repeat(rev, 40), BaseTree: strings.Repeat("0", 40)}, nil
	}
	s.ForKey = func(_ review.RepoID, key string) (review.Review, bool, error) {
		return review.Review{}, key[0] == 'a', nil
	}
	if d := Gate(context.Background(), s, "", []string{"a", "b"}); d.Allow || !strings.Contains(d.Reason, "no review for bbbbbbbbbbbb") {
		t.Fatalf("%+v", d)
	}
	if d := Gate(context.Background(), s, "", []string{"a"}); !d.Allow {
		t.Fatalf("%+v", d)
	}
}

func TestSignedRepoTrustsOnlyVerifiedAcks(t *testing.T) {
	rv := review.Review{Meta: review.Meta{ID: "r1"}, Result: review.Result{Findings: []review.Finding{
		{Path: "a.go", Line: 3, Severity: review.Minor, Body: "meh"}}}, AckedAt: time.Now()}
	s := gateWith(rv, true)
	s.Mode = func(review.RepoID) review.Mode { return review.Signed }
	d := Gate(context.Background(), s, "", []string{"HEAD"})
	if d.Allow || !strings.Contains(d.Reason, "by running in their terminal: vouch ack") || strings.Contains(d.Reason, "! vouch ack") {
		t.Fatalf("ack.json must not count in a signed repo, and the wording must be the terminal one: %+v", d)
	}
	s.Verified = func(context.Context, review.Meta) bool { return true }
	if d := Gate(context.Background(), s, "", []string{"HEAD"}); !d.Allow || d.Rule != "acked" {
		t.Fatalf("verified ack must allow: %+v", d)
	}
}

func TestGateBelowThresholdPassesWithoutAck(t *testing.T) {
	rv := review.Review{Meta: review.Meta{ID: "r1"}, Result: review.Result{Findings: []review.Finding{
		{Path: "a.go", Line: 3, Severity: review.Minor, Body: "meh"}}}}
	s := gateWith(rv, true)
	s.Policy = func(review.RepoID) review.Policy { return review.Policy{GateSeverity: review.Major, AckBelow: false} }
	if d := Gate(context.Background(), s, "", head); !d.Allow || d.Rule != "below-threshold" {
		t.Fatalf("minor under major: %+v", d)
	}
	rv.Result.Findings[0].Severity = review.Major
	s.ForKey = func(review.RepoID, string) (review.Review, bool, error) { return rv, true, nil }
	if d := Gate(context.Background(), s, "", head); d.Allow || d.Rule != "blocking" || !strings.Contains(d.Reason, "at major or above") {
		t.Fatalf("major at major: %+v", d)
	}
}

func TestGateObservationsNeverNeedAnAck(t *testing.T) {
	rv := review.Review{Meta: review.Meta{ID: "r1"}, Result: review.Result{Observations: []review.Observation{
		{Path: "a.go", Line: 3, Body: "watch the retry"}}}}
	if d := Gate(context.Background(), gateWith(rv, true), "", head); !d.Allow || d.Rule != "clean" {
		t.Fatalf("observations must not gate: %+v", d)
	}
}

func TestGateStartsPosterOnlyWhenWorthIt(t *testing.T) {
	minor := []review.Finding{{Path: "a.go", Line: 3, Severity: review.Minor, Body: "meh"}}
	obs := []review.Observation{{Path: "a.go", Line: 3, Body: "watch"}}
	for _, c := range []struct {
		name         string
		post         bool
		findings     []review.Finding
		observations []review.Observation
		posted       string
		nilStep      bool
		want         []string
	}{
		{"opted in", true, minor, nil, "", false, []string{"r1"}},
		{"observations only", true, nil, obs, "", false, []string{"r1"}},
		{"not opted in", false, minor, nil, "", false, nil},
		{"clean", true, nil, nil, "", false, nil},
		{"already posted", true, minor, nil, "https://x", false, nil},
		{"no poster step", true, minor, nil, "", true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rv := review.Review{Meta: review.Meta{ID: "r1", PostedURL: c.posted},
				Result: review.Result{Findings: c.findings, Observations: c.observations}}
			s := gateWith(rv, true)
			s.Policy = func(review.RepoID) review.Policy {
				return review.Policy{GateSeverity: review.Major, AckBelow: false, PostReviews: c.post}
			}
			var started []string
			s.StartPoster = func(_ context.Context, id string) error { started = append(started, id); return nil }
			if c.nilStep {
				s.StartPoster = nil
			}
			if d := Gate(context.Background(), s, "", head); !d.Allow {
				t.Fatalf("%+v", d)
			}
			if !slices.Equal(started, c.want) {
				t.Fatalf("started %v want %v", started, c.want)
			}
		})
	}
}

func TestGateAsksForAnAckOnceInASignedRepo(t *testing.T) {
	minor := review.Finding{Path: "a.go", Line: 3, Severity: review.Minor, Body: "meh"}
	for _, c := range []struct {
		name     string
		mode     review.Mode
		findings []review.Finding
		acked    bool
		want     int
	}{
		{"signed and unacked", review.Signed, []review.Finding{minor}, false, 1},
		{"standard", review.Standard, []review.Finding{minor}, false, 0},
		{"blocking", review.Signed, []review.Finding{{Severity: review.Blocker, Body: "bad"}}, false, 0},
		{"clean", review.Signed, nil, false, 0},
		{"acked", review.Signed, []review.Finding{minor}, true, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			rv := review.Review{Meta: review.Meta{ID: "r1"}, Result: review.Result{Findings: c.findings}}
			s := gateWith(rv, true)
			s.Mode = func(review.RepoID) review.Mode { return c.mode }
			s.Verified = func(context.Context, review.Meta) bool { return c.acked }
			var asked []string
			s.NeedsAck = func(_ context.Context, _ review.RepoID, rv review.Review, _ review.Policy) {
				asked = append(asked, rv.Meta.ID)
			}
			Gate(context.Background(), s, "", head)
			if len(asked) != c.want {
				t.Fatalf("asked %v, want %d", asked, c.want)
			}
		})
	}
}
