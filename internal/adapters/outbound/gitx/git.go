// Package gitx runs git against the user's checkout (read-only) and the mirror vouch owns.
package gitx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/run"
)

type Git struct{ Timeout time.Duration }

func (g Git) out(ctx context.Context, dir string, args ...string) (string, error) {
	b, err := run.Cmd(ctx, g.Timeout, dir, nil, "git", args...)
	return strings.TrimSpace(string(b)), err
}

func (g Git) Toplevel(ctx context.Context, dir string) (string, error) {
	return g.out(ctx, dir, "rev-parse", "--show-toplevel")
}

// RemoteURL returns origin's URL; a checkout without origin gets an error that says how to add one.
func (g Git) RemoteURL(ctx context.Context, root string) (string, error) {
	url, err := g.out(ctx, root, "remote", "get-url", "origin")
	if err != nil && !errors.Is(err, run.ErrTimeout) {
		return "", errors.New("no origin remote: vouch identifies a repo by its origin (git remote add origin <url>)")
	}
	return url, err
}

func (g Git) RevParse(ctx context.Context, dir, ref string) (string, error) {
	return g.out(ctx, dir, "rev-parse", "--verify", ref+"^{commit}")
}

func (g Git) CurrentBranch(ctx context.Context, root string) (string, error) {
	return g.out(ctx, root, "rev-parse", "--abbrev-ref", "HEAD")
}

// SyncMirror creates the mirror when missing, fetches origin, brings in local branches from the checkout and the PR head ref,
// then checks out head detached so GitNexus indexes exactly what is reviewed.
func (g Git) SyncMirror(ctx context.Context, mirror, remoteURL, checkout string, pr int, head string) error {
	if _, err := os.Stat(filepath.Join(mirror, ".git")); errors.Is(err, os.ErrNotExist) {
		if err := g.cloneFromCheckout(ctx, mirror, remoteURL, checkout); err != nil {
			return err
		}
	}
	if _, err := g.out(ctx, mirror, "fetch", "--quiet", "--prune", "origin"); err != nil {
		return err
	}
	if _, err := g.out(ctx, mirror, "fetch", "--quiet", "--no-tags", checkout,
		"+refs/heads/*:refs/vouch/local/*", "+HEAD:refs/vouch/local-HEAD"); err != nil {
		return err
	}
	if pr > 0 {
		ref := "refs/pull/" + strconv.Itoa(pr) + "/head"
		if _, err := g.out(ctx, mirror, "fetch", "--quiet", "origin", "+"+ref+":refs/vouch/"+ref); err != nil {
			return err
		}
	}
	if _, err := g.RevParse(ctx, mirror, head); err != nil {
		return fmt.Errorf("head %s not reachable in mirror after fetch: %w", head, err)
	}
	_, err := g.out(ctx, mirror, "checkout", "--quiet", "--force", "--detach", head)
	return err
}

// cloneFromCheckout copies the local objects, so only what the checkout lacks comes over the network,
// then points origin and origin/HEAD at the real remote.
func (g Git) cloneFromCheckout(ctx context.Context, mirror, remoteURL, checkout string) error {
	if err := os.MkdirAll(filepath.Dir(mirror), 0o755); err != nil {
		return err
	}
	if _, err := g.out(ctx, "", "clone", "--quiet", "--no-checkout", checkout, mirror); err != nil {
		return err
	}
	if _, err := g.out(ctx, mirror, "remote", "set-url", "origin", remoteURL); err != nil {
		return err
	}
	_, err := g.out(ctx, mirror, "remote", "set-head", "origin", "--auto")
	return err
}

func (g Git) DefaultBranch(ctx context.Context, mirror string) string {
	ref, err := g.out(ctx, mirror, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		return "main"
	}
	return strings.TrimPrefix(ref, "origin/")
}

func (g Git) MergeBase(ctx context.Context, mirror, a, b string) (string, error) {
	return g.out(ctx, mirror, "merge-base", a, b)
}

// Diff pins the format HunkLines and the prompt rely on, whatever the user's git config says.
func (g Git) Diff(ctx context.Context, mirror, base, head string) (string, error) {
	b, err := run.Cmd(ctx, g.Timeout, mirror, nil, "git", "diff", "--no-color", "--no-ext-diff", "-U3",
		"--src-prefix=a/", "--dst-prefix=b/", base, head)
	return string(b), err
}

// Snapshot resolves the merge-base of base and head, and the trees a review key is built from.
func (g Git) Snapshot(ctx context.Context, dir, base, head string) (review.Snapshot, error) {
	mb, err := g.MergeBase(ctx, dir, base, head)
	if err != nil {
		return review.Snapshot{}, err
	}
	trees, err := g.out(ctx, dir, "rev-parse", head+"^{tree}", mb+"^{tree}")
	if err != nil {
		return review.Snapshot{}, err
	}
	t := strings.Fields(trees)
	return review.Snapshot{MergeBase: mb, HeadTree: t[0], BaseTree: t[1]}, nil
}
