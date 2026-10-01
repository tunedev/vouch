package gitx

import (
	"testing"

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
