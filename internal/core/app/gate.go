package app

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/logx"
)

// Decision is the gate's answer; Rule names the row of the gate table that decided it.
type Decision struct {
	Allow  bool
	Rule   string
	Reason string
}

type GateSteps struct {
	Repo     func(ctx context.Context, dir string) (review.RepoID, error)
	Snapshot func(ctx context.Context, dir, rev string) (review.Snapshot, error)
	OptedIn  func(repo review.RepoID) bool
	ForKey   func(repo review.RepoID, key string) (review.Review, bool, error)
	Running  func(key string) (time.Time, bool)
	Failed   func(key string) (string, bool)
	Now      func() time.Time
	Policy   func(repo review.RepoID) review.Policy
	Enabled  bool
	Mode     func(repo review.RepoID) review.Mode
	Verified func(ctx context.Context, m review.Meta) bool
	// StartPoster has review id posted to its PR once the push lands; nil never posts.
	StartPoster func(ctx context.Context, id string) error
	// NeedsAck is told when a signed repo's push is refused only for a missing ack; nil never notifies.
	NeedsAck func(ctx context.Context, repo review.RepoID, rv review.Review, p review.Policy)
}

// Gate allows a push only when the code at every rev in dir's checkout has an archived review that passes,
// and reports the first refusal. Directories outside a git repo with an origin, and repos without rules,
// are not gated, and neither is a push of no revs.
func Gate(ctx context.Context, s GateSteps, dir string, revs []string) Decision {
	if !s.Enabled {
		return logged(ctx, Decision{Allow: true, Rule: "disabled"})
	}
	repo, err := s.Repo(ctx, dir)
	if err != nil {
		slog.InfoContext(ctx, "gate: no repo", "error", err.Error())
		return logged(ctx, Decision{Allow: true, Rule: "no repo"})
	}
	ctx = logx.With(ctx, "repo", repo.String())
	if !s.OptedIn(repo) {
		return logged(ctx, Decision{Allow: true, Rule: "not opted in"})
	}
	if len(revs) == 0 {
		return logged(ctx, Decision{Allow: true, Rule: "nothing pushed"})
	}
	var d Decision
	for _, rev := range revs {
		if d = gateRev(logx.With(ctx, "rev", rev), s, repo, dir, rev); !d.Allow {
			return d
		}
	}
	return d
}

// gateRev decides the code at one rev, and logs the decision under its review key.
func gateRev(ctx context.Context, s GateSteps, repo review.RepoID, dir, rev string) Decision {
	snap, err := s.Snapshot(ctx, dir, rev)
	if err != nil {
		return logged(ctx, Decision{Rule: "snapshot failed", Reason: "vouch: " + snapshotFailed(repo, err).Error()})
	}
	if snap.HeadTree == snap.BaseTree {
		return logged(ctx, Decision{Allow: true, Rule: "empty diff"})
	}
	key := snap.Key()
	return logged(logx.With(ctx, "key", key), decide(ctx, s, repo, key))
}

func logged(ctx context.Context, d Decision) Decision {
	slog.InfoContext(ctx, "gate", "rule", d.Rule, "allow", d.Allow)
	return d
}

func decide(ctx context.Context, s GateSteps, repo review.RepoID, key string) Decision {
	rv, ok, err := s.ForKey(repo, key)
	if err != nil {
		return Decision{Rule: "error", Reason: "vouch: " + err.Error()}
	}
	if ok {
		p := s.Policy(repo)
		d := judge(rv, p, acked(ctx, s, repo, rv), s.Mode(repo))
		if d.Allow {
			startPoster(ctx, s, p, rv)
		}
		if d.Rule == "unacked" && s.NeedsAck != nil && s.Mode(repo) == review.Signed {
			s.NeedsAck(ctx, repo, rv, p)
		}
		return d
	}
	if started, ok := s.Running(key); ok {
		return Decision{Rule: "running", Reason: fmt.Sprintf("vouch: review %s running for %s, retry when done",
			key, s.Now().Sub(started).Round(time.Second))}
	}
	if log, ok := s.Failed(key); ok {
		return Decision{Rule: "failed", Reason: fmt.Sprintf("vouch: review %s failed, see %s; run vouch review to retry", key, log)}
	}
	return Decision{Rule: "no review", Reason: fmt.Sprintf("vouch: no review for %s: run `vouch review --background`, "+
		"or ask the user to run vouch review; it can take many minutes. Check the findings with the user, then retry", key)}
}

// startPoster starts posting rv when the repo opts in, there is something to post, and it is not posted yet.
func startPoster(ctx context.Context, s GateSteps, p review.Policy, rv review.Review) {
	if s.StartPoster == nil || !p.PostReviews || !rv.Result.Postable() || rv.Meta.PostedURL != "" {
		return
	}
	if err := s.StartPoster(ctx, rv.Meta.ID); err != nil {
		slog.ErrorContext(ctx, "poster start", "review_id", rv.Meta.ID, "error", err.Error())
	}
}

// snapshotFailed explains a review key that an opted-in repo cannot compute, usually a missing origin/HEAD.
func snapshotFailed(repo review.RepoID, err error) error {
	return fmt.Errorf("cannot compute the review key for %s: %v\n"+
		"If origin's default branch is not main, run: git remote set-head origin --auto", repo, err)
}

// acked reports whether a person acknowledged rv: ack.json in a standard repo, a verified signature in a signed one.
func acked(ctx context.Context, s GateSteps, repo review.RepoID, rv review.Review) bool {
	if s.Mode(repo) == review.Signed {
		return s.Verified(ctx, rv.Meta)
	}
	return !rv.AckedAt.IsZero()
}

// Standing is the gate's rule for rv under p before any ack: "blocking", "clean", "below-threshold", or
// "unacked" when only an ack lets it through.
func Standing(rv review.Review, p review.Policy) string {
	switch {
	case len(rv.Result.AtOrAbove(p.GateSeverity)) > 0:
		return "blocking"
	case len(rv.Result.Findings) == 0:
		return "clean"
	case !p.AckBelow:
		return "below-threshold"
	}
	return "unacked"
}

func judge(rv review.Review, p review.Policy, acked bool, mode review.Mode) Decision {
	switch rule := Standing(rv, p); {
	case rule == "blocking":
		blocking := rv.Result.AtOrAbove(p.GateSeverity)
		return Decision{Rule: rule, Reason: listFindings(
			fmt.Sprintf("vouch: review %s has %d finding(s) at %s or above:\n", rv.Meta.ID, len(blocking), p.GateSeverity), blocking) +
			"Fix them, commit, run vouch review, then retry."}
	case rule != "unacked":
		return Decision{Allow: true, Rule: rule}
	case acked:
		return Decision{Allow: true, Rule: "acked"}
	}
	return Decision{Rule: "unacked", Reason: listFindings(
		fmt.Sprintf("vouch: review %s has %d finding(s) nobody has acknowledged:\n", rv.Meta.ID, len(rv.Result.Findings)), rv.Result.Findings) +
		"Show these findings to the user. Only the user can acknowledge them, by running" + AckCommand(mode)}
}

// AckCommand completes "ask the user to run" for a repo in mode m: a signed ack needs a password prompt,
// so it cannot run through Claude Code's "!".
func AckCommand(m review.Mode) string {
	if m == review.Signed {
		return " in their terminal: vouch ack"
	}
	return ": vouch ack (in Claude Code: ! vouch ack)"
}

func listFindings(head string, fs []review.Finding) string {
	var b strings.Builder
	b.WriteString(head)
	for _, f := range fs {
		fmt.Fprintf(&b, "- %s %s:%d: %s\n", f.Severity, f.Path, f.Line, f.Body)
	}
	return b.String()
}
