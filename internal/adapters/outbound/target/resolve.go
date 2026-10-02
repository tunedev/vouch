// Package target turns a command-line target into a review.Target pinned to SHAs.
package target

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/tunedev/vouch/internal/adapters/outbound/github"
	"github.com/tunedev/vouch/internal/adapters/outbound/gitx"
	"github.com/tunedev/vouch/internal/core/review"
)

type Resolver struct {
	Git    gitx.Git
	GitHub github.GitHub
}

var prURL = regexp.MustCompile(`/pull/(\d+)`)

func (r Resolver) Resolve(ctx context.Context, cwd, arg string) (review.Target, error) {
	root, err := r.Git.Toplevel(ctx, cwd)
	if err != nil {
		return review.Target{}, err
	}
	url, err := r.Git.RemoteURL(ctx, root)
	if err != nil {
		return review.Target{}, err
	}
	id, err := r.Git.RepoID(ctx, root)
	if err != nil {
		return review.Target{}, err
	}
	t := review.Target{Repo: id, Checkout: root, RemoteURL: url}

	if n, ok := prNumber(arg); ok {
		return r.pr(ctx, t, strconv.Itoa(n))
	}
	switch {
	case arg == "":
		return r.implicit(ctx, t)
	case arg == "local":
		return r.local(ctx, t, 0)
	case strings.Contains(arg, "..."):
		a, b, _ := strings.Cut(arg, "...")
		t.Kind, t.Label = review.KindRange, arg
		if t.BaseSHA, err = r.Git.RevParse(ctx, root, a); err != nil {
			return t, err
		}
		t.HeadSHA, err = r.Git.RevParse(ctx, root, b)
		return t, err
	default:
		t.Kind, t.Label = review.KindBranch, arg
		if t.BaseSHA, err = r.defaultBase(ctx, root); err != nil {
			return t, err
		}
		t.HeadSHA, err = r.Git.RevParse(ctx, root, arg)
		return t, err
	}
}

func prNumber(arg string) (int, bool) {
	if m := prURL.FindStringSubmatch(arg); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n, true
	}
	n, err := strconv.Atoi(strings.TrimPrefix(arg, "#"))
	return n, err == nil && n > 0
}

func (r Resolver) pr(ctx context.Context, t review.Target, arg string) (review.Target, error) {
	pr, err := r.GitHub.PRView(ctx, t.Checkout, arg)
	if err != nil {
		return t, err
	}
	t.Kind, t.Label = review.KindPR, strconv.Itoa(pr.Number)
	t.PR, t.Title, t.Body, t.URL = pr.Number, pr.Title, pr.Body, pr.URL
	t.HeadSHA, t.BaseSHA = pr.HeadRefOid, pr.BaseRefOid
	return t, nil
}

// implicit reviews the current branch's PR when local HEAD is its head; otherwise local HEAD, keeping the PR number for posting.
func (r Resolver) implicit(ctx context.Context, t review.Target) (review.Target, error) {
	pr, err := r.GitHub.PRView(ctx, t.Checkout, "")
	if errors.Is(err, github.ErrNoPR) {
		return r.local(ctx, t, 0)
	}
	if err != nil {
		return t, err
	}
	head, err := r.Git.RevParse(ctx, t.Checkout, "HEAD")
	if err != nil {
		return t, err
	}
	if head == pr.HeadRefOid {
		return r.pr(ctx, t, strconv.Itoa(pr.Number))
	}
	return r.local(ctx, t, pr.Number)
}

func (r Resolver) local(ctx context.Context, t review.Target, pr int) (review.Target, error) {
	branch, err := r.Git.CurrentBranch(ctx, t.Checkout)
	if err != nil {
		return t, err
	}
	t.Kind, t.Label, t.PR = review.KindLocal, branch, pr
	if t.BaseSHA, err = r.defaultBase(ctx, t.Checkout); err != nil {
		return t, err
	}
	t.HeadSHA, err = r.Git.RevParse(ctx, t.Checkout, "HEAD")
	return t, err
}

// defaultBase is the checkout's origin/<default>, the base the gate also computes keys against.
func (r Resolver) defaultBase(ctx context.Context, root string) (string, error) {
	return r.Git.RevParse(ctx, root, "origin/"+r.Git.DefaultBranch(ctx, root))
}
