package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
)

var repo = review.RepoID{Host: "github.com", Owner: "acme", Name: "widget"}

func rv(id, slug, head string, at time.Time) review.Review {
	m := review.Meta{ID: id, Repo: repo, Slug: slug, HeadSHA: head, Key: "key-" + head, StartedAt: at}
	r := review.Result{Verdict: "ok"}
	return review.Review{Meta: m, Result: r, Markdown: review.Render(m, r), Prompt: "p"}
}

func TestSaveLoadAndLookups(t *testing.T) {
	s := Store{Home: t.TempDir()}
	t0 := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	for _, r := range []review.Review{
		rv("r1", "pr7", "aaa", t0),
		rv("r2", "pr7", "bbb", t0.Add(time.Hour)),
		rv("r3", "local-x", "bbb", t0.Add(2*time.Hour)),
	} {
		dir, err := s.Save(r)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"review.json", "review.md", "prompt.md", "meta.json"} {
			if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
				t.Fatalf("missing %s", f)
			}
		}
	}
	if _, err := s.Save(rv("r1", "pr7", "aaa", t0)); err == nil {
		t.Fatal("saving an existing id must fail: reviews are immutable")
	}

	got, ok, _ := s.ForKey(repo, "key-bbb")
	if !ok || got.Meta.ID != "r3" {
		t.Fatalf("ForKey: want newest r3, got %v %v", got.Meta.ID, ok)
	}
	if _, ok, _ := s.ForKey(repo, "key-zzz"); ok {
		t.Fatal("ForKey matched an unknown key")
	}
	got, ok, _ = s.Previous(repo, "pr7", "bbb")
	if !ok || got.Meta.ID != "r1" {
		t.Fatalf("Previous: got %v", got.Meta.ID)
	}
	if err := s.SetPostedURL("r2", "https://x"); err != nil {
		t.Fatal(err)
	}
	loaded, err := s.Load("r2")
	if err != nil || loaded.Meta.PostedURL != "https://x" || loaded.Result.Verdict != "ok" {
		t.Fatalf("Load: %+v %v", loaded.Meta, err)
	}
	list, _ := s.List(repo)
	if len(list) != 3 || list[0].ID != "r3" {
		t.Fatalf("List newest first: %+v", list)
	}
}

func TestRulesMissingNamesPath(t *testing.T) {
	s := Store{Home: t.TempDir()}
	_, err := s.Rules(repo)
	if err == nil || !strings.Contains(err.Error(), s.RulesPath(repo)) {
		t.Fatalf("want error naming %s, got %v", s.RulesPath(repo), err)
	}
}

func TestRepoStateRoundTrip(t *testing.T) {
	s := Store{Home: t.TempDir()}
	want := RepoState{Checkout: "/c", DefaultBranch: "main", IndexPath: "/m/.gitnexus", IndexedCommit: "abc"}
	if err := s.WriteState(repo, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReadState(repo)
	if err != nil || got != want {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestAckIsLoadedWithTheReview(t *testing.T) {
	s := Store{Home: t.TempDir()}
	t0 := time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	s.Save(rv("r1", "local-x", "aaa", t0))
	if got, _ := s.Load("r1"); !got.AckedAt.IsZero() {
		t.Fatal("a new review is not acknowledged")
	}
	if err := s.Ack("r1", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, ok, _ := s.ForKey(repo, "key-aaa")
	if !ok || !got.AckedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("ForKey after ack: %v %v", got.AckedAt, ok)
	}
}

func TestModeDefaultsToStandardAndPersists(t *testing.T) {
	s := Store{Home: t.TempDir()}
	if got := s.Mode(repo); got != review.Standard {
		t.Fatalf("default mode %q", got)
	}
	if err := s.SetMode(repo, review.Signed); err != nil {
		t.Fatal(err)
	}
	if got := s.Mode(repo); got != review.Signed {
		t.Fatalf("mode after SetMode %q", got)
	}
}

func TestWriteIndexKeepsMode(t *testing.T) {
	s := Store{Home: t.TempDir()}
	s.SetMode(repo, review.Signed)
	if err := s.WriteIndex(repo, "/c", "main", "/m/.gitnexus", "abc"); err != nil {
		t.Fatal(err)
	}
	st, _ := s.ReadState(repo)
	if st.Mode != "signed" || st.IndexedCommit != "abc" || st.Checkout != "/c" {
		t.Fatalf("state %+v", st)
	}
}

func TestModeFailsClosedOnUnreadableState(t *testing.T) {
	s := Store{Home: t.TempDir()}
	if err := os.MkdirAll(s.RepoDir(repo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.RepoDir(repo), "repo.toml"), []byte("mode = = ["), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := s.Mode(repo); got != review.Signed {
		t.Fatalf("unparseable state gave %q, want signed", got)
	}
}

func TestDraftLifecycle(t *testing.T) {
	s := Store{Home: t.TempDir()}
	if _, ok, _ := s.Draft(repo); ok {
		t.Fatal("no draft yet")
	}
	if err := s.AcceptDraft(repo); err == nil || !strings.Contains(err.Error(), "no pending draft") {
		t.Fatalf("accept without draft: %v", err)
	}
	path, err := s.WriteDraft(repo, "# Rules\n")
	if err != nil || path != s.DraftPath(repo) {
		t.Fatalf("WriteDraft: %q %v", path, err)
	}
	if md, ok, _ := s.Draft(repo); !ok || md != "# Rules\n" {
		t.Fatalf("Draft: %q %v", md, ok)
	}
	if _, err := s.Rules(repo); err == nil {
		t.Fatal("a draft must not count as rules")
	}
	if err := s.AcceptDraft(repo); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Rules(repo); err != nil || got != "# Rules\n" {
		t.Fatalf("Rules after accept: %q %v", got, err)
	}
	if _, ok, _ := s.Draft(repo); ok {
		t.Fatal("draft must be gone after accept")
	}
	raw, err := s.WriteRulesRaw(repo, []byte("garbage"))
	if b, _ := os.ReadFile(raw); err != nil || string(b) != "garbage" {
		t.Fatalf("WriteRulesRaw: %q %v", b, err)
	}
}

func withObservations(r review.Review, bodies ...string) review.Review {
	for _, b := range bodies {
		r.Result.Observations = append(r.Result.Observations, review.Observation{Path: "a.go", Line: 2, Body: b, Evidence: "e"})
	}
	return r
}

func TestSaveAppendsObservationsToTheRunningList(t *testing.T) {
	s := Store{Home: t.TempDir()}
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	for _, r := range []review.Review{
		withObservations(rv("r1", "pr7", "aaaaaaaa1", t0), "watch the retry"),
		withObservations(rv("r2", "pr7", "bbbbbbbb2", t0.Add(time.Hour)), "tables left in the shared db"),
		rv("r3", "pr7", "ccccccccc3", t0.Add(2*time.Hour)),
	} {
		if _, err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(s.ObservationsPath(repo))
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{"watch the retry", "tables left in the shared db", "a.go:2", "pr7"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Index(got, "r1") > strings.Index(got, "r2") || strings.Contains(got, "r3") {
		t.Errorf("want r1 then r2 and no r3:\n%s", got)
	}
}

func TestLoadReadsReviewWithoutObservations(t *testing.T) {
	s := Store{Home: t.TempDir()}
	dir, err := s.Save(rv("r1", "pr7", "aaa", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "review.json"), []byte(`{"verdict":"ok","findings":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load("r1")
	if err != nil || got.Result.Observations != nil {
		t.Fatalf("got %+v %v", got.Result, err)
	}
}

func TestLoadRefusesAnIDThatIsNotAReviewID(t *testing.T) {
	s := Store{Home: t.TempDir()}
	if _, err := s.Save(rv("r1", "pr7", "aaa", time.Now())); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(s.Home, "x")
	os.MkdirAll(outside, 0o755)
	os.WriteFile(filepath.Join(outside, "meta.json"), []byte(`{"id":"x"}`), 0o644)
	os.WriteFile(filepath.Join(outside, "review.json"), []byte(`{"verdict":"ok","findings":[]}`), 0o644)
	for _, id := range []string{"*", "r?", "[r]1", "../../../../../x"} {
		if _, err := s.Load(id); err == nil || !strings.Contains(err.Error(), "not a review id") {
			t.Fatalf("Load(%q): %v", id, err)
		}
	}
}
