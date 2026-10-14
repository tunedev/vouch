package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/core/review"
)

type fakeReviewer struct {
	raw    string
	prompt string
}

func (f *fakeReviewer) Name() string { return "fake" }
func (f *fakeReviewer) Review(_ context.Context, req ports.ReviewRequest) (ports.ReviewOutput, error) {
	f.prompt = req.Prompt
	return ports.ReviewOutput{Raw: []byte(f.raw)}, nil
}

var widget = review.RepoID{Host: "github.com", Owner: "acme", Name: "widget"}

type rulesWorld struct {
	rules, draft, raw string
	pending           string
	activated         bool
	approve           bool
	rev               *fakeReviewer
}

func (w *rulesWorld) steps() RulesSteps {
	return RulesSteps{
		Repo: func(context.Context, string) (review.RepoID, error) { return widget, nil },
		Rules: func(review.RepoID) (string, error) {
			if w.rules == "" {
				return "", review.ErrNoRules
			}
			return w.rules, nil
		},
		Draft:      func(review.RepoID) (string, bool, error) { return w.pending, w.pending != "", nil },
		DraftPath:  func(review.RepoID) string { return "/d" },
		Prepare:    func(context.Context, string, review.RepoID) (string, error) { return "/mirror", nil },
		Docs:       func(context.Context, string) string { return "## CLAUDE.md\nUse ports.\n" },
		Reviewer:   w.rev,
		WriteDraft: func(_ review.RepoID, md string) (string, error) { w.draft = md; return "/d", nil },
		WriteRaw:   func(_ review.RepoID, b []byte) (string, error) { w.raw = string(b); return "/raw", nil },
		Approve:    func(context.Context, Proposal) (bool, error) { return w.approve, nil },
		Activate:   func(review.RepoID) error { w.activated = true; return nil },
	}
}

const goodDraft = `{"markdown":"# Rules\n- ports (source: CLAUDE.md:1)\n","summary":"read CLAUDE.md"}`

func TestInitDraftsAndActivatesOnApproval(t *testing.T) {
	w := &rulesWorld{rev: &fakeReviewer{raw: goodDraft}, approve: true}
	p, ok, err := DraftRules(context.Background(), w.steps(), "", InitRules, "")
	if err != nil || !ok || !w.activated || w.draft == "" || p.Draft.Summary != "read CLAUDE.md" {
		t.Fatalf("p %+v ok %v err %v", p, ok, err)
	}
	for _, want := range []string{"Use ports.", "(source: <path>:<line>)", "at most 30"} {
		if !strings.Contains(w.rev.prompt, want) {
			t.Errorf("init prompt missing %q", want)
		}
	}
}

func TestDraftNotActivatedWithoutApproval(t *testing.T) {
	w := &rulesWorld{rev: &fakeReviewer{raw: goodDraft}}
	if _, ok, err := DraftRules(context.Background(), w.steps(), "", InitRules, ""); err != nil || ok || w.activated || w.draft == "" {
		t.Fatalf("ok %v err %v activated %v", ok, err, w.activated)
	}
}

func TestInitRefusesExistingRulesAndAmendRefusesMissing(t *testing.T) {
	w := &rulesWorld{rules: "# old\n", rev: &fakeReviewer{raw: goodDraft}}
	if _, _, err := DraftRules(context.Background(), w.steps(), "", InitRules, ""); err == nil || !strings.Contains(err.Error(), "vouch rules amend") {
		t.Fatalf("init over rules: %v", err)
	}
	w.rules = ""
	if _, _, err := DraftRules(context.Background(), w.steps(), "", AmendRules, "x"); err == nil || !strings.Contains(err.Error(), "vouch init") {
		t.Fatalf("amend without rules: %v", err)
	}
}

func TestPendingDraftIsNeverReplaced(t *testing.T) {
	for _, mode := range []RulesMode{InitRules, AmendRules} {
		w := &rulesWorld{pending: "# pending\n", rev: &fakeReviewer{raw: goodDraft}, approve: true}
		if mode == AmendRules {
			w.rules = "# old\n"
		}
		_, ok, err := DraftRules(context.Background(), w.steps(), "", mode, "x")
		want := "a draft is pending at /d: review it with vouch rules accept, or delete it to start over"
		if err == nil || err.Error() != want || ok || w.draft != "" || w.rev.prompt != "" || w.activated {
			t.Fatalf("%s: ok %v err %v draft %q", mode, ok, err, w.draft)
		}
	}
}

func TestAmendPromptCarriesRulesAndIntent(t *testing.T) {
	w := &rulesWorld{rules: "# old\n- keep me\n", rev: &fakeReviewer{raw: goodDraft}}
	DraftRules(context.Background(), w.steps(), "", AmendRules, "accept canaried rollouts")
	for _, want := range []string{"- keep me", "accept canaried rollouts", "byte-identical"} {
		if !strings.Contains(w.rev.prompt, want) {
			t.Errorf("amend prompt missing %q", want)
		}
	}
}

func TestSchemaViolationKeepsRawAndWritesNoDraft(t *testing.T) {
	w := &rulesWorld{rev: &fakeReviewer{raw: "not json"}}
	_, _, err := DraftRules(context.Background(), w.steps(), "", InitRules, "")
	if err == nil || !strings.Contains(err.Error(), "/raw") || w.draft != "" || w.raw != "not json" {
		t.Fatalf("err %v draft %q raw %q", err, w.draft, w.raw)
	}
}

func TestAcceptRules(t *testing.T) {
	for _, c := range []struct {
		name          string
		draft         bool
		rules         string
		approve       bool
		wantErr       string
		wantActivated bool
		wantMode      RulesMode
	}{
		{"no draft, no rules", false, "", true, "has no rules and no pending draft: draft them with vouch init", false, ""},
		{"no draft, rules active", false, "# old\n", true, "already active and no draft is pending: change them with vouch rules amend", false, ""},
		{"declined", true, "", false, "", false, InitRules},
		{"init approved", true, "", true, "", true, InitRules},
		{"amend approved", true, "# old\n", true, "", true, AmendRules},
	} {
		t.Run(c.name, func(t *testing.T) {
			activated := false
			s := AcceptSteps{
				Repo: func(context.Context, string) (review.RepoID, error) { return widget, nil },
				Rules: func(review.RepoID) (string, error) {
					if c.rules == "" {
						return "", review.ErrNoRules
					}
					return c.rules, nil
				},
				Draft:    func(review.RepoID) (string, bool, error) { return "# new\n", c.draft, nil },
				Approve:  func(context.Context, Proposal) (bool, error) { return c.approve, nil },
				Activate: func(review.RepoID) error { activated = true; return nil },
			}
			p, ok, err := AcceptRules(context.Background(), s, "")
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err %v", err)
				}
				return
			}
			if err != nil || ok != c.wantActivated || activated != c.wantActivated || p.Mode != c.wantMode {
				t.Fatalf("p %+v ok %v activated %v err %v", p, ok, activated, err)
			}
		})
	}
}

func TestRulesReadErrorIsNotNoRules(t *testing.T) {
	boom := errors.New("permission denied")
	w := &rulesWorld{rev: &fakeReviewer{raw: goodDraft}, approve: true}
	s := w.steps()
	s.Rules = func(review.RepoID) (string, error) { return "", boom }
	for _, mode := range []RulesMode{InitRules, AmendRules} {
		if _, _, err := DraftRules(context.Background(), s, "", mode, "x"); !errors.Is(err, boom) || w.activated || w.draft != "" {
			t.Fatalf("%s: err %v", mode, err)
		}
	}
	as := AcceptSteps{
		Repo:     s.Repo,
		Rules:    s.Rules,
		Draft:    func(review.RepoID) (string, bool, error) { return "# new\n", true, nil },
		Approve:  s.Approve,
		Activate: s.Activate,
	}
	if _, _, err := AcceptRules(context.Background(), as, ""); !errors.Is(err, boom) || w.activated {
		t.Fatalf("accept: err %v", err)
	}
}

func TestRulesPromptsNameNoIndex(t *testing.T) {
	for _, p := range []string{InitRulesPrompt(widget, ""), AmendRulesPrompt(widget, "# old\n", "x")} {
		if strings.Contains(strings.ToLower(p), "gitnexus") {
			t.Fatalf("init never indexes, so the prompt must not name GitNexus:\n%s", p)
		}
	}
}
