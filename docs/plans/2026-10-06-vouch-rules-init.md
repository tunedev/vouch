# vouch init and rules amend Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `vouch init` and `vouch rules amend "<intent>"` draft a repo's `rules.md` with the configured reviewer, and only the person activates a draft (editor plus `[y/N]` on a terminal, or `vouch rules accept`).

**Architecture:** One core use case, `app.DraftRules`, composed of injected steps (repo, current rules, mirror sync, agent docs, reviewer, draft write, approve, activate), plus `app.AcceptRules`. The reviewer is the existing `ports.Reviewer`, run with a new embedded schema. Approval (editor, diff, prompt, no-terminal message) is a CLI adapter in `cmd/vouch/approve.go`. The Claude hook denies `vouch rules accept`.

**Tech Stack:** Go 1.27 stdlib, existing adapters (`gitx`, `store`, `codex`/`claude` reviewers, `hook`), `git diff --no-index`, `$EDITOR`, `script` (util-linux) for terminal e2e tests.

**Spec:** `docs/specs/2026-10-06-vouch-rules-init-design.md`

## Global Constraints

- Go 1.27; module `github.com/tunedev/vouch`; one binary `cmd/vouch`.
- Files: `~/.vouch/repos/<host>/<owner>/<repo>/rules.md` (active), `rules.md.draft` (pending), `rules.raw.txt` (schema-violating reviewer output).
- Reviewer schema: `{"markdown": string, "summary": string}`, both required, no other fields.
- Init prompt: at most 30 rules, each ending with `(source: <path>:<line>)`, nothing the repo does not state or clearly practise, grouped by topic.
- Amend: whole new file, unrelated rules byte-identical.
- Approval question text: `Activate these rules? [y/N]`. Only `y` (or `Y`) activates.
- No-terminal message: `review it, then run in your terminal: vouch rules accept`.
- `vouch rules accept` requires a terminal; without one it fails with `run it in your terminal: vouch rules accept`.
- The Claude PreToolUse hook denies `vouch rules accept`; `vouch init` and `vouch rules amend` are allowed.
- A draft is never read by the gate or reviews; accepting renames it over `rules.md`.
- internal/core imports no adapter, `os`, or `os/exec`. No emojis. Comments describe current behaviour only. `go test ./...` green before every commit.

## Review Focus

1. **`vouch init` in a repo whose mirror does not exist yet** (first contact): the mirror must be created by the sync, not fail. Pinned in Task 2 (`TestInitDraftsWithoutTerminal`, fresh world).
2. **A reviewer that returns an empty or whitespace `markdown`**: no draft, clear error. Pinned in Task 1 (`TestParseRulesDraft`).
3. **Two vouch runs touching the mirror at once** (a background review while `init` syncs): `init` takes the repo review lock. Pinned in Task 2 by using `exclusive` (reviewed, not separately tested).
4. **Answer anything but `y`** (empty line, `yes`, EOF): nothing activates, the draft stays. Pinned in Task 3 (`TestAmendOnTerminal`, answer `n`) and Task 2 (`TestAcceptOnTerminal` EOF case).
5. **Agent tries `vouch rules accept`** via a wrapper (`env vouch rules accept`): denied like `vouch ack`. Pinned in Task 3 (`TestClassify` rows).

---

## File Structure

```
internal/core/review/rules.go            NEW  RulesSchema (embedded), RulesDraft, ParseRulesDraft
internal/core/review/rules_schema.json   NEW
internal/core/review/rules_test.go       NEW
internal/core/app/rules.go               NEW  RulesMode, Proposal, RulesSteps, DraftRules, AcceptSteps, AcceptRules
internal/core/app/rulesprompt.go         NEW  InitRulesPrompt, AmendRulesPrompt
internal/core/app/rules_test.go          NEW
internal/core/app/runreview.go           MOD  retry helper takes (reviewer, retries)
internal/adapters/outbound/store/store.go MOD Draft, WriteDraft, WriteRulesRaw, AcceptDraft
internal/adapters/inbound/hook/hook.go   MOD  RulesAccept action
cmd/vouch/approve.go                     NEW  terminal(), draftApprove, acceptApprove, editor, ask, diff
cmd/vouch/main.go                        MOD  init, rules {amend,accept,edit}; hook denial
cmd/vouch/wire.go                        MOD  rulesSteps, acceptSteps, agentDocs
cmd/vouch/e2e_test.go                    MOD  init/rules tests
README.md                                MOD  "Opt a repo in" uses vouch init
```

---

### Task 1: Core use case, prompts, schema and store

**Files:**
- Create: `internal/core/review/rules.go`, `internal/core/review/rules_schema.json`, `internal/core/review/rules_test.go`, `internal/core/app/rules.go`, `internal/core/app/rulesprompt.go`, `internal/core/app/rules_test.go`
- Modify: `internal/core/app/runreview.go`, `internal/adapters/outbound/store/store.go`, `internal/adapters/outbound/store/store_test.go`

**Interfaces:**
- Produces:
  - `review.RulesSchema []byte`; `review.RulesDraft{Markdown, Summary string}`; `review.ParseRulesDraft(raw []byte) (RulesDraft, error)`
  - `app.RulesMode` with `app.InitRules = "init"`, `app.AmendRules = "amend"`
  - `app.Proposal{Repo review.RepoID; Mode RulesMode; Current string; DraftPath string; Draft review.RulesDraft}`
  - `app.RulesSteps{Repo func(ctx, dir string) (review.RepoID, error); Rules func(review.RepoID) (string, error); Prepare func(ctx context.Context, dir string, repo review.RepoID) (string, error); Docs func(ctx context.Context, mirror string) string; Reviewer ports.Reviewer; Retries int; WriteDraft func(review.RepoID, string) (string, error); WriteRaw func(review.RepoID, []byte) (string, error); Approve func(context.Context, Proposal) (bool, error); Activate func(review.RepoID) error}`
  - `app.DraftRules(ctx context.Context, s RulesSteps, dir string, mode RulesMode, intent string) (Proposal, bool, error)` (bool = activated)
  - `app.AcceptSteps{Repo; Rules; Draft func(review.RepoID) (string, bool, error); Approve func(context.Context, Proposal) (bool, error); Activate func(review.RepoID) error}`
  - `app.AcceptRules(ctx context.Context, s AcceptSteps, dir string) (Proposal, bool, error)`
  - `app.InitRulesPrompt(repo review.RepoID, docs string) string`, `app.AmendRulesPrompt(repo review.RepoID, current, intent string) string`
  - `(store.Store).Draft(r review.RepoID) (string, bool, error)`, `.WriteDraft(r review.RepoID, md string) (string, error)`, `.WriteRulesRaw(r review.RepoID, raw []byte) (string, error)`, `.AcceptDraft(r review.RepoID) error`, `.DraftPath(r review.RepoID) string`
  - internal: `retryReview(ctx context.Context, r ports.Reviewer, retries int, req ports.ReviewRequest) (ports.ReviewOutput, error)` replaces `reviewWithRetry`

- [ ] **Step 1: Schema and parse (test first)**

`internal/core/review/rules_test.go`:

```go
package review

import "testing"

func TestParseRulesDraft(t *testing.T) {
	d, err := ParseRulesDraft([]byte(`{"markdown":"# Rules\n- one (source: a.go:1)\n","summary":"read a.go"}`))
	if err != nil || d.Summary != "read a.go" || d.Markdown == "" {
		t.Fatalf("valid draft: %+v %v", d, err)
	}
	for name, raw := range map[string]string{
		"empty markdown": `{"markdown":"  \n","summary":"s"}`,
		"missing field":  `{"markdown":"x"}`,
		"extra field":    `{"markdown":"x","summary":"s","rules":[]}`,
		"not json":       `rules: x`,
	} {
		if _, err := ParseRulesDraft([]byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
```

Run: `go test ./internal/core/review/ -run TestParseRulesDraft` - Expected: FAIL, `undefined: ParseRulesDraft`.

`internal/core/review/rules_schema.json`:

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["markdown", "summary"],
  "properties": {
    "markdown": { "type": "string" },
    "summary": { "type": "string" }
  }
}
```

`internal/core/review/rules.go`:

```go
package review

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

//go:embed rules_schema.json
var RulesSchema []byte

// RulesDraft is a reviewer's proposed rules.md and its account of what it did.
type RulesDraft struct {
	Markdown string `json:"markdown"`
	Summary  string `json:"summary"`
}

// ParseRulesDraft decodes reviewer output and rejects anything outside the rules schema or an empty draft.
func ParseRulesDraft(raw []byte) (RulesDraft, error) {
	var d RulesDraft
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return d, fmt.Errorf("rules draft is not valid json: %w", err)
	}
	var present map[string]json.RawMessage
	json.Unmarshal(raw, &present)
	for _, k := range []string{"markdown", "summary"} {
		if _, ok := present[k]; !ok {
			return d, fmt.Errorf("rules draft has no %s", k)
		}
	}
	if strings.TrimSpace(d.Markdown) == "" {
		return d, errors.New("rules draft is empty")
	}
	return d, nil
}
```

Run: `go test ./internal/core/review/` - Expected: PASS.

- [ ] **Step 2: Store draft files (test first)**

Append to `internal/adapters/outbound/store/store_test.go`:

```go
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
```

Run: `go test ./internal/adapters/outbound/store/ -run TestDraftLifecycle` - Expected: FAIL to compile, `s.Draft undefined`.

Append to `store.go`:

```go
func (s Store) DraftPath(r review.RepoID) string { return s.RulesPath(r) + ".draft" }

// Draft returns the pending rules draft, if there is one.
func (s Store) Draft(r review.RepoID) (string, bool, error) {
	b, err := os.ReadFile(s.DraftPath(r))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	return string(b), err == nil, err
}

func (s Store) WriteDraft(r review.RepoID, md string) (string, error) {
	if err := os.MkdirAll(s.RepoDir(r), 0o755); err != nil {
		return "", err
	}
	return s.DraftPath(r), os.WriteFile(s.DraftPath(r), []byte(md), 0o644)
}

// WriteRulesRaw keeps reviewer output that failed the rules schema, for inspection.
func (s Store) WriteRulesRaw(r review.RepoID, raw []byte) (string, error) {
	path := filepath.Join(s.RepoDir(r), "rules.raw.txt")
	if err := os.MkdirAll(s.RepoDir(r), 0o755); err != nil {
		return path, err
	}
	return path, os.WriteFile(path, raw, 0o644)
}

// AcceptDraft makes the pending draft the repo's rules.
func (s Store) AcceptDraft(r review.RepoID) error {
	err := os.Rename(s.DraftPath(r), s.RulesPath(r))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no pending draft for %s: run vouch init or vouch rules amend", r)
	}
	return err
}
```

Run: `go test ./internal/adapters/outbound/store/` - Expected: PASS.

- [ ] **Step 3: Prompts and use case (test first)**

`internal/core/app/rules_test.go`:

```go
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
```

Run: `go test ./internal/core/app/ -run 'Rules|Draft|Amend|Schema'` - Expected: FAIL to compile, `undefined: DraftRules`.

- [ ] **Step 4: Implement**

In `internal/core/app/runreview.go`, replace `reviewWithRetry` with:

```go
func retryReview(ctx context.Context, r ports.Reviewer, retries int, req ports.ReviewRequest) (ports.ReviewOutput, error) {
	var err error
	for attempt := 0; attempt <= retries; attempt++ {
		var out ports.ReviewOutput
		out, err = r.Review(ctx, req)
		if err == nil || !errors.Is(err, ports.ErrTransient) {
			return out, err
		}
		if attempt < retries {
			slog.WarnContext(ctx, "reviewer retry", "attempt", attempt+1, "error", err.Error())
		}
	}
	return ports.ReviewOutput{}, fmt.Errorf("reviewer failed after %d attempt(s): %w", retries+1, err)
}
```

and change its call in `RunReview` to `retryReview(ctx, s.Reviewer, s.Retries, ports.ReviewRequest{...})` (same request).

`internal/core/app/rulesprompt.go`:

```go
package app

import (
	"fmt"
	"strings"

	"github.com/tunedev/vouch/internal/core/review"
)

func rulesHeader(b *strings.Builder, title string, repo review.RepoID) {
	fmt.Fprintf(b, "# %s: %s\n\n", title, repo)
	fmt.Fprintf(b, "You are in a read-only checkout of this repository. GitNexus alias: %s; "+
		"you may run the gitnexus CLI read-only to see module boundaries.\n\n", repo.Alias())
}

// InitRulesPrompt asks the reviewer to draft rules.md from what the repository says about itself.
func InitRulesPrompt(repo review.RepoID, docs string) string {
	var b strings.Builder
	rulesHeader(&b, "Draft review rules", repo)
	b.WriteString(`You are drafting the rules vouch will apply when it reviews every change to this repository.

Read what the repository says about itself: the agent docs below, the README, contributing docs,
linter, formatter and CI configuration, and the test layout.

Write rules that:
- can be checked against a diff;
- each end with (source: <path>:<line>) naming where the repository states or practises it;
- include nothing the repository does not state or clearly practise;
- are grouped under short topic headings;
- number at most 30.

Return JSON with "markdown" (the whole rules.md) and "summary" (one paragraph: what you read and how many rules you wrote).

## Agent docs
`)
	if strings.TrimSpace(docs) == "" {
		docs = "(none found)\n"
	}
	b.WriteString(docs)
	return b.String()
}

// AmendRulesPrompt asks the reviewer for the smallest change to rules.md that expresses the person's intent.
func AmendRulesPrompt(repo review.RepoID, current, intent string) string {
	var b strings.Builder
	rulesHeader(&b, "Amend review rules", repo)
	fmt.Fprintf(&b, "The person wants this change to the rules:\n\n%s\n\n", strings.TrimSpace(intent))
	b.WriteString(`Return JSON with "markdown" (the whole new rules.md) and "summary" (what changed, in one or two sentences).
Change as little as possible: every rule unrelated to the change stays byte-identical.
A new or changed rule ends with (source: person's request) unless the repository itself states it.

## Current rules.md
`)
	b.WriteString(current)
	return b.String()
}
```

`internal/core/app/rules.go`:

```go
package app

import (
	"context"
	"fmt"

	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/logx"
)

type RulesMode string

const (
	InitRules  RulesMode = "init"
	AmendRules RulesMode = "amend"
)

// Proposal is a rules draft awaiting the person's decision.
type Proposal struct {
	Repo      review.RepoID
	Mode      RulesMode
	Current   string
	DraftPath string
	Draft     review.RulesDraft
}

type RulesSteps struct {
	Repo       func(ctx context.Context, dir string) (review.RepoID, error)
	Rules      func(repo review.RepoID) (string, error)
	Prepare    func(ctx context.Context, dir string, repo review.RepoID) (string, error)
	Docs       func(ctx context.Context, mirror string) string
	Reviewer   ports.Reviewer
	Retries    int
	WriteDraft func(repo review.RepoID, markdown string) (string, error)
	WriteRaw   func(repo review.RepoID, raw []byte) (string, error)
	Approve    func(ctx context.Context, p Proposal) (bool, error)
	Activate   func(repo review.RepoID) error
}

// DraftRules has the reviewer draft rules.md (init) or change it (amend), writes the draft, and activates it
// only when Approve says so. It reports whether the draft was activated.
func DraftRules(ctx context.Context, s RulesSteps, dir string, mode RulesMode, intent string) (Proposal, bool, error) {
	repo, err := s.Repo(ctx, dir)
	if err != nil {
		return Proposal{}, false, err
	}
	ctx = logx.With(ctx, "repo", repo.String(), "rules_mode", string(mode))
	current, rulesErr := s.Rules(repo)
	switch {
	case mode == InitRules && rulesErr == nil:
		return Proposal{}, false, fmt.Errorf("%s already has rules: change them with vouch rules amend", repo)
	case mode == AmendRules && rulesErr != nil:
		return Proposal{}, false, fmt.Errorf("%s has no rules yet: draft them with vouch init", repo)
	}
	var mirror string
	if err := step(ctx, "prepare", func() (err error) { mirror, err = s.Prepare(ctx, dir, repo); return }); err != nil {
		return Proposal{}, false, fmt.Errorf("prepare mirror: %w", err)
	}
	prompt := AmendRulesPrompt(repo, current, intent)
	if mode == InitRules {
		prompt = InitRulesPrompt(repo, s.Docs(ctx, mirror))
	}
	var out ports.ReviewOutput
	if err := step(ctx, "draft", func() (err error) {
		out, err = retryReview(ctx, s.Reviewer, s.Retries, ports.ReviewRequest{Prompt: prompt, WorkDir: mirror, Schema: review.RulesSchema})
		return
	}); err != nil {
		return Proposal{}, false, err
	}
	draft, err := review.ParseRulesDraft(out.Raw)
	if err != nil {
		path, _ := s.WriteRaw(repo, out.Raw)
		return Proposal{}, false, fmt.Errorf("%w (raw output in %s)", err, path)
	}
	path, err := s.WriteDraft(repo, draft.Markdown)
	if err != nil {
		return Proposal{}, false, err
	}
	p := Proposal{Repo: repo, Mode: mode, Current: current, DraftPath: path, Draft: draft}
	return decide(ctx, p, s.Approve, s.Activate)
}
```

Add, in the same file:

```go
// decide asks the person about p and activates it on approval.
func decide(ctx context.Context, p Proposal, approve func(context.Context, Proposal) (bool, error),
	activate func(review.RepoID) error) (Proposal, bool, error) {
	ok, err := approve(ctx, p)
	if err != nil || !ok {
		return p, false, err
	}
	if err := activate(p.Repo); err != nil {
		return p, false, err
	}
	slog.InfoContext(ctx, "rules activated", "repo", p.Repo.String(), "mode", string(p.Mode))
	return p, true, nil
}

type AcceptSteps struct {
	Repo     func(ctx context.Context, dir string) (review.RepoID, error)
	Rules    func(repo review.RepoID) (string, error)
	Draft    func(repo review.RepoID) (string, bool, error)
	Approve  func(ctx context.Context, p Proposal) (bool, error)
	Activate func(repo review.RepoID) error
}

// AcceptRules activates the repo's pending draft once the person approves it.
func AcceptRules(ctx context.Context, s AcceptSteps, dir string) (Proposal, bool, error) {
	repo, err := s.Repo(ctx, dir)
	if err != nil {
		return Proposal{}, false, err
	}
	md, ok, err := s.Draft(repo)
	if err != nil {
		return Proposal{}, false, err
	}
	if !ok {
		return Proposal{}, false, fmt.Errorf("no pending draft for %s: run vouch init or vouch rules amend", repo)
	}
	current, _ := s.Rules(repo)
	mode := AmendRules
	if current == "" {
		mode = InitRules
	}
	return decide(ctx, Proposal{Repo: repo, Mode: mode, Current: current, Draft: review.RulesDraft{Markdown: md}}, s.Approve, s.Activate)
}
```

(add `"log/slog"` to the imports of `rules.go`).

- [ ] **Step 5: Run and commit**

Run: `go test ./internal/core/... ./internal/adapters/outbound/store/ && go test ./...` - Expected: PASS (including `TestCoreImportsNoDriver`).

```bash
git add internal/core internal/adapters/outbound/store
git commit -m "Add the rules drafting use case: reviewer draft, person's approval, activation"
```

---

### Task 2: `vouch init`, `vouch rules accept`, `vouch rules edit`

**Files:**
- Create: `cmd/vouch/approve.go`
- Modify: `cmd/vouch/main.go`, `cmd/vouch/wire.go`, `cmd/vouch/e2e_test.go`, `README.md`

**Interfaces:**
- Consumes: `app.DraftRules`, `app.AcceptRules`, `app.RulesSteps`, `app.AcceptSteps`, `app.Proposal`, `app.InitRules` (Task 1); store `Draft`, `WriteDraft`, `WriteRulesRaw`, `AcceptDraft`, `DraftPath`, `RulesPath`, `Rules` (Task 1 and existing); existing `checkoutRepo`, `exclusive`, `reviewer(cfg)`, `preflight`, `gitx.Git{Toplevel, RemoteURL, RevParse, SyncMirror}`.
- Produces:
  - `terminal() bool` (stdin is a character device)
  - `draftApprove(st store.Store) func(context.Context, app.Proposal) (bool, error)`
  - `acceptApprove(st store.Store) func(context.Context, app.Proposal) (bool, error)`
  - `runEditor(path string) error`, `ask(question string) bool`, `showDiff(oldPath, newPath string)`
  - `rulesSteps(cfg config.Config) app.RulesSteps`, `acceptSteps(cfg config.Config) app.AcceptSteps`, `agentDocs(ctx context.Context, g gitx.Git, mirror string) string`
  - CLI: `vouch init`, `vouch rules accept`, `vouch rules edit`; e2e helper `(*world).onTerminal(input string, args ...string) (string, int)`

- [ ] **Step 1: Write the failing e2e tests**

In `cmd/vouch/e2e_test.go`:

```go
const rulesDraft = `{"markdown":"# Rules\n- every function is total (source: calc.go:3)\n","summary":"read calc.go"}`

// onTerminal runs vouch under a pseudo-terminal (util-linux script), feeding input to it.
func (w *world) onTerminal(input string, args ...string) (string, int) {
	w.t.Helper()
	if _, err := exec.LookPath("script"); err != nil {
		w.t.Skip("script (util-linux) not installed")
	}
	cmdline := bin
	for _, a := range args {
		cmdline += " '" + a + "'"
	}
	c := exec.Command("script", "-q", "-e", "-c", cmdline, "/dev/null")
	c.Dir, c.Env, c.Stdin = w.checkout, w.env, strings.NewReader(input)
	out, err := c.CombinedOutput()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	}
	return string(out), code
}

func (w *world) rulesPath() string { return filepath.Join(w.home, "repos", "github.com", "acme", "widget", "rules.md") }

func TestInitDraftsWithoutTerminal(t *testing.T) {
	w := newWorld(t)
	os.WriteFile(filepath.Join(w.checkout, "CLAUDE.md"), []byte("Use ports and adapters.\n"), 0o644)
	w.git(w.checkout, "add", "CLAUDE.md")
	w.git(w.checkout, "commit", "-qm", "docs")
	w.setCodexOutput(rulesDraft)
	out, errOut, code := w.vouch("", "init")
	if code != 0 || !strings.Contains(out+errOut, "vouch rules accept") || !strings.Contains(out+errOut, "read calc.go") {
		t.Fatalf("init: %d %s %s", code, out, errOut)
	}
	if w.exists(w.rulesPath()) || !w.exists(w.rulesPath()+".draft") {
		t.Fatal("init without a terminal must leave a draft and no rules")
	}
	prompt, _ := os.ReadFile(filepath.Join(w.logs, "codex.prompt"))
	if !strings.Contains(string(prompt), "Use ports and adapters.") || !strings.Contains(string(prompt), "(source: <path>:<line>)") {
		t.Fatalf("init prompt:\n%s", prompt)
	}
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("a draft must not opt the repo in: %d %s", code, errOut)
	}
}

func TestAcceptRequiresTerminal(t *testing.T) {
	w := newWorld(t)
	w.setCodexOutput(rulesDraft)
	w.vouch("", "init")
	if _, errOut, code := w.vouch("", "rules", "accept"); code != 1 || !strings.Contains(errOut, "run it in your terminal") {
		t.Fatalf("%d %s", code, errOut)
	}
	if w.exists(w.rulesPath()) {
		t.Fatal("accept without a terminal activated rules")
	}
}

func TestAcceptOnTerminal(t *testing.T) {
	w := newWorld(t)
	w.setCodexOutput(rulesDraft)
	w.vouch("", "init")
	if _, code := w.onTerminal("", "rules", "accept"); code != 0 || w.exists(w.rulesPath()) {
		t.Fatalf("EOF must not activate: code %d", code)
	}
	if out, code := w.onTerminal("y\n", "rules", "accept"); code != 0 || !w.exists(w.rulesPath()) {
		t.Fatalf("y must activate: %d %s", code, out)
	}
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "no review") {
		t.Fatalf("accepted rules must opt the repo in: %d %s", code, errOut)
	}
}

func TestInitRefusesExistingRules(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	if _, errOut, code := w.vouch("", "init"); code != 1 || !strings.Contains(errOut, "vouch rules amend") {
		t.Fatalf("%d %s", code, errOut)
	}
}

func TestInitSchemaViolationKeepsRaw(t *testing.T) {
	w := newWorld(t)
	w.setCodexOutput(`{"rules":[]}`)
	_, errOut, code := w.vouch("", "init")
	raw := filepath.Join(w.home, "repos", "github.com", "acme", "widget", "rules.raw.txt")
	if code != 1 || !strings.Contains(errOut, raw) || !w.exists(raw) || w.exists(w.rulesPath()+".draft") {
		t.Fatalf("%d %s", code, errOut)
	}
}
```

Run: `go test ./cmd/vouch/ -run 'TestInit|TestAccept'` - Expected: FAIL (`init` prints usage, exit 2).

- [ ] **Step 2: Approval adapter**

`cmd/vouch/approve.go`:

```go
package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/tunedev/vouch/internal/adapters/outbound/store"
	"github.com/tunedev/vouch/internal/core/app"
)

// terminal reports whether a person can answer on stdin.
func terminal() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// draftApprove shows a fresh draft and asks the person to activate it; without a terminal and an editor
// it leaves the draft for vouch rules accept.
func draftApprove(st store.Store) func(context.Context, app.Proposal) (bool, error) {
	return func(_ context.Context, p app.Proposal) (bool, error) {
		fmt.Println(p.Draft.Summary)
		if !terminal() || os.Getenv("EDITOR") == "" {
			fmt.Printf("vouch: draft written to %s\nreview it, then run in your terminal: vouch rules accept\n", p.DraftPath)
			return false, nil
		}
		if p.Mode == app.AmendRules {
			showDiff(st.RulesPath(p.Repo), p.DraftPath)
		}
		if err := runEditor(p.DraftPath); err != nil {
			return false, err
		}
		return ask("Activate these rules? [y/N] "), nil
	}
}

// acceptApprove asks the person, on their terminal, to activate the pending draft.
func acceptApprove(st store.Store) func(context.Context, app.Proposal) (bool, error) {
	return func(_ context.Context, p app.Proposal) (bool, error) {
		if !terminal() {
			return false, fmt.Errorf("run it in your terminal: vouch rules accept")
		}
		if p.Current != "" {
			showDiff(st.RulesPath(p.Repo), st.DraftPath(p.Repo))
		} else {
			fmt.Print(p.Draft.Markdown)
		}
		return ask("Activate these rules? [y/N] "), nil
	}
}

// runEditor opens path in $EDITOR, which may carry its own arguments.
func runEditor(path string) error {
	c := exec.Command("sh", "-c", `$EDITOR "$1"`, "sh", path)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	return c.Run()
}

// ask prints question and reports whether the answer is y.
func ask(question string) bool {
	fmt.Print(question)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.EqualFold(strings.TrimSpace(line), "y")
}

// showDiff prints a unified diff of the current rules against the draft.
func showDiff(oldPath, newPath string) {
	out, _ := exec.Command("git", "diff", "--no-index", "--no-color", oldPath, newPath).Output()
	os.Stdout.Write(out)
}
```

- [ ] **Step 3: Wiring**

In `cmd/vouch/wire.go`:

```go
func rulesSteps(cfg config.Config) app.RulesSteps {
	st := store.Store{Home: cfg.Home}
	g := gitx.Git{Timeout: cfg.CallTimeout.Duration}
	return app.RulesSteps{
		Repo:  checkoutRepo(g),
		Rules: st.Rules,
		Prepare: func(ctx context.Context, dir string, repo review.RepoID) (string, error) {
			root, err := g.Toplevel(ctx, dir)
			if err != nil {
				return "", err
			}
			url, err := g.RemoteURL(ctx, root)
			if err != nil {
				return "", err
			}
			head, err := g.RevParse(ctx, root, "HEAD")
			if err != nil {
				return "", err
			}
			mirror := st.MirrorDir(repo)
			return mirror, g.SyncMirror(ctx, mirror, url, root, 0, head)
		},
		Docs:       func(ctx context.Context, mirror string) string { return agentDocs(ctx, g, mirror) },
		Reviewer:   reviewer(cfg),
		Retries:    cfg.Retries,
		WriteDraft: st.WriteDraft,
		WriteRaw:   st.WriteRulesRaw,
		Approve:    draftApprove(st),
		Activate:   st.AcceptDraft,
	}
}

func acceptSteps(cfg config.Config) app.AcceptSteps {
	st := store.Store{Home: cfg.Home}
	return app.AcceptSteps{
		Repo:     checkoutRepo(gitx.Git{Timeout: cfg.CallTimeout.Duration}),
		Rules:    st.Rules,
		Draft:    st.Draft,
		Approve:  acceptApprove(st),
		Activate: st.AcceptDraft,
	}
}

// agentDocs collects the repo's CLAUDE.md and AGENTS.md files, each capped at 16 KB and 64 KB in all.
func agentDocs(ctx context.Context, g gitx.Git, mirror string) string {
	out, err := runner.Cmd(ctx, g.Timeout, mirror, nil, "git", "ls-files", "--", "*CLAUDE.md", "*AGENTS.md")
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, path := range strings.Fields(string(out)) {
		body, err := os.ReadFile(filepath.Join(mirror, path))
		if err != nil {
			continue
		}
		if len(body) > 16<<10 {
			body = body[:16<<10]
		}
		if b.Len()+len(body) > 64<<10 {
			break
		}
		fmt.Fprintf(&b, "### %s\n%s\n\n", path, body)
	}
	return b.String()
}
```

(add `strings` to wire.go imports if missing; `runner` is the existing alias for `internal/run`.)

- [ ] **Step 4: Commands**

In `cmd/vouch/main.go` add usage lines:

```
  init                draft rules.md for this repo with the reviewer
  rules amend "<intent>"   draft the smallest change to rules.md that expresses <intent>
  rules accept        activate the pending draft (in your terminal)
  rules edit          open rules.md in $EDITOR
```

dispatch cases `case "init": return cmdInit(ctx, cfg)` and `case "rules": return cmdRules(ctx, cfg, args[1:])`, and:

```go
func cmdInit(ctx context.Context, cfg config.Config) int {
	return draftRules(ctx, cfg, app.InitRules, "")
}

func cmdRules(ctx context.Context, cfg config.Config, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, `usage: vouch rules amend "<intent>" | accept | edit`)
		return 2
	}
	switch args[0] {
	case "accept":
		cwd, _ := os.Getwd()
		_, ok, err := app.AcceptRules(ctx, acceptSteps(cfg), cwd)
		return activated(ok, err)
	case "edit":
		return editRules(ctx, cfg)
	}
	fmt.Fprintln(os.Stderr, `usage: vouch rules amend "<intent>" | accept | edit`)
	return 2
}

// draftRules runs init or amend under the repo's review lock, since both sync the mirror.
func draftRules(ctx context.Context, cfg config.Config, mode app.RulesMode, intent string) int {
	if err := preflight(ctx, cfg, "git", cfg.Reviewer); err != nil {
		return fail(err)
	}
	cwd, _ := os.Getwd()
	lock, err := exclusive(ctx, cfg, cwd)
	if err != nil {
		return fail(err)
	}
	defer lock.Close()
	_, ok, err := app.DraftRules(ctx, rulesSteps(cfg), cwd, mode, intent)
	return activated(ok, err)
}

func activated(ok bool, err error) int {
	if err != nil {
		return fail(err)
	}
	if ok {
		fmt.Println("vouch: rules activated")
	}
	return 0
}

func editRules(ctx context.Context, cfg config.Config) int {
	if !terminal() || os.Getenv("EDITOR") == "" {
		return fail(errors.New("vouch rules edit needs a terminal and $EDITOR"))
	}
	cwd, _ := os.Getwd()
	repo, err := checkoutRepo(gitx.Git{Timeout: cfg.CallTimeout.Duration})(ctx, cwd)
	if err != nil {
		return fail(err)
	}
	st := store.Store{Home: cfg.Home}
	if _, err := st.Rules(repo); err != nil {
		return fail(fmt.Errorf("%s has no rules yet: draft them with vouch init", repo))
	}
	if err := runEditor(st.RulesPath(repo)); err != nil {
		return fail(err)
	}
	return 0
}
```

(the `amend` case is added in Task 3; add `errors` to imports if missing.)

- [ ] **Step 5: Run the tests and the suite**

Run: `go test ./cmd/vouch/ -run 'TestInit|TestAccept' && go test ./...` - Expected: PASS.

- [ ] **Step 6: README**

Replace the body of `## Opt a repo in` with:

````markdown
Draft the repo's review rules with the reviewer, read them, and activate them:

```
vouch init            # drafts from CLAUDE.md, AGENTS.md, README, lint and CI config; opens $EDITOR
vouch rules accept    # when init ran without a terminal: review the draft, then activate it here
```

Nothing gates until you activate the draft. The rules live at
`~/.vouch/repos/<host>/<owner>/<repo>/rules.md`; `vouch rules edit` opens them.
A repo without `rules.md` is never gated and never reviewed in the background.
````

- [ ] **Step 7: Commit**

```bash
git add cmd/vouch README.md
git commit -m "Add vouch init and rules accept: reviewer-drafted rules the person activates"
```

---

### Task 3: `vouch rules amend` and the hook guardrail

**Files:**
- Modify: `internal/adapters/inbound/hook/hook.go`, `internal/adapters/inbound/hook/hook_test.go`, `cmd/vouch/main.go`, `cmd/vouch/e2e_test.go`, `README.md`

**Interfaces:**
- Consumes: `draftRules(ctx, cfg, mode, intent)`, `onTerminal`, `rulesPath` (Task 2); `app.AmendRules` (Task 1); existing `hook.Classify`, `hook.Find`, `hook.Deny`.
- Produces: `hook.RulesAccept Action = "rules_accept"`; CLI `vouch rules amend "<intent>"`.

- [ ] **Step 1: Hook classification (test first)**

Add rows to `TestClassify` in `internal/adapters/inbound/hook/hook_test.go`:

```go
		{"vouch rules accept", []Match{{RulesAccept, "/w"}}},
		{"env vouch rules accept", []Match{{RulesAccept, "/w"}}},
		{"cd /r && ~/.local/bin/vouch rules accept", []Match{{RulesAccept, "/r"}}},
		{`vouch rules amend "accept canaries"`, nil},
		{"vouch init", nil},
		{"echo vouch rules accept", nil},
```

Run: `go test ./internal/adapters/inbound/hook/` - Expected: FAIL to compile, `undefined: RulesAccept`.

In `hook.go`, add `RulesAccept Action = "rules_accept"` to the action constants, and in `Classify`'s `default:` case replace the ack check with:

```go
		default:
			if filepath.Base(words[0]) != "vouch" || len(words) < 2 {
				break
			}
			switch {
			case words[1] == "ack":
				ms = append(ms, Match{AckAction, dir})
			case words[1] == "rules" && len(words) > 2 && words[2] == "accept":
				ms = append(ms, Match{RulesAccept, dir})
			}
```

Update `Classify`'s doc comment to mention rules accept. Run: `go test ./internal/adapters/inbound/hook/` - Expected: PASS.

- [ ] **Step 2: Write the failing e2e tests**

```go
func TestAmendOnTerminal(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	editor := filepath.Join(t.TempDir(), "editor")
	os.WriteFile(editor, []byte("#!/bin/sh\ntrue\n"), 0o755)
	w.env = append(w.env, "EDITOR="+editor)
	w.setCodexOutput(`{"markdown":"RULE: every function is total.\nRULE: canaried rollouts may cite qa1 results. (source: person's request)\n","summary":"added a canary rule"}`)

	out, code := w.onTerminal("n\n", "rules", "amend", "accept canaried base rollouts that cite qa1 results")
	before, _ := os.ReadFile(w.rulesPath())
	if code != 0 || !strings.Contains(out, "+RULE: canaried rollouts") || strings.Contains(string(before), "canaried") {
		t.Fatalf("n must keep the rules: %d\n%s", code, out)
	}
	if !w.exists(w.rulesPath() + ".draft") {
		t.Fatal("the draft must stay after n")
	}
	if out, code := w.onTerminal("y\n", "rules", "amend", "accept canaried base rollouts that cite qa1 results"); code != 0 {
		t.Fatalf("y: %d %s", code, out)
	}
	after, _ := os.ReadFile(w.rulesPath())
	if !strings.Contains(string(after), "canaried rollouts") || !strings.Contains(string(after), "every function is total") {
		t.Fatalf("rules after y:\n%s", after)
	}
	prompt, _ := os.ReadFile(filepath.Join(w.logs, "codex.prompt"))
	if !strings.Contains(string(prompt), "RULE: every function is total.") || !strings.Contains(string(prompt), "cite qa1 results") {
		t.Fatalf("amend prompt:\n%s", prompt)
	}
}

func TestAmendRefusesWithoutRules(t *testing.T) {
	w := newWorld(t)
	if _, errOut, code := w.vouch("", "rules", "amend", "x"); code != 1 || !strings.Contains(errOut, "vouch init") {
		t.Fatalf("%d %s", code, errOut)
	}
}

func TestHookDeniesRulesAccept(t *testing.T) {
	w := newWorld(t)
	out, _, code := w.vouch(hookInput("vouch rules accept", w.checkout), "hook")
	if code != 0 || !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "only the user can activate") {
		t.Fatalf("%d %s", code, out)
	}
	if out, _, _ := w.vouch(hookInput("vouch init", w.checkout), "hook"); out != "" {
		t.Fatalf("init must be allowed: %s", out)
	}
}
```

Run: `go test ./cmd/vouch/ -run 'TestAmend|TestHookDeniesRulesAccept'` - Expected: FAIL (`rules amend` prints usage; hook does not deny).

- [ ] **Step 3: Amend command and hook denial**

In `cmdRules`, add before the final usage line:

```go
	case "amend":
		if len(args) != 2 || strings.TrimSpace(args[1]) == "" {
			fmt.Fprintln(os.Stderr, `usage: vouch rules amend "<what should change>"`)
			return 2
		}
		return draftRules(ctx, cfg, app.AmendRules, args[1])
```

(the `switch` needs this as a `case`; keep `accept` and `edit` as they are.)

In `cmdHook`, before the `AckAction` check:

```go
	if m, ok := hook.Find(ms, hook.RulesAccept); ok {
		slog.InfoContext(ctx, "hook", "action", string(m.Action), "dir", m.Dir, "allow", false)
		os.Stdout.Write(hook.Deny("vouch: only the user can activate review rules. " +
			"Show them the draft and ask them to run in their terminal: vouch rules accept"))
		return 0
	}
```

- [ ] **Step 4: Run tests and the suite**

Run: `go test ./internal/adapters/inbound/hook/ ./cmd/vouch/ && go test ./...` - Expected: PASS.

- [ ] **Step 5: README**

Under `## Opt a repo in`, add:

````markdown
To change a rule, say what you want and review the proposed diff:

```
vouch rules amend "accept a base rollout commit that cites a merged qa1 canary with observed results"
```

Claude may run `vouch init` and `vouch rules amend`, which only produce drafts; its hook
refuses `vouch rules accept`, which is yours to run.
````

- [ ] **Step 6: Commit**

```bash
git add internal/adapters/inbound/hook cmd/vouch README.md
git commit -m "Add vouch rules amend; Claude's hook refuses vouch rules accept"
```
