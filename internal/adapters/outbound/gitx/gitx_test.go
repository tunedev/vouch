package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
)

func TestParseRepoID(t *testing.T) {
	want := review.RepoID{Host: "github.com", Owner: "acme", Name: "widget"}
	for _, u := range []string{
		"https://github.com/acme/widget.git",
		"https://github.com/acme/widget",
		"git@github.com:acme/widget.git",
		"ssh://git@github.com/acme/widget.git",
		"/tmp/x/remotes/github.com/acme/widget.git",
	} {
		got, err := ParseRepoID(u)
		if err != nil || got != want {
			t.Errorf("%s: got %+v %v", u, got, err)
		}
	}
	if _, err := ParseRepoID("widget"); err == nil {
		t.Error("want error for a url without host/owner/name")
	}
}

func TestHunkLines(t *testing.T) {
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,4 @@\n line1\n+added2\n line3\n-gone\n+added4\n" +
		"diff --git a/new.go b/new.go\n--- /dev/null\n+++ b/new.go\n@@ -0,0 +1,2 @@\n+n1\n+n2\n"
	got := HunkLines(diff)
	for _, l := range []int{1, 2, 3, 4} {
		if !got["a.go"][l] {
			t.Errorf("a.go:%d should be in diff", l)
		}
	}
	if got["a.go"][5] || !got["new.go"][2] {
		t.Errorf("got %v", got)
	}
}

func TestDiffIgnoresUserDiffConfig(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("config", "user.email", "t@t")
	git("config", "user.name", "t")
	git("config", "color.diff", "always")
	git("config", "diff.noprefix", "true")
	git("config", "diff.context", "0")
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("1\n2\n3\n4\n5\n"), 0o644)
	git("add", ".")
	git("commit", "-qm", "one")
	base := git("rev-parse", "HEAD")
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("1\n2\nthree\n4\n5\n"), 0o644)
	git("commit", "-qam", "two")

	diff, err := Git{Timeout: time.Minute}.Diff(context.Background(), dir, base, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(diff, "\x1b") || !strings.Contains(diff, "+++ b/a.go") || !strings.Contains(diff, "@@ -1,5 +1,5 @@") {
		t.Fatalf("diff must be plain, a/ b/ prefixed, 3 lines of context:\n%q", diff)
	}
}

func TestSyncMirrorClonesFromCheckoutAndTracksOrigin(t *testing.T) {
	root := t.TempDir()
	git := func(dir string, args ...string) string {
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	seed, origin, checkout, mirror := filepath.Join(root, "seed"), filepath.Join(root, "origin.git"),
		filepath.Join(root, "checkout"), filepath.Join(root, "mirror")
	git(root, "init", "-q", "-b", "main", seed)
	git(seed, "commit", "-q", "--allow-empty", "-m", "seed")
	git(root, "clone", "-q", "--bare", seed, origin)
	git(root, "clone", "-q", origin, checkout)
	git(checkout, "checkout", "-qb", "feat")
	git(checkout, "commit", "-q", "--allow-empty", "-m", "local only")
	head := git(checkout, "rev-parse", "HEAD")
	remote := "file://" + origin

	g := Git{Timeout: time.Minute}
	if err := g.SyncMirror(context.Background(), mirror, remote, checkout, 0, head); err != nil {
		t.Fatal(err)
	}
	if got := git(mirror, "remote", "get-url", "origin"); got != remote {
		t.Errorf("origin url %q, want %q", got, remote)
	}
	if got := g.DefaultBranch(context.Background(), mirror); got != "main" {
		t.Errorf("default branch %q, want main", got)
	}
	obj := filepath.Join(".git", "objects", head[:2], head[2:])
	a, errA := os.Stat(filepath.Join(checkout, obj))
	b, errB := os.Stat(filepath.Join(mirror, obj))
	if errA != nil || errB != nil || !os.SameFile(a, b) {
		t.Errorf("mirror objects must come from a local clone of the checkout: %v %v", errA, errB)
	}
}

func TestRepoIDResolvesSSHHostAliases(t *testing.T) {
	fake := t.TempDir()
	calls := filepath.Join(fake, "ssh.calls")
	os.WriteFile(filepath.Join(fake, "ssh"), []byte("#!/bin/sh\necho \"$*\" >> "+calls+"\n"+
		"[ \"$1 $2\" = \"-G github.com-personal\" ] && { echo 'user git'; echo 'hostname github.com'; echo 'port 22'; exit 0; }\n"+
		"echo \"$2\" | grep -q '^github.com$' && { echo 'hostname github.com'; exit 0; }\nexit 1\n"), 0o755)
	t.Setenv("PATH", fake+":"+os.Getenv("PATH"))
	want := review.RepoID{Host: "github.com", Owner: "qonstrue", Name: "marketplace"}

	for _, u := range []string{
		"git@github.com-personal:qonstrue/marketplace.git",
		"ssh://git@github.com-personal/qonstrue/marketplace.git",
	} {
		got, err := Git{Timeout: time.Minute}.RepoID(context.Background(), repoWithOrigin(t, u))
		if err != nil || got != want {
			t.Errorf("%s: got %+v %v", u, got, err)
		}
	}
	os.Remove(calls)
	for _, u := range []string{"https://github.com/qonstrue/marketplace.git", "/tmp/x/remotes/github.com/qonstrue/marketplace.git"} {
		got, err := Git{Timeout: time.Minute}.RepoID(context.Background(), repoWithOrigin(t, u))
		if err != nil || got != want {
			t.Errorf("%s: got %+v %v", u, got, err)
		}
	}
	if b, err := os.ReadFile(calls); err == nil {
		t.Errorf("https and path remotes must not call ssh, got calls:\n%s", b)
	}
}

func repoWithOrigin(t *testing.T, url string) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", url}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func TestSnapshotKeyFollowsCodeNotCommits(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir}, args...)...)
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(s string) { os.WriteFile(filepath.Join(dir, "f.txt"), []byte(s), 0o644) }
	git("init", "-q", "-b", "main")
	write("a\n")
	git("add", ".")
	git("commit", "-qm", "base")
	git("checkout", "-qb", "feat")
	write("a\nb\n")
	git("commit", "-qam", "feat")

	key := func() string {
		s, err := Git{Timeout: time.Minute}.Snapshot(context.Background(), dir, "main", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return s.Key()
	}
	first := key()
	if len(first) != 25 || first[12] != '-' {
		t.Fatalf("key shape: %q", first)
	}
	git("commit", "-q", "--amend", "-m", "reworded")
	if k := key(); k != first {
		t.Fatalf("message-only amend changed the key: %s -> %s", first, k)
	}
	write("a\nc\n")
	git("commit", "-qam", "change")
	if key() == first {
		t.Fatal("a code change kept the key")
	}
}

func TestRemoteURLWithoutOriginSaysHowToAddIt(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	_, err := Git{Timeout: time.Minute}.RemoteURL(context.Background(), dir)
	want := "no origin remote: vouch identifies a repo by its origin (git remote add origin <url>)"
	if err == nil || err.Error() != want {
		t.Fatalf("err %v", err)
	}
}
