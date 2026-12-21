// Package githooks installs a global git hooks directory that runs vouch on commit, merge and push,
// and hands every other hook on to the repo's own .git/hooks, except the per-ref and per-index-write hooks.
package githooks

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/run"
)

const marker = "# vouch-managed"

var names = []string{
	"applypatch-msg", "pre-applypatch", "post-applypatch", "pre-commit", "pre-merge-commit",
	"prepare-commit-msg", "commit-msg", "post-commit", "pre-rebase", "post-checkout", "post-merge",
	"pre-push", "post-rewrite", "sendemail-validate",
	"push-to-checkout", "pre-auto-gc", "pre-receive", "update", "post-receive", "post-update", "proc-receive",
	"p4-changelist", "p4-prepare-changelist", "p4-post-changelist", "p4-pre-submit",
}

// skipped hooks fire once per ref or per index write, so a passthrough would slow every fetch and checkout.
var skipped = []string{"reference-transaction", "post-index-change"}

// passthrough runs the repo's own hook of the same name, with the same arguments and stdin.
const passthrough = `h="$(git rev-parse --git-common-dir)/hooks/$(basename "$0")"
[ -x "$h" ] && exec "$h" "$@"
exit 0
`

func Dir(home string) string { return filepath.Join(home, "githooks") }

// prePush hands its buffered stdin, the refs being pushed, to vouch's gate and then to the repo's own hook.
const prePush = `in="$(cat)"
feed() { [ -z "$in" ] || printf '%s\n' "$in"; }
feed | '%VOUCH%' gate --pre-push || exit 1
h="$(git rev-parse --git-common-dir)/hooks/$(basename "$0")"
[ -x "$h" ] || exit 0
feed | "$h" "$@"
`

func script(name, vouch string) string {
	s := "#!/bin/sh\n" + marker + "\n"
	switch name {
	case "post-commit", "post-merge":
		s += "'" + vouch + "' review --background >/dev/null 2>&1\n"
	case "pre-push":
		return s + strings.ReplaceAll(prePush, "%VOUCH%", vouch)
	}
	return s + passthrough
}

// Pushed is a local ref and sha a push sends.
type Pushed struct{ Ref, SHA string }

// PushedRefs reads pre-push stdin lines "<local ref> <local sha> <remote ref> <remote sha>" and returns
// the local refs to gate, skipping deletions and tags.
func PushedRefs(r io.Reader) []Pushed {
	var out []Pushed
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 4 || strings.HasPrefix(f[0], "refs/tags/") || strings.Trim(f[1], "0") == "" {
			continue
		}
		out = append(out, Pushed{Ref: f[0], SHA: f[1]})
	}
	return out
}

// PushedRevs returns the local shas of PushedRefs.
func PushedRevs(r io.Reader) []string {
	var revs []string
	for _, p := range PushedRefs(r) {
		revs = append(revs, p.SHA)
	}
	return revs
}

// Install writes the hooks into dir, removes the skipped ones, and points the global core.hooksPath at it.
// It refuses when core.hooksPath is already set to another directory, and reports whether the config changed.
func Install(ctx context.Context, timeout time.Duration, dir, vouch string) (bool, error) {
	out, _ := run.Cmd(ctx, timeout, "", nil, "git", "config", "--global", "--get", "core.hooksPath")
	cur := strings.TrimSpace(string(out))
	if cur != "" && cur != dir {
		return false, fmt.Errorf("global core.hooksPath is already %s: unset it or move those hooks into a repo first", cur)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(script(n, vouch)), 0o755); err != nil {
			return false, err
		}
	}
	for _, n := range skipped {
		if err := os.Remove(filepath.Join(dir, n)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	if cur == dir {
		return false, nil
	}
	_, err := run.Cmd(ctx, timeout, "", nil, "git", "config", "--global", "core.hooksPath", dir)
	return err == nil, err
}

// Covers reports whether repoDir's effective core.hooksPath is dir, so vouch's git hooks run there.
func Covers(ctx context.Context, timeout time.Duration, repoDir, dir string) bool {
	out, err := run.Cmd(ctx, timeout, repoDir, nil, "git", "config", "core.hooksPath")
	return err == nil && strings.TrimSpace(string(out)) == dir
}
