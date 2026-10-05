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
	activated         bool
	approve           bool
	rev               *fakeReviewer
}

func (w *rulesWorld) steps() RulesSteps {
	return RulesSteps{
		Repo: func(context.Context, string) (review.RepoID, error) { return widget, nil },
		Rules: func(review.RepoID) (string, error) {
			if w.rules == "" {
				return "", errors.New("no rules")
			}
			return w.rules, nil
		},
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
