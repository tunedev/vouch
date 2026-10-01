# vouch review engine Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A globally installed Go binary, `vouch`, that reviews a change set with GitNexus evidence and Codex as reviewer, archives every review under `~/.vouch`, posts on request as inline PR comments, and gates Claude's `git push` / `gh pr create` through a `PreToolUse` hook.

**Architecture:** Hexagonal. `internal/core/review` holds entities; `internal/core/ports` holds the two real ports (`Reviewer`, `Publisher`); `internal/core/app` holds three use cases (`RunReview`, `Post`, `Gate`) composed from named step functions injected by `cmd/vouch`. Concrete things with no second implementation (git, gitnexus, filesystem store) are adapters called through those injected steps, so core imports no driver.

**Tech Stack:** Go 1.27 stdlib (`flag`, `os/exec`, `encoding/json`, `embed`), `github.com/BurntSushi/toml` (latest), external CLIs `git`, `gh`, `codex`, `claude`, `gitnexus`.

**Spec:** `docs/specs/2026-10-01-vouch-review-engine-design.md`

## Global Constraints

- Go 1.27; module path `github.com/tunedev/vouch`; one binary `cmd/vouch`.
- Install location: `~/.local/bin/vouch` via `make install`.
- Home: `${VOUCH_HOME:-~/.vouch}`; never write under `~/.prcheck`.
- Storage: `repos/<host>/<owner>/<repo>/{repo.toml,rules.md,mirror/,reviews/<id>/{review.json,review.md,prompt.md,meta.json}}`.
- Review id: `<YYYY-MM-DDTHHMMSS.mmm>-<target-slug>-<head7>` (seconds and milliseconds added to the spec's `HHMM` so back-to-back runs do not collide).
- Config precedence: defaults -> `config.toml` -> `VOUCH_*` env -> flags; validated at startup.
- Every external call carries a timeout from config.
- Never post automatically; never modify the user's working tree; reviewer sandbox `read-only`.
- Severities: `blocker | major | minor | nit`; gate blocks at `gate_severity` (default `blocker`) and above.
- No emojis in code, output or logs. Comments describe current behaviour only.

## Review Focus

1. **Local HEAD ahead of the open PR's head** (unpushed commits on a PR branch): `vouch review` with no target must review local HEAD, or the gate never clears. Pinned in Task 9 (`TestReviewDefaultsToLocalWhenAheadOfPR`).
2. **Commits after a review**: the gate must block again on a new HEAD. Pinned in Task 11 (`TestGateBlocksAfterNewCommit`).
3. **`git -C <dir> push` and compound commands** (`git add . && git push`): the hook must gate the right repo and not miss the push. Pinned in Task 12 (`TestShouldGate`).
4. **A finding whose line is outside the diff**: posting must not fail; the finding moves to the body. Pinned in Task 10 (`TestBuildPublicationMovesOutOfDiffFindings`).
5. **Running the hook outside any git repo**: must allow, never block unrelated work. Pinned in Task 12 (`TestHookAllowsOutsideGitRepo`).

---

## File Structure

```
go.mod
Makefile                                      build, test, install, install-hook
cmd/vouch/main.go                             subcommand dispatch
cmd/vouch/wire.go                             composition root: builds steps from adapters
cmd/vouch/e2e_test.go                         end-to-end tests against the built binary
cmd/vouch/testdata/fakebin/{codex,gh,gitnexus,claude}   fake CLIs
internal/arch_test.go                         core imports no adapter or os/exec
internal/config/config.go                     layered, validated config
internal/run/run.go                           exec with timeout
internal/core/review/{target.go,finding.go,meta.go,render.go,schema.json}
internal/core/ports/ports.go
internal/core/app/{runreview.go,prompt.go,discipline.md,post.go,gate.go}
internal/adapters/outbound/store/store.go     archive + repo.toml
internal/adapters/outbound/gitx/{git.go,repoid.go,hunks.go}
internal/adapters/outbound/github/github.go   PR view + Publisher
internal/adapters/outbound/target/resolve.go  arg -> review.Target
internal/adapters/outbound/gitnexus/gitnexus.go
internal/adapters/outbound/codex/codex.go     Reviewer
internal/adapters/outbound/claude/claude.go   Reviewer
internal/adapters/inbound/hook/hook.go        PreToolUse payload -> gate decision JSON
```

Delete at the end (Task 13): `bin/review-pr` stays until the acceptance run matches; removal is that task's last step.

---

### Task 1: Rename repo, scaffold module, config, `vouch config`, install

**Files:**
- Move: `~/forge/prcheck` -> `~/forge/vouch`
- Modify: `~/.zshrc` (line `export PATH="$HOME/forge/prcheck/bin:$PATH"`)
- Create: `go.mod`, `Makefile`, `cmd/vouch/main.go`, `internal/config/config.go`, `internal/config/config_test.go`, `internal/arch_test.go`, `.gitignore`

**Interfaces:**
- Produces: `config.Config` (fields below), `config.Load(home string, getenv func(string) string) (Config, error)`, `config.Config.Validate() error`, `config.Config.String() string`, `config.Home(getenv func(string) string) (string, error)`.

- [ ] **Step 1: Rename the repo and fix the PATH line**

```bash
mv ~/forge/prcheck ~/forge/vouch
sed -i 's#\$HOME/forge/prcheck/bin#$HOME/forge/vouch/bin#' ~/.zshrc
grep -n 'forge/vouch' ~/.zshrc
```
Expected: one line `export PATH="$HOME/forge/vouch/bin:$PATH"`.

- [ ] **Step 2: Init the module**

```bash
cd ~/forge/vouch && go mod init github.com/tunedev/vouch && go get github.com/BurntSushi/toml@latest
printf 'bin/vouch\n' > .gitignore
```

- [ ] **Step 3: Write the failing config test**

`internal/config/config_test.go`:
```go
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestPrecedenceDefaultsFileEnv(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "config.toml"), []byte("model = \"from-file\"\nmax_symbols = 9\n"), 0o644)

	c, err := Load(home, env(map[string]string{"VOUCH_MODEL": "from-env"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Model != "from-env" || c.MaxSymbols != 9 || c.Reviewer != "codex" || c.ReviewTimeout.Duration != 20*time.Minute {
		t.Fatalf("got %+v", c)
	}
}

func TestInvalidConfigFailsLoudly(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "config.toml"), []byte("reviewer = \"gpt\"\n"), 0o644)
	_, err := Load(home, env(nil))
	if err == nil || !strings.Contains(err.Error(), "reviewer") {
		t.Fatalf("want reviewer error, got %v", err)
	}
	_, err = Load(t.TempDir(), env(map[string]string{"VOUCH_REVIEW_TIMEOUT": "soon"}))
	if err == nil || !strings.Contains(err.Error(), "VOUCH_REVIEW_TIMEOUT") {
		t.Fatalf("want timeout error, got %v", err)
	}
}
```

- [ ] **Step 4: Run it to see it fail**

Run: `go test ./internal/config/`
Expected: FAIL, `undefined: Load`.

- [ ] **Step 5: Implement config**

`internal/config/config.go`:
```go
// Package config resolves vouch configuration: defaults, then config.toml, then VOUCH_* env.
// Flags are applied by the caller after Load.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

type Duration struct{ time.Duration }

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	d.Duration = v
	return err
}

func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

type Config struct {
	Reviewer      string   `toml:"reviewer"`
	Model         string   `toml:"model"`
	Sandbox       string   `toml:"sandbox"`
	ReviewTimeout Duration `toml:"review_timeout"`
	CallTimeout   Duration `toml:"call_timeout"`
	IndexTimeout  Duration `toml:"index_timeout"`
	Retries       int      `toml:"retries"`
	MaxSymbols    int      `toml:"max_symbols"`
	DetectLimit   int      `toml:"detect_limit"`
	GateSeverity  string   `toml:"gate_severity"`
	GateEnabled   bool     `toml:"gate_enabled"`
	GitNexusBin   string   `toml:"gitnexus_bin"`
	Home          string   `toml:"-"`
}

func Defaults() Config {
	return Config{
		Reviewer:      "codex",
		Sandbox:       "read-only",
		ReviewTimeout: Duration{20 * time.Minute},
		CallTimeout:   Duration{2 * time.Minute},
		IndexTimeout:  Duration{30 * time.Minute},
		Retries:       1,
		MaxSymbols:    5,
		DetectLimit:   8,
		GateSeverity:  "blocker",
		GateEnabled:   true,
		GitNexusBin:   "gitnexus",
	}
}

// Home returns VOUCH_HOME, or ~/.vouch.
func Home(getenv func(string) string) (string, error) {
	if h := getenv("VOUCH_HOME"); h != "" {
		return h, nil
	}
	u, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(u, ".vouch"), nil
}

func Load(home string, getenv func(string) string) (Config, error) {
	c := Defaults()
	c.Home = home
	if _, err := toml.DecodeFile(filepath.Join(home, "config.toml"), &c); err != nil && !errors.Is(err, os.ErrNotExist) {
		return c, fmt.Errorf("config.toml: %w", err)
	}
	if err := applyEnv(&c, getenv); err != nil {
		return c, err
	}
	return c, c.Validate()
}

func applyEnv(c *Config, getenv func(string) string) error {
	strs := map[string]*string{
		"VOUCH_REVIEWER": &c.Reviewer, "VOUCH_MODEL": &c.Model, "VOUCH_SANDBOX": &c.Sandbox,
		"VOUCH_GATE_SEVERITY": &c.GateSeverity, "VOUCH_GITNEXUS_BIN": &c.GitNexusBin,
	}
	for k, p := range strs {
		if v := getenv(k); v != "" {
			*p = v
		}
	}
	durs := map[string]*Duration{
		"VOUCH_REVIEW_TIMEOUT": &c.ReviewTimeout, "VOUCH_CALL_TIMEOUT": &c.CallTimeout, "VOUCH_INDEX_TIMEOUT": &c.IndexTimeout,
	}
	for k, p := range durs {
		if v := getenv(k); v != "" {
			if err := p.UnmarshalText([]byte(v)); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		}
	}
	ints := map[string]*int{"VOUCH_RETRIES": &c.Retries, "VOUCH_MAX_SYMBOLS": &c.MaxSymbols, "VOUCH_DETECT_LIMIT": &c.DetectLimit}
	for k, p := range ints {
		if v := getenv(k); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
			*p = n
		}
	}
	if v := getenv("VOUCH_GATE_ENABLED"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("VOUCH_GATE_ENABLED: %w", err)
		}
		c.GateEnabled = b
	}
	return nil
}

func (c Config) Validate() error {
	var errs []error
	if c.Reviewer != "codex" && c.Reviewer != "claude" {
		errs = append(errs, fmt.Errorf("reviewer must be codex or claude, got %q", c.Reviewer))
	}
	switch c.GateSeverity {
	case "blocker", "major", "minor", "nit":
	default:
		errs = append(errs, fmt.Errorf("gate_severity must be blocker|major|minor|nit, got %q", c.GateSeverity))
	}
	for name, d := range map[string]Duration{"review_timeout": c.ReviewTimeout, "call_timeout": c.CallTimeout, "index_timeout": c.IndexTimeout} {
		if d.Duration <= 0 {
			errs = append(errs, fmt.Errorf("%s must be positive", name))
		}
	}
	if c.Retries < 0 || c.MaxSymbols < 1 || c.DetectLimit < 1 {
		errs = append(errs, errors.New("retries must be >= 0; max_symbols and detect_limit >= 1"))
	}
	return errors.Join(errs...)
}

// String renders the resolved config as TOML, with home as a comment.
func (c Config) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# home = %s\n", c.Home)
	toml.NewEncoder(&b).Encode(c)
	return b.String()
}
```

- [ ] **Step 6: Run the config tests**

Run: `go test ./internal/config/`
Expected: PASS.

- [ ] **Step 7: Main with `config` subcommand, Makefile, arch test**

`cmd/vouch/main.go`:
```go
package main

import (
	"fmt"
	"os"
)

const usage = `usage: vouch <command>

  review [target]     review a change set and archive it
  post <review-id>    publish an archived review to its PR
  gate                exit 0 if HEAD has a clean review
  list                list archived reviews for this repo
  config              print the resolved config
  hook                PreToolUse hook entrypoint (reads JSON on stdin)
  install-hook        add the hook to ~/.claude/settings.json
`

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, "vouch: config:", err)
		return 1
	}
	switch args[0] {
	case "config":
		fmt.Print(cfg.String())
		return 0
	default:
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
}
```

`cmd/vouch/wire.go`:
```go
package main

import (
	"os"

	"github.com/tunedev/vouch/internal/config"
)

func loadConfig() (config.Config, error) {
	home, err := config.Home(os.Getenv)
	if err != nil {
		return config.Config{}, err
	}
	return config.Load(home, os.Getenv)
}
```

`Makefile`:
```make
BIN := $(HOME)/.local/bin/vouch

.PHONY: build test install install-hook
build:
	go build -o bin/vouch ./cmd/vouch
test:
	go test ./...
install:
	go build -o $(BIN) ./cmd/vouch
	@echo installed $(BIN)
install-hook: install
	$(BIN) install-hook
```

`internal/arch_test.go`:
```go
package internal

import (
	"os/exec"
	"strings"
	"testing"
)

// TestCoreImportsNoDriver fails when anything under internal/core depends on an adapter or os/exec.
func TestCoreImportsNoDriver(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "github.com/tunedev/vouch/internal/core/...").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, dep := range strings.Fields(string(out)) {
		if strings.Contains(dep, "/internal/adapters/") || dep == "os/exec" {
			t.Errorf("core depends on %s", dep)
		}
	}
}
```
The arch test fails with "matched no packages" until Task 2 creates `internal/core`; run it from Task 2 onward.

- [ ] **Step 8: Verify install end to end**

Run: `make install && VOUCH_MODEL=x vouch config | head -4`
Expected: `installed /home/tunedev/.local/bin/vouch`, then `# home = /home/tunedev/.vouch`, `reviewer = "codex"`, `model = "x"`.

- [ ] **Step 9: Commit**

```bash
git add -A && git commit -m "Scaffold vouch: Go module, layered config, vouch config, make install"
```

---

### Task 2: Core entities, finding schema, rendering

**Files:**
- Create: `internal/core/review/target.go`, `finding.go`, `meta.go`, `render.go`, `schema.json`, `finding_test.go`

**Interfaces:**
- Produces:
  - `review.Kind` (`KindPR`, `KindBranch`, `KindRange`, `KindLocal`)
  - `review.RepoID{Host, Owner, Name string}` with `Path() string`, `Alias() string`, `String() string`
  - `review.Target{Kind, Label string-ish, Repo RepoID, Checkout, RemoteURL, DefaultBranch string, PR int, Title, Body, URL, BaseSHA, HeadSHA, MergeBase string}` with `Slug() string`
  - `review.Severity` with `ParseSeverity(string) (Severity, error)`, `AtLeast(Severity) bool`
  - `review.Finding{Path, Line, Severity, Body, Evidence}`, `review.Result{Verdict, Findings}`, `review.ParseResult([]byte) (Result, error)`, `Result.AtOrAbove(Severity) []Finding`
  - `review.Schema []byte` (embedded)
  - `review.Meta{ID, Repo RepoID, Kind, Label, PR, BaseSHA, HeadSHA, MergeBase, Reviewer, ReviewerVersion, Model, StartedAt time.Time, DurationMS int64, PostedURL}`
  - `review.Review{Meta, Result, Markdown, Prompt}`, `review.NewID(t time.Time, slug, head string) string`, `review.Render(m Meta, r Result) string`

- [ ] **Step 1: Write the failing test**

`internal/core/review/finding_test.go`:
```go
package review

import (
	"strings"
	"testing"
)

func TestParseResultValidates(t *testing.T) {
	ok := `{"verdict":"ship","findings":[{"path":"a.go","line":3,"severity":"major","body":"b","evidence":"e"}]}`
	r, err := ParseResult([]byte(ok))
	if err != nil || len(r.Findings) != 1 {
		t.Fatalf("got %v %v", r, err)
	}
	bad := map[string]string{
		"severity": `{"verdict":"x","findings":[{"path":"a.go","line":3,"severity":"huge","body":"b","evidence":"e"}]}`,
		"line":     `{"verdict":"x","findings":[{"path":"a.go","line":0,"severity":"nit","body":"b","evidence":"e"}]}`,
		"path":     `{"verdict":"x","findings":[{"path":"","line":1,"severity":"nit","body":"b","evidence":"e"}]}`,
		"verdict":  `{"verdict":"","findings":[]}`,
		"json":     `not json`,
	}
	for want, raw := range bad {
		if _, err := ParseResult([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want error mentioning %q, got %v", raw, want, err)
		}
	}
}

func TestAtOrAbove(t *testing.T) {
	r := Result{Findings: []Finding{{Severity: Nit}, {Severity: Blocker}, {Severity: Major}}}
	if n := len(r.AtOrAbove(Major)); n != 2 {
		t.Fatalf("want 2, got %d", n)
	}
}

func TestSlug(t *testing.T) {
	cases := map[string]Target{
		"pr893":           {Kind: KindPR, PR: 893},
		"branch-feat-x":   {Kind: KindBranch, Label: "feat/x"},
		"local-feat-x":    {Kind: KindLocal, Label: "feat/x"},
		"range-abc1234-def5678": {Kind: KindRange, BaseSHA: "abc1234ffff", HeadSHA: "def5678ffff"},
	}
	for want, tg := range cases {
		if got := tg.Slug(); got != want {
			t.Errorf("want %s got %s", want, got)
		}
	}
}
```

- [ ] **Step 2: Run it to see it fail**

Run: `go test ./internal/core/review/`
Expected: FAIL, undefined symbols.

- [ ] **Step 3: Implement**

`internal/core/review/target.go`:
```go
// Package review holds the entities of a code review: what is reviewed, what was found, and its record.
package review

import (
	"fmt"
	"path/filepath"
	"regexp"
)

type Kind string

const (
	KindPR     Kind = "pr"
	KindBranch Kind = "branch"
	KindRange  Kind = "range"
	KindLocal  Kind = "local"
)

type RepoID struct {
	Host  string `json:"host"`
	Owner string `json:"owner"`
	Name  string `json:"name"`
}

func (r RepoID) Path() string   { return filepath.Join(r.Host, r.Owner, r.Name) }
func (r RepoID) Alias() string  { return r.Owner + "__" + r.Name }
func (r RepoID) String() string { return r.Host + "/" + r.Owner + "/" + r.Name }

// Target is a change set resolved to immutable SHAs. BaseSHA and MergeBase are filled once the mirror holds both ends.
type Target struct {
	Kind          Kind
	Label         string
	Repo          RepoID
	Checkout      string
	RemoteURL     string
	DefaultBranch string
	PR            int
	Title         string
	Body          string
	URL           string
	BaseSHA       string
	HeadSHA       string
	MergeBase     string
}

var unsafe = regexp.MustCompile(`[^A-Za-z0-9]+`)

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func (t Target) Slug() string {
	switch t.Kind {
	case KindPR:
		return fmt.Sprintf("pr%d", t.PR)
	case KindRange:
		return "range-" + short(t.BaseSHA) + "-" + short(t.HeadSHA)
	default:
		return string(t.Kind) + "-" + unsafe.ReplaceAllString(t.Label, "-")
	}
}
```

`internal/core/review/finding.go`:
```go
package review

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
)

//go:embed schema.json
var Schema []byte

type Severity string

const (
	Nit     Severity = "nit"
	Minor   Severity = "minor"
	Major   Severity = "major"
	Blocker Severity = "blocker"
)

var rank = map[Severity]int{Nit: 0, Minor: 1, Major: 2, Blocker: 3}

func ParseSeverity(s string) (Severity, error) {
	if _, ok := rank[Severity(s)]; !ok {
		return "", fmt.Errorf("unknown severity %q", s)
	}
	return Severity(s), nil
}

func (s Severity) AtLeast(o Severity) bool { return rank[s] >= rank[o] }

type Finding struct {
	Path     string   `json:"path"`
	Line     int      `json:"line"`
	Severity Severity `json:"severity"`
	Body     string   `json:"body"`
	Evidence string   `json:"evidence"`
}

type Result struct {
	Verdict  string    `json:"verdict"`
	Findings []Finding `json:"findings"`
}

// ParseResult decodes reviewer output and rejects anything outside the schema.
func ParseResult(raw []byte) (Result, error) {
	var r Result
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return r, fmt.Errorf("reviewer output is not valid json: %w", err)
	}
	var errs []error
	if r.Verdict == "" {
		errs = append(errs, errors.New("verdict is empty"))
	}
	for i, f := range r.Findings {
		if _, err := ParseSeverity(string(f.Severity)); err != nil {
			errs = append(errs, fmt.Errorf("finding %d: severity: %w", i, err))
		}
		if f.Path == "" {
			errs = append(errs, fmt.Errorf("finding %d: path is empty", i))
		}
		if f.Line < 1 {
			errs = append(errs, fmt.Errorf("finding %d: line must be >= 1", i))
		}
	}
	return r, errors.Join(errs...)
}

func (r Result) AtOrAbove(min Severity) []Finding {
	var out []Finding
	for _, f := range r.Findings {
		if f.Severity.AtLeast(min) {
			out = append(out, f)
		}
	}
	return out
}
```

`internal/core/review/schema.json`:
```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["verdict", "findings"],
  "properties": {
    "verdict": { "type": "string" },
    "findings": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["path", "line", "severity", "body", "evidence"],
        "properties": {
          "path": { "type": "string" },
          "line": { "type": "integer" },
          "severity": { "type": "string", "enum": ["blocker", "major", "minor", "nit"] },
          "body": { "type": "string" },
          "evidence": { "type": "string" }
        }
      }
    }
  }
}
```

`internal/core/review/meta.go`:
```go
package review

import "time"

type Meta struct {
	ID              string    `json:"id"`
	Repo            RepoID    `json:"repo"`
	Kind            Kind      `json:"kind"`
	Label           string    `json:"label"`
	Slug            string    `json:"slug"`
	PR              int       `json:"pr,omitempty"`
	BaseSHA         string    `json:"base_sha"`
	HeadSHA         string    `json:"head_sha"`
	MergeBase       string    `json:"merge_base"`
	Reviewer        string    `json:"reviewer"`
	ReviewerVersion string    `json:"reviewer_version"`
	Model           string    `json:"model"`
	StartedAt       time.Time `json:"started_at"`
	DurationMS      int64     `json:"duration_ms"`
	PostedURL       string    `json:"posted_url,omitempty"`
}

type Review struct {
	Meta     Meta
	Result   Result
	Markdown string
	Prompt   string
}

func NewID(at time.Time, slug, head string) string {
	return at.Format("2006-01-02T150405.000") + "-" + slug + "-" + short(head)
}
```

`internal/core/review/render.go`:
```go
package review

import (
	"fmt"
	"strings"
)

var order = []Severity{Blocker, Major, Minor, Nit}

// Render produces the human-readable review; it is also the posted body.
func Render(m Meta, r Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## vouch review: %s %s\n\n", m.Repo, m.Slug)
	fmt.Fprintf(&b, "**Verdict:** %s\n\n", r.Verdict)
	fmt.Fprintf(&b, "Head `%s`, merge-base `%s`, reviewer %s %s.\n", short(m.HeadSHA), short(m.MergeBase), m.Reviewer, m.Model)
	for _, sev := range order {
		for _, f := range r.Findings {
			if f.Severity != sev {
				continue
			}
			fmt.Fprintf(&b, "\n### %s: `%s:%d`\n\n%s\n\n*Evidence:* %s\n", sev, f.Path, f.Line, f.Body, f.Evidence)
		}
	}
	if len(r.Findings) == 0 {
		b.WriteString("\nNo findings.\n")
	}
	return b.String()
}
```

- [ ] **Step 4: Run the tests and the arch test**

Run: `go test ./internal/...`
Expected: PASS (review, config, arch).

- [ ] **Step 5: Commit**

```bash
git add -A && git commit -m "Add review entities, finding schema and renderer"
```

---

### Task 3: Exec helper and store (archive + repo.toml)

**Files:**
- Create: `internal/run/run.go`, `internal/adapters/outbound/store/store.go`, `internal/adapters/outbound/store/store_test.go`

**Interfaces:**
- Consumes: `review.Review`, `review.Meta`, `review.RepoID`, `review.ParseResult`, `review.Render`
- Produces:
  - `run.Cmd(ctx context.Context, timeout time.Duration, dir string, stdin io.Reader, name string, args ...string) ([]byte, error)`; `run.ErrTimeout`
  - `store.Store{Home string}` with:
    - `RepoDir(review.RepoID) string`, `RulesPath(review.RepoID) string`, `MirrorDir(review.RepoID) string`
    - `Rules(review.RepoID) (string, error)` (error names the path to create when missing)
    - `Save(review.Review) (dir string, err error)`
    - `SaveInvalid(m review.Meta, prompt string, raw []byte) (dir string, err error)` (writes `prompt.md`, `meta.json`, `raw-output.txt`; no `review.json`)
    - `Load(id string) (review.Review, error)`
    - `ForHead(repo review.RepoID, head, slug string) (review.Review, bool, error)` (`slug == ""` matches any)
    - `Previous(repo review.RepoID, slug, excludeHead string) (review.Review, bool, error)`
    - `List(repo review.RepoID) ([]review.Meta, error)` newest first
    - `SetPostedURL(id, url string) error`
    - `RepoState{Checkout, DefaultBranch, IndexPath, IndexedCommit string}`, `ReadState(review.RepoID) (RepoState, error)`, `WriteState(review.RepoID, RepoState) error`

- [ ] **Step 1: Write `run.Cmd`**

`internal/run/run.go`:
```go
// Package run executes external commands with a deadline.
package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

var ErrTimeout = errors.New("timed out")

// Cmd runs name in dir and returns stdout. Errors carry the command line and stderr.
func Cmd(ctx context.Context, timeout time.Duration, dir string, stdin io.Reader, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.Dir = dir
	c.Stdin = stdin
	var stderr bytes.Buffer
	c.Stderr = &stderr
	out, err := c.Output()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return out, fmt.Errorf("%s %s: %w after %s", name, strings.Join(args, " "), ErrTimeout, timeout)
	}
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
```

- [ ] **Step 2: Write the failing store test**

`internal/adapters/outbound/store/store_test.go`:
```go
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
	m := review.Meta{ID: id, Repo: repo, Slug: slug, HeadSHA: head, StartedAt: at}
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

	got, ok, _ := s.ForHead(repo, "bbb", "pr7")
	if !ok || got.Meta.ID != "r2" {
		t.Fatalf("ForHead slug: got %v %v", got.Meta.ID, ok)
	}
	got, ok, _ = s.ForHead(repo, "bbb", "")
	if !ok || got.Meta.ID != "r3" {
		t.Fatalf("ForHead any: want newest r3, got %v", got.Meta.ID)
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

```

- [ ] **Step 3: Run it to see it fail**

Run: `go test ./internal/adapters/outbound/store/`
Expected: FAIL, undefined `Store`.

- [ ] **Step 4: Implement the store**

`internal/adapters/outbound/store/store.go`:
```go
// Package store keeps vouch state on the filesystem under the vouch home.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/BurntSushi/toml"

	"github.com/tunedev/vouch/internal/core/review"
)

type Store struct{ Home string }

type RepoState struct {
	Checkout      string `toml:"checkout"`
	DefaultBranch string `toml:"default_branch"`
	IndexPath     string `toml:"index_path"`
	IndexedCommit string `toml:"indexed_commit"`
}

func (s Store) RepoDir(r review.RepoID) string   { return filepath.Join(s.Home, "repos", r.Path()) }
func (s Store) RulesPath(r review.RepoID) string { return filepath.Join(s.RepoDir(r), "rules.md") }
func (s Store) MirrorDir(r review.RepoID) string { return filepath.Join(s.RepoDir(r), "mirror") }
func (s Store) reviewsDir(r review.RepoID) string { return filepath.Join(s.RepoDir(r), "reviews") }

func (s Store) Rules(r review.RepoID) (string, error) {
	b, err := os.ReadFile(s.RulesPath(r))
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("no review rules for %s: create %s", r, s.RulesPath(r))
	}
	return string(b), err
}

func (s Store) Save(rv review.Review) (string, error) {
	dir, err := s.newDir(rv.Meta)
	if err != nil {
		return "", err
	}
	result, _ := json.MarshalIndent(rv.Result, "", "  ")
	return dir, writeAll(dir, map[string][]byte{
		"review.json": result,
		"review.md":   []byte(rv.Markdown),
		"prompt.md":   []byte(rv.Prompt),
		"meta.json":   mustJSON(rv.Meta),
	})
}

func (s Store) SaveInvalid(m review.Meta, prompt string, raw []byte) (string, error) {
	dir, err := s.newDir(m)
	if err != nil {
		return "", err
	}
	return dir, writeAll(dir, map[string][]byte{
		"prompt.md": []byte(prompt), "meta.json": mustJSON(m), "raw-output.txt": raw,
	})
}

func (s Store) newDir(m review.Meta) (string, error) {
	dir := filepath.Join(s.reviewsDir(m.Repo), m.ID)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", err
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", fmt.Errorf("review %s: %w", m.ID, err)
	}
	return dir, nil
}

func writeAll(dir string, files map[string][]byte) error {
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func mustJSON(v any) []byte {
	b, _ := json.MarshalIndent(v, "", "  ")
	return b
}

func (s Store) Load(id string) (review.Review, error) {
	matches, _ := filepath.Glob(filepath.Join(s.Home, "repos", "*", "*", "*", "reviews", id))
	if len(matches) != 1 {
		return review.Review{}, fmt.Errorf("review %s not found", id)
	}
	return loadDir(matches[0])
}

func loadDir(dir string) (review.Review, error) {
	var rv review.Review
	if err := readJSON(filepath.Join(dir, "meta.json"), &rv.Meta); err != nil {
		return rv, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "review.json"))
	if err != nil {
		return rv, fmt.Errorf("review %s has no valid result: %w", rv.Meta.ID, err)
	}
	if err := json.Unmarshal(raw, &rv.Result); err != nil {
		return rv, err
	}
	md, _ := os.ReadFile(filepath.Join(dir, "review.md"))
	prompt, _ := os.ReadFile(filepath.Join(dir, "prompt.md"))
	rv.Markdown, rv.Prompt = string(md), string(prompt)
	return rv, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// all returns every valid review for repo, newest first. Invalid-output runs are skipped.
func (s Store) all(r review.RepoID) ([]review.Review, error) {
	entries, err := os.ReadDir(s.reviewsDir(r))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []review.Review
	for _, e := range entries {
		rv, err := loadDir(filepath.Join(s.reviewsDir(r), e.Name()))
		if err == nil {
			out = append(out, rv)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Meta.StartedAt.After(out[j].Meta.StartedAt) })
	return out, nil
}

func (s Store) ForHead(r review.RepoID, head, slug string) (review.Review, bool, error) {
	all, err := s.all(r)
	for _, rv := range all {
		if rv.Meta.HeadSHA == head && (slug == "" || rv.Meta.Slug == slug) {
			return rv, true, nil
		}
	}
	return review.Review{}, false, err
}

func (s Store) Previous(r review.RepoID, slug, excludeHead string) (review.Review, bool, error) {
	all, err := s.all(r)
	for _, rv := range all {
		if rv.Meta.Slug == slug && rv.Meta.HeadSHA != excludeHead {
			return rv, true, nil
		}
	}
	return review.Review{}, false, err
}

func (s Store) List(r review.RepoID) ([]review.Meta, error) {
	all, err := s.all(r)
	metas := make([]review.Meta, len(all))
	for i, rv := range all {
		metas[i] = rv.Meta
	}
	return metas, err
}

func (s Store) SetPostedURL(id, url string) error {
	rv, err := s.Load(id)
	if err != nil {
		return err
	}
	rv.Meta.PostedURL = url
	return os.WriteFile(filepath.Join(s.reviewsDir(rv.Meta.Repo), id, "meta.json"), mustJSON(rv.Meta), 0o644)
}

func (s Store) ReadState(r review.RepoID) (RepoState, error) {
	var st RepoState
	_, err := toml.DecodeFile(filepath.Join(s.RepoDir(r), "repo.toml"), &st)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	return st, err
}

func (s Store) WriteState(r review.RepoID, st RepoState) error {
	if err := os.MkdirAll(s.RepoDir(r), 0o755); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(s.RepoDir(r), "repo.toml"))
	if err != nil {
		return err
	}
	defer f.Close()
	return toml.NewEncoder(f).Encode(st)
}
```

- [ ] **Step 5: Run the tests**

Run: `go test ./internal/...`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add -A && git commit -m "Add exec helper and filesystem store for reviews and repo state"
```

---

### Task 4: Git adapter: repo identity, mirror sync, diff, hunk lines

**Files:**
- Create: `internal/adapters/outbound/gitx/repoid.go`, `git.go`, `hunks.go`, `gitx_test.go`

**Interfaces:**
- Consumes: `run.Cmd`, `review.RepoID`
- Produces:
  - `gitx.ParseRepoID(remoteURL string) (review.RepoID, error)`
  - `gitx.Git{Timeout time.Duration}` with:
    - `Toplevel(ctx, dir string) (string, error)`
    - `RemoteURL(ctx, root string) (string, error)` (origin)
    - `RevParse(ctx, dir, ref string) (string, error)`
    - `CurrentBranch(ctx, root string) (string, error)`
    - `SyncMirror(ctx context.Context, mirror, remoteURL, checkout string, pr int, head string) error`
    - `DefaultBranch(ctx, mirror string) string` (from `origin/HEAD`, fallback `main`)
    - `MergeBase(ctx, mirror, a, b string) (string, error)`
    - `Diff(ctx, mirror, base, head string) (string, error)`
  - `gitx.HunkLines(diff string) map[string]map[int]bool` (new-side lines inside hunks, per path)

- [ ] **Step 1: Write the failing pure-function tests**

`internal/adapters/outbound/gitx/gitx_test.go`:
```go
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
```

- [ ] **Step 2: Run to see it fail**

Run: `go test ./internal/adapters/outbound/gitx/`
Expected: FAIL, undefined.

- [ ] **Step 3: Implement**

`internal/adapters/outbound/gitx/repoid.go`:
```go
package gitx

import (
	"fmt"
	"strings"

	"github.com/tunedev/vouch/internal/core/review"
)

// ParseRepoID takes host/owner/name from the last three path segments of a remote URL.
func ParseRepoID(url string) (review.RepoID, error) {
	s := url
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	s = strings.Replace(s, ":", "/", 1)
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '/' })
	if len(parts) < 3 {
		return review.RepoID{}, fmt.Errorf("cannot read host/owner/repo from remote %q", url)
	}
	host := parts[len(parts)-3]
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	return review.RepoID{
		Host:  host,
		Owner: parts[len(parts)-2],
		Name:  strings.TrimSuffix(parts[len(parts)-1], ".git"),
	}, nil
}
```

`internal/adapters/outbound/gitx/hunks.go`:
```go
package gitx

import (
	"regexp"
	"strconv"
	"strings"
)

var hunkHeader = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// HunkLines returns, per file, the new-side line numbers a PR review comment can anchor to.
func HunkLines(diff string) map[string]map[int]bool {
	out := map[string]map[int]bool{}
	var path string
	line := 0
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "+++ "):
			path = strings.TrimPrefix(strings.TrimPrefix(l, "+++ "), "b/")
			out[path] = map[int]bool{}
		case strings.HasPrefix(l, "--- "), strings.HasPrefix(l, "diff --git"):
		case hunkHeader.MatchString(l):
			line, _ = strconv.Atoi(hunkHeader.FindStringSubmatch(l)[1])
		case path == "" || line == 0:
		case strings.HasPrefix(l, "-"):
		case strings.HasPrefix(l, "+"), strings.HasPrefix(l, " "):
			out[path][line] = true
			line++
		}
	}
	return out
}
```

`internal/adapters/outbound/gitx/git.go`:
```go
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

func (g Git) RemoteURL(ctx context.Context, root string) (string, error) {
	return g.out(ctx, root, "remote", "get-url", "origin")
}

func (g Git) RevParse(ctx context.Context, dir, ref string) (string, error) {
	return g.out(ctx, dir, "rev-parse", "--verify", ref+"^{commit}")
}

func (g Git) CurrentBranch(ctx context.Context, root string) (string, error) {
	return g.out(ctx, root, "rev-parse", "--abbrev-ref", "HEAD")
}

// SyncMirror clones or fetches the mirror, brings in local branches from the checkout and the PR head ref,
// then checks out head detached so GitNexus indexes exactly what is reviewed.
func (g Git) SyncMirror(ctx context.Context, mirror, remoteURL, checkout string, pr int, head string) error {
	if _, err := os.Stat(filepath.Join(mirror, ".git")); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(mirror), 0o755); err != nil {
			return err
		}
		if _, err := g.out(ctx, "", "clone", "--quiet", "--no-checkout", remoteURL, mirror); err != nil {
			return err
		}
	} else if _, err := g.out(ctx, mirror, "fetch", "--quiet", "--prune", "origin"); err != nil {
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

func (g Git) Diff(ctx context.Context, mirror, base, head string) (string, error) {
	b, err := run.Cmd(ctx, g.Timeout, mirror, nil, "git", "diff", base, head)
	return string(b), err
}
```
`Diff` takes the merge-base as `base`, so a two-argument diff is the PR's merge-base diff.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/...`
Expected: PASS. `SyncMirror` is exercised by the e2e tests in Task 9.

- [ ] **Step 5: Commit**

```bash
git add -A && git commit -m "Add git adapter: repo identity, mirror sync, merge-base diff, hunk lines"
```

---

### Task 5: GitHub PR lookup and target resolution

**Files:**
- Create: `internal/adapters/outbound/github/github.go`, `internal/adapters/outbound/target/resolve.go`

**Interfaces:**
- Consumes: `gitx.Git`, `gitx.ParseRepoID`, `run.Cmd`, `review.Target`
- Produces:
  - `github.PR{Number int; Title, Body, URL, HeadRefOid, BaseRefOid string}`
  - `github.GitHub{Timeout time.Duration}` with `PRView(ctx, dir, arg string) (PR, error)` (arg `""` = current branch; returns `github.ErrNoPR` when none)
  - `target.Resolver{Git gitx.Git; GitHub github.GitHub}` with `Resolve(ctx context.Context, cwd, arg string) (review.Target, error)` returning Kind, Label, Repo, Checkout, RemoteURL, PR, Title, Body, URL, HeadSHA, and for PR targets BaseSHA. MergeBase and DefaultBranch are filled by `RunReview` after the mirror sync.

Resolution rules:
| arg | Kind | Head | Base |
|---|---|---|---|
| number or PR URL | pr | `headRefOid` | `baseRefOid` |
| `local` | local | checkout `HEAD` | default branch (later) |
| `a...b` | range | `rev-parse b` | `rev-parse a` |
| other | branch | `rev-parse arg` | default branch (later) |
| `""` | pr if current branch has an open PR whose `headRefOid` equals local HEAD; else local (with `PR` set when a PR exists) | | |

- [ ] **Step 1: Implement the GitHub PR lookup**

`internal/adapters/outbound/github/github.go`:
```go
// Package github talks to GitHub through the gh CLI.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/run"
)

var ErrNoPR = errors.New("no pull request")

type PR struct {
	Number     int    `json:"number"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	URL        string `json:"url"`
	HeadRefOid string `json:"headRefOid"`
	BaseRefOid string `json:"baseRefOid"`
}

type GitHub struct{ Timeout time.Duration }

func (g GitHub) PRView(ctx context.Context, dir, arg string) (PR, error) {
	args := []string{"pr", "view"}
	if arg != "" {
		args = append(args, arg)
	}
	args = append(args, "--json", "number,title,body,url,headRefOid,baseRefOid")
	out, err := run.Cmd(ctx, g.Timeout, dir, nil, "gh", args...)
	if err != nil {
		if strings.Contains(err.Error(), "no pull requests found") {
			return PR{}, ErrNoPR
		}
		return PR{}, err
	}
	var pr PR
	return pr, json.Unmarshal(out, &pr)
}
```

- [ ] **Step 2: Implement the resolver**

`internal/adapters/outbound/target/resolve.go`:
```go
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
	id, err := gitx.ParseRepoID(url)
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
	t.HeadSHA, err = r.Git.RevParse(ctx, t.Checkout, "HEAD")
	return t, err
}
```

- [ ] **Step 3: Build**

Run: `go build ./... && go test ./internal/...`
Expected: PASS. Resolution rules are pinned by e2e tests in Task 9.

- [ ] **Step 4: Commit**

```bash
git add -A && git commit -m "Add PR lookup and target resolution to immutable SHAs"
```

---

### Task 6: GitNexus adapter: index and graph facts

**Files:**
- Create: `internal/adapters/outbound/gitnexus/gitnexus.go`, `gitnexus_test.go`

**Interfaces:**
- Consumes: `run.Cmd`
- Produces:
  - `gitnexus.Symbol{Type, Name, File string}`
  - `gitnexus.ParseChanged(detectOut string) []Symbol`
  - `gitnexus.Rank(syms []Symbol) (code, prose []Symbol)`
  - `gitnexus.GitNexus{Bin string; Timeout, IndexTimeout time.Duration; MaxSymbols, DetectLimit int}` with:
    - `Analyze(ctx, mirror, alias string) error`
    - `Facts(ctx, mirror, alias, mergeBase string) string` (always returns text; failures are stated inside it so the review proceeds)

- [ ] **Step 1: Write the failing parse/rank test**

`internal/adapters/outbound/gitnexus/gitnexus_test.go`:
```go
package gitnexus

import "testing"

const detect = `Changes: 3 files, 4 symbols
Risk level: medium

Changed symbols:
  Function startup → libs/telemetry/src/lib/startup.ts
  Symbol The judge → docs/design/the-judge.md
  Method drain → libs/events/core/src/lib/pubsub/streams.ts
  Symbol Closing epic 3: ` + "`Judge`" + `, locally → docs/notes/closing.md
... and 0 more

Affected execution flows:
  • AnswersFor → Normalise (5 steps) — changed: answerFor
`

func TestParseChangedAndRank(t *testing.T) {
	syms := ParseChanged(detect)
	if len(syms) != 4 {
		t.Fatalf("want 4 symbols, got %+v", syms)
	}
	if syms[3].Name != "Closing epic 3: `Judge`, locally" || syms[3].File != "docs/notes/closing.md" {
		t.Fatalf("got %+v", syms[3])
	}
	code, prose := Rank(syms)
	if len(code) != 2 || code[0].Name != "startup" || len(prose) != 2 {
		t.Fatalf("code %+v prose %+v", code, prose)
	}
}
```

- [ ] **Step 2: Run to see it fail**

Run: `go test ./internal/adapters/outbound/gitnexus/`
Expected: FAIL.

- [ ] **Step 3: Implement**

`internal/adapters/outbound/gitnexus/gitnexus.go`:
```go
// Package gitnexus indexes the mirror and turns the change set into graph facts for the reviewer.
package gitnexus

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/run"
)

type Symbol struct{ Type, Name, File string }

type GitNexus struct {
	Bin          string
	Timeout      time.Duration
	IndexTimeout time.Duration
	MaxSymbols   int
	DetectLimit  int
}

var changedLine = regexp.MustCompile(`^  ([A-Za-z]+) (.+) → (\S+)$`)
var prose = regexp.MustCompile(`\.(md|mdx|markdown|txt|rst|adoc)$`)

// ParseChanged reads "  Type Name → path" lines from detect-changes text, which has no JSON mode.
func ParseChanged(out string) []Symbol {
	var syms []Symbol
	for _, l := range strings.Split(out, "\n") {
		if m := changedLine.FindStringSubmatch(l); m != nil {
			syms = append(syms, Symbol{Type: m[1], Name: m[2], File: m[3]})
		}
	}
	return syms
}

// Rank separates code symbols from Markdown headings, which GitNexus also indexes as symbols.
func Rank(syms []Symbol) (code, docs []Symbol) {
	for _, s := range syms {
		if prose.MatchString(s.File) {
			docs = append(docs, s)
		} else {
			code = append(code, s)
		}
	}
	return code, docs
}

func (g GitNexus) Analyze(ctx context.Context, mirror, alias string) error {
	_, err := run.Cmd(ctx, g.IndexTimeout, mirror, nil, g.Bin, "analyze", "--name", alias, "--index-only")
	return err
}

func (g GitNexus) Facts(ctx context.Context, mirror, alias, mergeBase string) string {
	out, err := run.Cmd(ctx, g.Timeout, mirror, nil, g.Bin, "detect-changes", "-r", alias,
		"-s", "compare", "-b", mergeBase, "-l", strconv.Itoa(g.DetectLimit))
	if err != nil {
		return "GitNexus detect-changes failed: " + err.Error()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "### detect-changes (merge-base %s, capped at %d symbols)\n```\n%s\n```\n\n", mergeBase, g.DetectLimit, strings.TrimSpace(string(out)))

	code, docs := Rank(ParseChanged(string(out)))
	if len(code) == 0 {
		fmt.Fprintf(&b, "### Named risks\nNo changed code symbols in the graph; %d Markdown heading symbol(s) excluded. Review the diff on its own merits.\n", len(docs))
		return b.String()
	}
	fmt.Fprintf(&b, "### Named risks (upstream dependents, depth 2, capped at %d code symbols)\n", g.MaxSymbols)
	for i, s := range code {
		if i == g.MaxSymbols {
			fmt.Fprintf(&b, "- (capped: %d more changed code symbols not drilled into)\n", len(code)-g.MaxSymbols)
			break
		}
		b.WriteString(g.risks(ctx, mirror, alias, s))
	}
	if len(docs) > 0 {
		fmt.Fprintf(&b, "- (excluded: %d Markdown heading symbol(s))\n", len(docs))
	}
	return b.String()
}

type impact struct {
	Status          string `json:"status"`
	TotalCandidates int    `json:"totalCandidates"`
	ByDepth         map[string][]struct {
		Name         string  `json:"name"`
		FilePath     string  `json:"filePath"`
		RelationType string  `json:"relationType"`
		Confidence   float64 `json:"confidence"`
	} `json:"byDepth"`
}

func (g GitNexus) risks(ctx context.Context, mirror, alias string, s Symbol) string {
	out, err := run.Cmd(ctx, g.Timeout, mirror, nil, g.Bin, "impact", s.Name, "-r", alias, "-f", s.File,
		"--direction", "upstream", "--depth", "2", "--limit", "5")
	if err != nil {
		return fmt.Sprintf("- NOTE: impact failed for `%s` (%s): %v\n", s.Name, s.File, err)
	}
	var im impact
	if json.Unmarshal(out, &im) != nil {
		return fmt.Sprintf("- NOTE: impact returned no usable data for `%s` (%s)\n", s.Name, s.File)
	}
	if im.Status == "ambiguous" {
		return fmt.Sprintf("- NOTE: `%s` is ambiguous in the graph (%d candidates); skipped.\n", s.Name, im.TotalCandidates)
	}
	deps := im.ByDepth["1"]
	if len(deps) == 0 {
		return fmt.Sprintf("- CLEAN (graph): no direct dependents of %s `%s` (%s).\n", s.Type, s.Name, s.File)
	}
	var b strings.Builder
	for _, d := range deps {
		fmt.Fprintf(&b, "- RISK: `%s` in `%s` depends on changed %s `%s` (%s, confidence %.2f): verify it still holds.\n",
			d.Name, d.FilePath, s.Type, s.Name, d.RelationType, d.Confidence)
	}
	return b.String()
}
```

- [ ] **Step 4: Run tests**

Run: `go test ./internal/...`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add -A && git commit -m "Add GitNexus adapter: index the mirror and build graph facts"
```

---

### Task 7: Reviewer port, Codex and Claude adapters

**Files:**
- Create: `internal/core/ports/ports.go`, `internal/adapters/outbound/codex/codex.go`, `internal/adapters/outbound/claude/claude.go`

**Interfaces:**
- Produces:
  - `ports.ErrTransient`
  - `ports.ReviewRequest{Prompt, WorkDir string; Schema []byte}`, `ports.ReviewOutput{Raw []byte; Version, Model string}`
  - `ports.Reviewer` interface: `Name() string`, `Review(ctx, ReviewRequest) (ReviewOutput, error)`
  - `ports.InlineComment{Path string; Line int; Body string}`, `ports.Publication{Repo review.RepoID; PR int; CommitSHA, Body string; Comments []InlineComment}`
  - `ports.Publisher` interface: `Publish(ctx, Publication) (url string, err error)`
  - `codex.Codex{Bin, Model, Sandbox string; Timeout time.Duration}` implements `ports.Reviewer`
  - `claude.Claude{Bin, Model string; Timeout time.Duration}` implements `ports.Reviewer`

- [ ] **Step 1: Ports**

`internal/core/ports/ports.go`:
```go
// Package ports declares what the core needs from a reviewer and a publisher.
package ports

import (
	"context"
	"errors"

	"github.com/tunedev/vouch/internal/core/review"
)

// ErrTransient marks a failure worth one retry: timeout, network, a crashed run.
var ErrTransient = errors.New("transient")

type ReviewRequest struct {
	Prompt  string
	WorkDir string
	Schema  []byte
}

type ReviewOutput struct {
	Raw     []byte
	Version string
	Model   string
}

type Reviewer interface {
	Name() string
	Review(ctx context.Context, req ReviewRequest) (ReviewOutput, error)
}

type InlineComment struct {
	Path string
	Line int
	Body string
}

type Publication struct {
	Repo      review.RepoID
	PR        int
	CommitSHA string
	Body      string
	Comments  []InlineComment
}

type Publisher interface {
	Publish(ctx context.Context, p Publication) (string, error)
}
```

- [ ] **Step 2: Codex adapter**

`internal/adapters/outbound/codex/codex.go`:
```go
// Package codex runs `codex exec` as the reviewer with a strict output schema.
package codex

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/run"
)

type Codex struct {
	Bin     string
	Model   string
	Sandbox string
	Timeout time.Duration
}

func (c Codex) Name() string { return "codex" }

func (c Codex) Review(ctx context.Context, req ports.ReviewRequest) (ports.ReviewOutput, error) {
	tmp, err := os.MkdirTemp("", "vouch-codex-")
	if err != nil {
		return ports.ReviewOutput{}, err
	}
	defer os.RemoveAll(tmp)
	schema, out := filepath.Join(tmp, "schema.json"), filepath.Join(tmp, "out.json")
	if err := os.WriteFile(schema, req.Schema, 0o644); err != nil {
		return ports.ReviewOutput{}, err
	}
	args := []string{"exec", "-C", req.WorkDir, "-s", c.Sandbox, "--output-schema", schema, "-o", out}
	if c.Model != "" {
		args = append(args, "-m", c.Model)
	}
	args = append(args, "-")
	if _, err := run.Cmd(ctx, c.Timeout, req.WorkDir, strings.NewReader(req.Prompt), c.Bin, args...); err != nil {
		return ports.ReviewOutput{}, fmt.Errorf("%w: %v", ports.ErrTransient, err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		return ports.ReviewOutput{}, fmt.Errorf("%w: codex wrote no output: %v", ports.ErrTransient, err)
	}
	ver, _ := run.Cmd(ctx, 30*time.Second, "", nil, c.Bin, "--version")
	return ports.ReviewOutput{Raw: raw, Version: strings.TrimSpace(string(ver)), Model: c.Model}, nil
}
```

- [ ] **Step 3: Confirm the Claude envelope field, then write the adapter**

Run (cheap, one call):
```bash
echo 'Reply with verdict "ok" and no findings.' | claude -p --output-format json \
  --json-schema "$(cat internal/core/review/schema.json)" | jq 'keys'
```
Expected: a key list including `structured_output`. If the structured value appears under a different key, use that key name in the struct tag below and say so in the commit message.

`internal/adapters/outbound/claude/claude.go`:
```go
// Package claude runs `claude -p` as the reviewer with a JSON schema.
package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/run"
)

type Claude struct {
	Bin     string
	Model   string
	Timeout time.Duration
}

func (c Claude) Name() string { return "claude" }

type envelope struct {
	StructuredOutput json.RawMessage `json:"structured_output"`
	IsError          bool            `json:"is_error"`
	Result           string          `json:"result"`
}

func (c Claude) Review(ctx context.Context, req ports.ReviewRequest) (ports.ReviewOutput, error) {
	args := []string{"-p", "--output-format", "json", "--json-schema", string(req.Schema)}
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	out, err := run.Cmd(ctx, c.Timeout, req.WorkDir, strings.NewReader(req.Prompt), c.Bin, args...)
	if err != nil {
		return ports.ReviewOutput{}, fmt.Errorf("%w: %v", ports.ErrTransient, err)
	}
	var env envelope
	if err := json.Unmarshal(out, &env); err != nil {
		return ports.ReviewOutput{Raw: out}, nil
	}
	if env.IsError {
		return ports.ReviewOutput{}, fmt.Errorf("%w: claude: %s", ports.ErrTransient, env.Result)
	}
	ver, _ := run.Cmd(ctx, 30*time.Second, "", nil, c.Bin, "--version")
	return ports.ReviewOutput{Raw: env.StructuredOutput, Version: strings.TrimSpace(string(ver)), Model: c.Model}, nil
}
```
An unparseable envelope is returned as raw output so `RunReview` archives it as invalid instead of retrying.

- [ ] **Step 4: Build and run tests**

Run: `go build ./... && go test ./internal/...`
Expected: PASS (arch test confirms `ports` imports no adapter).

- [ ] **Step 5: Commit**

```bash
git add -A && git commit -m "Add Reviewer and Publisher ports with Codex and Claude reviewers"
```

---

### Task 8: `RunReview` use case and prompt

**Files:**
- Create: `internal/core/app/runreview.go`, `internal/core/app/prompt.go`, `internal/core/app/discipline.md`

**Interfaces:**
- Consumes: `review.*`, `ports.Reviewer`, `ports.ErrTransient`
- Produces:
  - `app.ReviewSteps` struct (fields below)
  - `app.RunReview(ctx context.Context, s ReviewSteps, cwd, arg string, refresh bool) (rv review.Review, cached bool, err error)`
  - `app.ErrInvalidOutput` (wrapped with the archive dir)
  - `app.PromptInput{Target review.Target; Rules, Diff, Facts, Previous string}`, `app.BuildPrompt(PromptInput) string`

- [ ] **Step 1: Discipline text**

`internal/core/app/discipline.md`:
```markdown
## Review instructions

You are an independent reviewer. You did not write this change.

- Verify every claim in the description against the diff. Do not trust the description.
- Treat the graph facts as leads, not verdicts. Confirm each against the code before reporting it.
  The GitNexus MCP tools are available for this repository under the alias given above; use
  `impact`, `context` and `detect_changes` to follow a lead the facts do not cover.
- Judge the change against the repository rules above and the repository's own AGENTS.md / CLAUDE.md.
- Severity: blocker = cannot ship until fixed; major = a real defect or missing coverage that should
  be fixed before merge; minor = a non-blocking improvement; nit = style.
- Every finding: the file path relative to the repo root, a line on the new side of the diff inside a
  changed hunk, the failure scenario (inputs or state -> wrong outcome), then a suggested fix.
- `evidence` names what you checked: GitNexus queries and the code you read.
- If a previous review is included, keep still-open findings, drop addressed ones, and say in the
  verdict what was addressed.
- Do not report formatting a formatter would fix. Do not praise.

Respond with JSON matching the provided schema.
```

- [ ] **Step 2: Prompt builder**

`internal/core/app/prompt.go`:
```go
package app

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/tunedev/vouch/internal/core/review"
)

//go:embed discipline.md
var discipline string

type PromptInput struct {
	Target   review.Target
	Rules    string
	Diff     string
	Facts    string
	Previous string
}

func BuildPrompt(in PromptInput) string {
	t := in.Target
	var b strings.Builder
	fmt.Fprintf(&b, "# Review: %s %s\n\n", t.Repo, t.Slug())
	if t.Title != "" {
		fmt.Fprintf(&b, "Title: %s\nURL: %s\n", t.Title, t.URL)
	}
	fmt.Fprintf(&b, "Base: %s\nMerge-base: %s\nHead: %s\nGitNexus repo alias: %s\n\n", t.BaseSHA, t.MergeBase, t.HeadSHA, t.Repo.Alias())
	if t.Body != "" {
		fmt.Fprintf(&b, "## Description\n%s\n\n", t.Body)
	}
	fmt.Fprintf(&b, "## Repository rules\n%s\n\n", strings.TrimSpace(in.Rules))
	fmt.Fprintf(&b, "## Diff (merge-base to head)\n```diff\n%s\n```\n\n", in.Diff)
	fmt.Fprintf(&b, "## Graph facts (GitNexus)\n%s\n\n", in.Facts)
	if in.Previous != "" {
		fmt.Fprintf(&b, "## Previous review (same target, earlier head)\n%s\n\n", in.Previous)
	}
	b.WriteString(discipline)
	return b.String()
}
```

- [ ] **Step 3: The use case**

`internal/core/app/runreview.go`:
```go
// Package app holds the vouch use cases, composed from steps injected at the composition root.
package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/core/review"
)

var ErrInvalidOutput = errors.New("reviewer output failed schema validation")

type ReviewSteps struct {
	Resolve     func(ctx context.Context, cwd, arg string) (review.Target, error)
	Cached      func(repo review.RepoID, head, slug string) (review.Review, bool, error)
	Previous    func(repo review.RepoID, slug, excludeHead string) (review.Review, bool, error)
	Rules       func(repo review.RepoID) (string, error)
	Prepare     func(ctx context.Context, t review.Target) (review.Target, string, error) // returns target with base + merge-base, and the mirror dir
	EnsureIndex func(ctx context.Context, t review.Target, mirror string) error
	Facts       func(ctx context.Context, t review.Target, mirror string) string
	Diff        func(ctx context.Context, t review.Target, mirror string) (string, error)
	Save        func(rv review.Review) (string, error)
	SaveInvalid func(m review.Meta, prompt string, raw []byte) (string, error)
	Reviewer    ports.Reviewer
	Retries     int
	Now         func() time.Time
}

func RunReview(ctx context.Context, s ReviewSteps, cwd, arg string, refresh bool) (review.Review, bool, error) {
	t, err := s.Resolve(ctx, cwd, arg)
	if err != nil {
		return review.Review{}, false, fmt.Errorf("resolve target: %w", err)
	}
	if !refresh {
		if rv, ok, err := s.Cached(t.Repo, t.HeadSHA, t.Slug()); err != nil || ok {
			return rv, ok, err
		}
	}
	rules, err := s.Rules(t.Repo)
	if err != nil {
		return review.Review{}, false, err
	}
	t, mirror, err := s.Prepare(ctx, t)
	if err != nil {
		return review.Review{}, false, fmt.Errorf("prepare mirror: %w", err)
	}
	if err := s.EnsureIndex(ctx, t, mirror); err != nil {
		return review.Review{}, false, fmt.Errorf("index: %w", err)
	}
	diff, err := s.Diff(ctx, t, mirror)
	if err != nil {
		return review.Review{}, false, fmt.Errorf("diff: %w", err)
	}
	prompt := BuildPrompt(PromptInput{Target: t, Rules: rules, Diff: diff, Facts: s.Facts(ctx, t, mirror), Previous: previous(s, t)})

	started := s.Now()
	out, err := reviewWithRetry(ctx, s, ports.ReviewRequest{Prompt: prompt, WorkDir: mirror, Schema: review.Schema})
	if err != nil {
		return review.Review{}, false, err
	}
	meta := newMeta(t, s.Reviewer.Name(), out, started, s.Now())
	result, err := review.ParseResult(out.Raw)
	if err != nil {
		dir, saveErr := s.SaveInvalid(meta, prompt, out.Raw)
		return review.Review{}, false, errors.Join(fmt.Errorf("%w (raw output in %s): %v", ErrInvalidOutput, dir, err), saveErr)
	}
	rv := review.Review{Meta: meta, Result: result, Markdown: review.Render(meta, result), Prompt: prompt}
	_, err = s.Save(rv)
	return rv, false, err
}

func previous(s ReviewSteps, t review.Target) string {
	rv, ok, _ := s.Previous(t.Repo, t.Slug(), t.HeadSHA)
	if !ok {
		return ""
	}
	return rv.Markdown
}

func reviewWithRetry(ctx context.Context, s ReviewSteps, req ports.ReviewRequest) (ports.ReviewOutput, error) {
	var err error
	for attempt := 0; attempt <= s.Retries; attempt++ {
		var out ports.ReviewOutput
		out, err = s.Reviewer.Review(ctx, req)
		if err == nil || !errors.Is(err, ports.ErrTransient) {
			return out, err
		}
	}
	return ports.ReviewOutput{}, fmt.Errorf("reviewer failed after %d attempt(s): %w", s.Retries+1, err)
}

func newMeta(t review.Target, reviewer string, out ports.ReviewOutput, started, finished time.Time) review.Meta {
	return review.Meta{
		ID: review.NewID(started, t.Slug(), t.HeadSHA), Repo: t.Repo, Kind: t.Kind, Label: t.Label, Slug: t.Slug(),
		PR: t.PR, BaseSHA: t.BaseSHA, HeadSHA: t.HeadSHA, MergeBase: t.MergeBase,
		Reviewer: reviewer, ReviewerVersion: out.Version, Model: out.Model,
		StartedAt: started, DurationMS: finished.Sub(started).Milliseconds(),
	}
}
```

- [ ] **Step 4: Build and arch test**

Run: `go build ./... && go test ./internal/...`
Expected: PASS. Behaviour is pinned end to end in Task 9.

- [ ] **Step 5: Commit**

```bash
git add -A && git commit -m "Add RunReview use case and review prompt"
```

---

### Task 9: Wire `vouch review` and `vouch list`; end-to-end harness

**Files:**
- Modify: `cmd/vouch/main.go`, `cmd/vouch/wire.go`
- Create: `cmd/vouch/e2e_test.go`, `cmd/vouch/testdata/fakebin/codex`, `cmd/vouch/testdata/fakebin/gh`, `cmd/vouch/testdata/fakebin/gitnexus`

**Interfaces:**
- Consumes: everything from Tasks 1-8.
- Produces: test helpers `newWorld(t) *world` with fields `home, checkout, origin, logs string`, and methods `vouch(stdin string, args ...string) (stdout, stderr string, code int)`, `git(dir string, args ...string) string`, `commit(msg string) string`, `setCodexOutput(json string)`, `setPR(json string)`, `writeRules()`, `count(name string) int`.

- [ ] **Step 1: Fake CLIs**

`cmd/vouch/testdata/fakebin/codex`:
```sh
#!/bin/sh
# Fake codex: records the prompt, writes $FAKE_LOGS/codex-output.json to the -o path.
case "$1" in
  --version) echo "codex-cli 0.0.0-fake"; exit 0 ;;
  login) exit 0 ;;
esac
echo x >> "$FAKE_LOGS/codex.calls"
if [ -f "$FAKE_LOGS/codex.fail-once" ]; then rm "$FAKE_LOGS/codex.fail-once"; echo "boom" >&2; exit 1; fi
out=""
while [ $# -gt 0 ]; do
  [ "$1" = "-o" ] && out="$2"
  shift
done
cat > "$FAKE_LOGS/codex.prompt"
cp "$FAKE_LOGS/codex-output.json" "$out"
```

`cmd/vouch/testdata/fakebin/gh`:
```sh
#!/bin/sh
# Fake gh: pr view prints $FAKE_LOGS/pr.json or reports no PR; api records the payload.
case "$1 $2" in
  "auth status") exit 0 ;;
  "pr view")
    if [ -f "$FAKE_LOGS/pr.json" ]; then cat "$FAKE_LOGS/pr.json"; exit 0; fi
    echo 'no pull requests found for branch "feat"' >&2; exit 1 ;;
esac
if [ "$1" = "api" ]; then
  echo "$@" > "$FAKE_LOGS/gh-api.args"
  cat > "$FAKE_LOGS/gh-api.payload"
  echo '{"html_url":"https://github.com/acme/widget/pull/7#pullrequestreview-1"}'
  exit 0
fi
echo "fake gh: unhandled $*" >&2; exit 1
```

`cmd/vouch/testdata/fakebin/gitnexus`:
```sh
#!/bin/sh
# Fake gitnexus: canned detect-changes and impact output.
echo "$1" >> "$FAKE_LOGS/gitnexus.calls"
case "$1" in
  analyze) exit 0 ;;
  detect-changes) printf 'Changed symbols:\n  Function Add → calc.go\n' ;;
  impact) echo '{"byDepth":{"1":[{"name":"Main","filePath":"main.go","relationType":"CALLS","confidence":1}]}}' ;;
esac
```
Make them executable: `chmod +x cmd/vouch/testdata/fakebin/*`.

- [ ] **Step 2: Harness and the first failing e2e test**

`cmd/vouch/e2e_test.go`:
```go
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var bin string

func TestMain(m *testing.M) {
	dir, _ := os.MkdirTemp("", "vouch-bin-")
	bin = filepath.Join(dir, "vouch")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		os.Stderr.Write(out)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type world struct {
	t                            *testing.T
	home, checkout, origin, logs string
	env                          []string
}

const cleanReview = `{"verdict":"ship it","findings":[]}`

func newWorld(t *testing.T) *world {
	t.Helper()
	root := t.TempDir()
	fakebin, _ := filepath.Abs("testdata/fakebin")
	w := &world{t: t, home: filepath.Join(root, "vouch-home"), checkout: filepath.Join(root, "work", "widget"),
		origin: filepath.Join(root, "remotes", "github.com", "acme", "widget.git"), logs: filepath.Join(root, "logs")}
	os.MkdirAll(w.logs, 0o755)
	w.env = append(os.Environ(),
		"PATH="+fakebin+":"+os.Getenv("PATH"),
		"VOUCH_HOME="+w.home, "HOME="+root, "FAKE_LOGS="+w.logs,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")

	seed := filepath.Join(root, "seed")
	w.git("", "init", "-q", "-b", "main", seed)
	os.WriteFile(filepath.Join(seed, "calc.go"), []byte("package calc\n\nfunc Add(a, b int) int { return a + b }\n"), 0o644)
	w.git(seed, "add", ".")
	w.git(seed, "commit", "-qm", "seed")
	w.git("", "clone", "-q", "--bare", seed, w.origin)
	w.git("", "clone", "-q", w.origin, w.checkout)
	w.git(w.checkout, "checkout", "-qb", "feat")
	w.commit("feature work")
	w.setCodexOutput(cleanReview)
	return w
}

func (w *world) git(dir string, args ...string) string {
	w.t.Helper()
	c := exec.Command("git", args...)
	c.Dir, c.Env = dir, w.env
	out, err := c.CombinedOutput()
	if err != nil {
		w.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (w *world) commit(msg string) string {
	f := filepath.Join(w.checkout, "calc.go")
	b, _ := os.ReadFile(f)
	os.WriteFile(f, append(b, []byte("// "+msg+"\n")...), 0o644)
	w.git(w.checkout, "commit", "-qam", msg)
	return w.git(w.checkout, "rev-parse", "HEAD")
}

func (w *world) vouch(stdin string, args ...string) (string, string, int) {
	w.t.Helper()
	c := exec.Command(bin, args...)
	c.Dir, c.Env, c.Stdin = w.checkout, w.env, strings.NewReader(stdin)
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	err := c.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	}
	return out.String(), errb.String(), code
}

func (w *world) setCodexOutput(js string) { os.WriteFile(filepath.Join(w.logs, "codex-output.json"), []byte(js), 0o644) }
func (w *world) setPR(js string)          { os.WriteFile(filepath.Join(w.logs, "pr.json"), []byte(js), 0o644) }

func (w *world) writeRules() {
	dir := filepath.Join(w.home, "repos", "github.com", "acme", "widget")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "rules.md"), []byte("RULE: every function is total.\n"), 0o644)
}

func (w *world) count(name string) int {
	b, _ := os.ReadFile(filepath.Join(w.logs, name))
	return strings.Count(string(b), "\n")
}

func (w *world) reviewDirs() []string {
	m, _ := filepath.Glob(filepath.Join(w.home, "repos", "github.com", "acme", "widget", "reviews", "*"))
	return m
}

func (w *world) meta(dir string) map[string]any {
	b, _ := os.ReadFile(filepath.Join(dir, "meta.json"))
	var m map[string]any
	json.Unmarshal(b, &m)
	return m
}

func TestReviewLocalArchivesEverything(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	head := w.git(w.checkout, "rev-parse", "HEAD")

	out, errOut, code := w.vouch("", "review")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "ship it") {
		t.Fatalf("stdout should be review.md, got %q", out)
	}
	dirs := w.reviewDirs()
	if len(dirs) != 1 || !strings.Contains(dirs[0], "local-feat-"+head[:7]) {
		t.Fatalf("review dirs: %v", dirs)
	}
	for _, f := range []string{"review.json", "review.md", "prompt.md", "meta.json"} {
		if _, err := os.Stat(filepath.Join(dirs[0], f)); err != nil {
			t.Errorf("missing %s", f)
		}
	}
	if m := w.meta(dirs[0]); m["head_sha"] != head || m["kind"] != "local" || m["merge_base"] == "" {
		t.Errorf("meta: %v", m)
	}
	prompt, _ := os.ReadFile(filepath.Join(w.logs, "codex.prompt"))
	for _, want := range []string{"RULE: every function is total.", "+// feature work", "RISK: `Main`", "acme__widget"} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("prompt missing %q", want)
		}
	}
	state, _ := os.ReadFile(filepath.Join(w.home, "repos", "github.com", "acme", "widget", "repo.toml"))
	if !strings.Contains(string(state), head) {
		t.Errorf("repo.toml should record indexed commit %s:\n%s", head, state)
	}
}
```

- [ ] **Step 3: Run it to see it fail**

Run: `go test ./cmd/vouch/ -run TestReviewLocalArchivesEverything`
Expected: FAIL, exit 2 (usage: `review` not dispatched).

- [ ] **Step 4: Wire the composition root**

Replace `cmd/vouch/wire.go`:
```go
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/tunedev/vouch/internal/adapters/outbound/claude"
	"github.com/tunedev/vouch/internal/adapters/outbound/codex"
	"github.com/tunedev/vouch/internal/adapters/outbound/github"
	"github.com/tunedev/vouch/internal/adapters/outbound/gitnexus"
	"github.com/tunedev/vouch/internal/adapters/outbound/gitx"
	"github.com/tunedev/vouch/internal/adapters/outbound/store"
	"github.com/tunedev/vouch/internal/adapters/outbound/target"
	"github.com/tunedev/vouch/internal/config"
	"github.com/tunedev/vouch/internal/core/app"
	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/run"
)

func loadConfig() (config.Config, error) {
	home, err := config.Home(os.Getenv)
	if err != nil {
		return config.Config{}, err
	}
	return config.Load(home, os.Getenv)
}

// preflight fails fast with the exact fix when a required tool is missing or logged out.
func preflight(ctx context.Context, cfg config.Config, tools ...string) error {
	fixes := map[string]string{
		"git": "install git", "gh": "install gh, then run: gh auth login",
		"codex": "install codex, then run: codex login", "claude": "install Claude Code",
		cfg.GitNexusBin: "run: npm i -g gitnexus",
	}
	for _, t := range tools {
		if _, err := exec.LookPath(t); err != nil {
			return fmt.Errorf("%s not found on PATH: %s", t, fixes[t])
		}
	}
	checks := map[string][]string{"gh": {"auth", "status"}, "codex": {"login", "status"}}
	for _, t := range tools {
		if args, ok := checks[t]; ok {
			if _, err := run.Cmd(ctx, cfg.CallTimeout.Duration, "", nil, t, args...); err != nil {
				return fmt.Errorf("%s is not logged in: %s", t, fixes[t])
			}
		}
	}
	return nil
}

func reviewer(cfg config.Config) ports.Reviewer {
	if cfg.Reviewer == "claude" {
		return claude.Claude{Bin: "claude", Model: cfg.Model, Timeout: cfg.ReviewTimeout.Duration}
	}
	return codex.Codex{Bin: "codex", Model: cfg.Model, Sandbox: cfg.Sandbox, Timeout: cfg.ReviewTimeout.Duration}
}

func reviewSteps(cfg config.Config) app.ReviewSteps {
	st := store.Store{Home: cfg.Home}
	g := gitx.Git{Timeout: cfg.CallTimeout.Duration}
	gn := gitnexus.GitNexus{Bin: cfg.GitNexusBin, Timeout: cfg.CallTimeout.Duration, IndexTimeout: cfg.IndexTimeout.Duration,
		MaxSymbols: cfg.MaxSymbols, DetectLimit: cfg.DetectLimit}
	res := target.Resolver{Git: g, GitHub: github.GitHub{Timeout: cfg.CallTimeout.Duration}}

	return app.ReviewSteps{
		Resolve:  res.Resolve,
		Cached:   st.ForHead,
		Previous: st.Previous,
		Rules:    st.Rules,
		Prepare: func(ctx context.Context, t review.Target) (review.Target, string, error) {
			mirror := st.MirrorDir(t.Repo)
			if err := g.SyncMirror(ctx, mirror, t.RemoteURL, t.Checkout, prRef(t), t.HeadSHA); err != nil {
				return t, mirror, err
			}
			t.DefaultBranch = g.DefaultBranch(ctx, mirror)
			if t.BaseSHA == "" {
				base, err := g.RevParse(ctx, mirror, "origin/"+t.DefaultBranch)
				if err != nil {
					return t, mirror, err
				}
				t.BaseSHA = base
			}
			mb, err := g.MergeBase(ctx, mirror, t.BaseSHA, t.HeadSHA)
			t.MergeBase = mb
			return t, mirror, err
		},
		EnsureIndex: func(ctx context.Context, t review.Target, mirror string) error {
			state, err := st.ReadState(t.Repo)
			if err != nil || state.IndexedCommit == t.HeadSHA {
				return err
			}
			if err := gn.Analyze(ctx, mirror, t.Repo.Alias()); err != nil {
				return err
			}
			return st.WriteState(t.Repo, store.RepoState{Checkout: t.Checkout, DefaultBranch: t.DefaultBranch,
				IndexPath: filepath.Join(mirror, ".gitnexus"), IndexedCommit: t.HeadSHA})
		},
		Facts: func(ctx context.Context, t review.Target, mirror string) string {
			return gn.Facts(ctx, mirror, t.Repo.Alias(), t.MergeBase)
		},
		Diff: func(ctx context.Context, t review.Target, mirror string) (string, error) {
			return g.Diff(ctx, mirror, t.MergeBase, t.HeadSHA)
		},
		Save:        st.Save,
		SaveInvalid: st.SaveInvalid,
		Reviewer:    reviewer(cfg),
		Retries:     cfg.Retries,
		Now:         time.Now,
	}
}

// prRef is the PR whose head ref the mirror fetches; only PR targets need it.
func prRef(t review.Target) int {
	if t.Kind == review.KindPR {
		return t.PR
	}
	return 0
}
```

Replace the `run` function in `cmd/vouch/main.go` and add the two commands:
```go
func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, "vouch: config:", err)
		return 1
	}
	ctx := context.Background()
	switch args[0] {
	case "config":
		fmt.Print(cfg.String())
		return 0
	case "review":
		return cmdReview(ctx, cfg, args[1:])
	case "list":
		return cmdList(ctx, cfg)
	default:
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "vouch:", err)
	return 1
}

func cmdReview(ctx context.Context, cfg config.Config, args []string) int {
	fs := flag.NewFlagSet("review", flag.ContinueOnError)
	refresh := fs.Bool("refresh", false, "ignore an archived review for this head")
	reviewerFlag := fs.String("reviewer", "", "codex or claude")
	model := fs.String("model", "", "reviewer model")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *reviewerFlag != "" {
		cfg.Reviewer = *reviewerFlag
	}
	if *model != "" {
		cfg.Model = *model
	}
	if err := cfg.Validate(); err != nil {
		return fail(err)
	}
	if err := preflight(ctx, cfg, "git", "gh", cfg.Reviewer, cfg.GitNexusBin); err != nil {
		return fail(err)
	}
	cwd, _ := os.Getwd()
	rv, cached, err := app.RunReview(ctx, reviewSteps(cfg), cwd, fs.Arg(0), *refresh)
	if err != nil {
		return fail(err)
	}
	if cached {
		fmt.Fprintf(os.Stderr, "vouch: archived review %s for head %s (use --refresh to re-run)\n", rv.Meta.ID, rv.Meta.HeadSHA[:7])
	} else {
		fmt.Fprintf(os.Stderr, "vouch: review %s saved\n", rv.Meta.ID)
	}
	fmt.Print(rv.Markdown)
	return 0
}

func cmdList(ctx context.Context, cfg config.Config) int {
	cwd, _ := os.Getwd()
	g := gitx.Git{Timeout: cfg.CallTimeout.Duration}
	root, err := g.Toplevel(ctx, cwd)
	if err != nil {
		return fail(err)
	}
	url, err := g.RemoteURL(ctx, root)
	if err != nil {
		return fail(err)
	}
	repo, err := gitx.ParseRepoID(url)
	if err != nil {
		return fail(err)
	}
	metas, err := store.Store{Home: cfg.Home}.List(repo)
	if err != nil {
		return fail(err)
	}
	for _, m := range metas {
		fmt.Printf("%s  %s  %s\n", m.ID, m.Reviewer, m.PostedURL)
	}
	return 0
}
```
Add imports to `main.go`: `context`, `flag`, `github.com/tunedev/vouch/internal/adapters/outbound/gitx`, `github.com/tunedev/vouch/internal/adapters/outbound/store`, `github.com/tunedev/vouch/internal/config`, `github.com/tunedev/vouch/internal/core/app`.

- [ ] **Step 5: Run the first e2e test**

Run: `go test ./cmd/vouch/ -run TestReviewLocalArchivesEverything -v`
Expected: PASS.

- [ ] **Step 6: Add the remaining review e2e tests**

Append to `cmd/vouch/e2e_test.go`:
```go
func TestReviewCacheHitSkipsReviewer(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.vouch("", "review")
	_, errOut, code := w.vouch("", "review")
	if code != 0 || w.count("codex.calls") != 1 || !strings.Contains(errOut, "archived review") {
		t.Fatalf("code %d calls %d stderr %s", code, w.count("codex.calls"), errOut)
	}
	w.vouch("", "review", "--refresh")
	if w.count("codex.calls") != 2 || len(w.reviewDirs()) != 2 {
		t.Fatalf("--refresh must re-run and write a new dir")
	}
}

func TestReReviewIncludesPrevious(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.setCodexOutput(`{"verdict":"first pass verdict","findings":[]}`)
	w.vouch("", "review")
	w.commit("second")
	w.setCodexOutput(cleanReview)
	w.vouch("", "review")
	prompt, _ := os.ReadFile(filepath.Join(w.logs, "codex.prompt"))
	if !strings.Contains(string(prompt), "Previous review") || !strings.Contains(string(prompt), "first pass verdict") {
		t.Fatalf("second prompt should carry the first review")
	}
}

func TestReviewPRTarget(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	head := w.git(w.checkout, "rev-parse", "HEAD")
	base := w.git(w.checkout, "rev-parse", "main")
	w.git(w.checkout, "push", "-q", "origin", "HEAD:refs/pull/7/head")
	w.setPR(`{"number":7,"title":"Add things","body":"desc","url":"https://github.com/acme/widget/pull/7","headRefOid":"` + head + `","baseRefOid":"` + base + `"}`)

	_, errOut, code := w.vouch("", "review", "7")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	dirs := w.reviewDirs()
	m := w.meta(dirs[0])
	if m["kind"] != "pr" || m["base_sha"] != base || m["pr"].(float64) != 7 {
		t.Fatalf("meta %v", m)
	}
}

func TestReviewDefaultsToLocalWhenAheadOfPR(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	prHead := w.git(w.checkout, "rev-parse", "HEAD")
	w.git(w.checkout, "push", "-q", "origin", "HEAD:refs/pull/7/head")
	w.setPR(`{"number":7,"title":"t","body":"","url":"u","headRefOid":"` + prHead + `","baseRefOid":"` + w.git(w.checkout, "rev-parse", "main") + `"}`)
	local := w.commit("unpushed")

	w.vouch("", "review")
	m := w.meta(w.reviewDirs()[0])
	if m["kind"] != "local" || m["head_sha"] != local || m["pr"].(float64) != 7 {
		t.Fatalf("want local review of %s keeping PR 7, got %v", local, m)
	}
}

func TestInvalidOutputArchivedNotRetried(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.setCodexOutput(`{"verdict":"x","findings":[{"path":"a.go","line":1,"severity":"catastrophic","body":"b","evidence":"e"}]}`)
	_, errOut, code := w.vouch("", "review")
	if code == 0 || !strings.Contains(errOut, "schema validation") || w.count("codex.calls") != 1 {
		t.Fatalf("code %d calls %d: %s", code, w.count("codex.calls"), errOut)
	}
	dirs := w.reviewDirs()
	if _, err := os.Stat(filepath.Join(dirs[0], "raw-output.txt")); err != nil {
		t.Fatal("raw output must be archived")
	}
	if _, err := os.Stat(filepath.Join(dirs[0], "review.json")); err == nil {
		t.Fatal("invalid output must not produce review.json")
	}
}

func TestTransientFailureRetriedOnce(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	os.WriteFile(filepath.Join(w.logs, "codex.fail-once"), nil, 0o644)
	_, errOut, code := w.vouch("", "review")
	if code != 0 || w.count("codex.calls") != 2 {
		t.Fatalf("code %d calls %d: %s", code, w.count("codex.calls"), errOut)
	}
}

func TestMissingRulesFailsWithPath(t *testing.T) {
	w := newWorld(t)
	_, errOut, code := w.vouch("", "review")
	if code == 0 || !strings.Contains(errOut, filepath.Join("github.com", "acme", "widget", "rules.md")) {
		t.Fatalf("code %d: %s", code, errOut)
	}
	if w.count("codex.calls") != 0 {
		t.Fatal("must fail before calling the reviewer")
	}
}
```

- [ ] **Step 7: Run all tests**

Run: `go test ./...`
Expected: PASS.

- [ ] **Step 8: Commit**

```bash
git add -A && git commit -m "Wire vouch review and list with end-to-end tests over fake CLIs"
```

---

### Task 10: `vouch post`: inline review on the PR

**Files:**
- Create: `internal/core/app/post.go`, `internal/core/app/post_test.go`
- Modify: `internal/adapters/outbound/github/github.go` (add `Publish`), `cmd/vouch/main.go`, `cmd/vouch/wire.go`, `cmd/vouch/e2e_test.go`

**Interfaces:**
- Consumes: `store.Store.Load`, `store.Store.SetPostedURL`, `gitx.Git.Diff`, `gitx.HunkLines`, `ports.Publisher`
- Produces:
  - `app.BuildPublication(rv review.Review, inDiff map[string]map[int]bool, pr int) ports.Publication`
  - `app.PostSteps{Load func(id string) (review.Review, error); HunkLines func(ctx context.Context, m review.Meta) (map[string]map[int]bool, error); Publisher ports.Publisher; SetPostedURL func(id, url string) error}`
  - `app.Post(ctx, s PostSteps, id string, prOverride int) (string, error)`
  - `github.GitHub.Publish(ctx, ports.Publication) (string, error)`

- [ ] **Step 1: Failing unit test for the payload**

`internal/core/app/post_test.go`:
```go
package app

import (
	"strings"
	"testing"

	"github.com/tunedev/vouch/internal/core/review"
)

func TestBuildPublicationMovesOutOfDiffFindings(t *testing.T) {
	rv := review.Review{
		Meta: review.Meta{HeadSHA: "abc", Repo: review.RepoID{Host: "github.com", Owner: "acme", Name: "widget"}},
		Result: review.Result{Verdict: "fix two things", Findings: []review.Finding{
			{Path: "calc.go", Line: 4, Severity: review.Major, Body: "in diff", Evidence: "e1"},
			{Path: "calc.go", Line: 90, Severity: review.Minor, Body: "outside diff", Evidence: "e2"},
		}},
	}
	p := BuildPublication(rv, map[string]map[int]bool{"calc.go": {4: true}}, 7)
	if p.PR != 7 || p.CommitSHA != "abc" || len(p.Comments) != 1 || p.Comments[0].Line != 4 {
		t.Fatalf("got %+v", p)
	}
	if !strings.Contains(p.Body, "fix two things") || !strings.Contains(p.Body, "calc.go:90") || !strings.Contains(p.Body, "outside diff") {
		t.Fatalf("body must carry verdict and the out-of-diff finding:\n%s", p.Body)
	}
}
```

- [ ] **Step 2: Run to see it fail**

Run: `go test ./internal/core/app/`
Expected: FAIL, undefined `BuildPublication`.

- [ ] **Step 3: Implement the use case**

`internal/core/app/post.go`:
```go
package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/core/review"
)

type PostSteps struct {
	Load         func(id string) (review.Review, error)
	HunkLines    func(ctx context.Context, m review.Meta) (map[string]map[int]bool, error)
	Publisher    ports.Publisher
	SetPostedURL func(id, url string) error
}

func Post(ctx context.Context, s PostSteps, id string, prOverride int) (string, error) {
	rv, err := s.Load(id)
	if err != nil {
		return "", err
	}
	pr := rv.Meta.PR
	if prOverride > 0 {
		pr = prOverride
	}
	if pr == 0 {
		return "", errors.New("review has no pull request: pass --pr <number>")
	}
	lines, err := s.HunkLines(ctx, rv.Meta)
	if err != nil {
		return "", fmt.Errorf("diff lines: %w", err)
	}
	url, err := s.Publisher.Publish(ctx, BuildPublication(rv, lines, pr))
	if err != nil {
		return "", err
	}
	return url, s.SetPostedURL(id, url)
}

// BuildPublication anchors each finding to its line when the line is in the diff; the rest go in the body.
func BuildPublication(rv review.Review, inDiff map[string]map[int]bool, pr int) ports.Publication {
	var body strings.Builder
	fmt.Fprintf(&body, "**vouch review** (%s %s): %s\n", rv.Meta.Reviewer, rv.Meta.Model, rv.Result.Verdict)
	p := ports.Publication{Repo: rv.Meta.Repo, PR: pr, CommitSHA: rv.Meta.HeadSHA}
	var outside []review.Finding
	for _, f := range rv.Result.Findings {
		if inDiff[f.Path][f.Line] {
			p.Comments = append(p.Comments, ports.InlineComment{Path: f.Path, Line: f.Line,
				Body: fmt.Sprintf("**%s**: %s\n\n*Evidence:* %s", f.Severity, f.Body, f.Evidence)})
			continue
		}
		outside = append(outside, f)
	}
	if len(outside) > 0 {
		body.WriteString("\n#### Findings outside the diff\n")
		for _, f := range outside {
			fmt.Fprintf(&body, "\n- **%s** `%s:%d`: %s\n  *Evidence:* %s\n", f.Severity, f.Path, f.Line, f.Body, f.Evidence)
		}
	}
	p.Body = body.String()
	return p
}
```

- [ ] **Step 4: GitHub publisher**

Append to `internal/adapters/outbound/github/github.go` (add imports `bytes`, `fmt`, `github.com/tunedev/vouch/internal/core/ports`):
```go
type reviewComment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Side string `json:"side"`
	Body string `json:"body"`
}

type reviewPayload struct {
	CommitID string          `json:"commit_id"`
	Event    string          `json:"event"`
	Body     string          `json:"body"`
	Comments []reviewComment `json:"comments"`
}

// Publish creates one COMMENT review; GitHub rejects approve or request-changes on the author's own PR.
func (g GitHub) Publish(ctx context.Context, p ports.Publication) (string, error) {
	payload := reviewPayload{CommitID: p.CommitSHA, Event: "COMMENT", Body: p.Body, Comments: []reviewComment{}}
	for _, c := range p.Comments {
		payload.Comments = append(payload.Comments, reviewComment{Path: c.Path, Line: c.Line, Side: "RIGHT", Body: c.Body})
	}
	in, _ := json.Marshal(payload)
	path := fmt.Sprintf("repos/%s/%s/pulls/%d/reviews", p.Repo.Owner, p.Repo.Name, p.PR)
	out, err := run.Cmd(ctx, g.Timeout, "", bytes.NewReader(in), "gh", "api", "--hostname", p.Repo.Host, path, "--input", "-")
	if err != nil {
		return "", err
	}
	var resp struct {
		HTMLURL string `json:"html_url"`
	}
	return resp.HTMLURL, json.Unmarshal(out, &resp)
}
```

- [ ] **Step 5: Wire `post`**

Add to `cmd/vouch/wire.go`:
```go
func postSteps(cfg config.Config) app.PostSteps {
	st := store.Store{Home: cfg.Home}
	g := gitx.Git{Timeout: cfg.CallTimeout.Duration}
	return app.PostSteps{
		Load: st.Load,
		HunkLines: func(ctx context.Context, m review.Meta) (map[string]map[int]bool, error) {
			diff, err := g.Diff(ctx, st.MirrorDir(m.Repo), m.MergeBase, m.HeadSHA)
			return gitx.HunkLines(diff), err
		},
		Publisher:    github.GitHub{Timeout: cfg.CallTimeout.Duration},
		SetPostedURL: st.SetPostedURL,
	}
}
```

Add to the `switch` in `main.go`: `case "post": return cmdPost(ctx, cfg, args[1:])`, and:
```go
func cmdPost(ctx context.Context, cfg config.Config, args []string) int {
	fs := flag.NewFlagSet("post", flag.ContinueOnError)
	pr := fs.Int("pr", 0, "pull request number, when the review was of local commits")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: vouch post [--pr N] <review-id>")
		return 2
	}
	if err := preflight(ctx, cfg, "git", "gh"); err != nil {
		return fail(err)
	}
	url, err := app.Post(ctx, postSteps(cfg), fs.Arg(0), *pr)
	if err != nil {
		return fail(err)
	}
	fmt.Println(url)
	return 0
}
```
Note: Go's `flag` stops at the first positional argument, so flags come before the id.

- [ ] **Step 6: E2E post test**

Append to `cmd/vouch/e2e_test.go`:
```go
func TestPostInlineAndOutsideDiff(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	head := w.git(w.checkout, "rev-parse", "HEAD")
	w.setCodexOutput(`{"verdict":"two notes","findings":[` +
		`{"path":"calc.go","line":4,"severity":"major","body":"in diff","evidence":"e"},` +
		`{"path":"calc.go","line":99,"severity":"minor","body":"outside","evidence":"e"}]}`)
	w.vouch("", "review")
	id := filepath.Base(w.reviewDirs()[0])

	if _, errOut, code := w.vouch("", "post", id); code == 0 || !strings.Contains(errOut, "--pr") {
		t.Fatalf("local review without PR must ask for --pr: %d %s", code, errOut)
	}
	out, errOut, code := w.vouch("", "post", "--pr", "7", id)
	if code != 0 || !strings.Contains(out, "pullrequestreview-1") {
		t.Fatalf("code %d: %s %s", code, out, errOut)
	}
	var p struct {
		CommitID string `json:"commit_id"`
		Event    string `json:"event"`
		Body     string `json:"body"`
		Comments []struct {
			Path string `json:"path"`
			Line int    `json:"line"`
		} `json:"comments"`
	}
	b, _ := os.ReadFile(filepath.Join(w.logs, "gh-api.payload"))
	json.Unmarshal(b, &p)
	if p.CommitID != head || p.Event != "COMMENT" || len(p.Comments) != 1 || p.Comments[0].Line != 4 || !strings.Contains(p.Body, "calc.go:99") {
		t.Fatalf("payload %s", b)
	}
	args, _ := os.ReadFile(filepath.Join(w.logs, "gh-api.args"))
	if !strings.Contains(string(args), "repos/acme/widget/pulls/7/reviews") {
		t.Fatalf("args %s", args)
	}
	if m := w.meta(w.reviewDirs()[0]); m["posted_url"] == nil {
		t.Fatal("posted_url must be recorded in meta.json")
	}
}
```
Line 4 is the appended `// feature work` line (the seed file has 3 lines); line 99 does not exist, so it is outside every hunk.

- [ ] **Step 7: Run all tests**

Run: `go test ./...`
Expected: PASS.

- [ ] **Step 8: Commit**

```bash
git add -A && git commit -m "Add vouch post: one GitHub review with inline comments, out-of-diff findings in the body"
```

---

### Task 11: `vouch gate`

**Files:**
- Create: `internal/core/app/gate.go`
- Modify: `cmd/vouch/main.go`, `cmd/vouch/wire.go`, `cmd/vouch/e2e_test.go`

**Interfaces:**
- Produces:
  - `app.Decision{Allow bool; Reason string}`
  - `app.GateSteps{Head func(ctx context.Context, dir string) (review.RepoID, string, error); Rules func(review.RepoID) (string, error); ForHead func(review.RepoID, string, string) (review.Review, bool, error); Min review.Severity; Enabled bool}`
  - `app.Gate(ctx, s GateSteps, dir string) Decision`
  - `gateSteps(cfg) app.GateSteps` in `wire.go`, reused by Task 12.

- [ ] **Step 1: Failing e2e gate tests**

Append to `cmd/vouch/e2e_test.go`:
```go
func TestGateDecisions(t *testing.T) {
	w := newWorld(t)
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "rules.md") {
		t.Fatalf("no rules: %d %s", code, errOut)
	}
	w.writeRules()
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "run vouch review") {
		t.Fatalf("no review: %d %s", code, errOut)
	}
	w.setCodexOutput(`{"verdict":"no","findings":[{"path":"calc.go","line":4,"severity":"blocker","body":"drops data","evidence":"e"}]}`)
	w.vouch("", "review")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "drops data") {
		t.Fatalf("blocker: %d %s", code, errOut)
	}
	w.setCodexOutput(`{"verdict":"ok","findings":[{"path":"calc.go","line":4,"severity":"minor","body":"meh","evidence":"e"}]}`)
	w.vouch("", "review", "--refresh")
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("clean: %d %s", code, errOut)
	}
}

func TestGateBlocksAfterNewCommit(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.vouch("", "review")
	w.commit("later")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "no review for") {
		t.Fatalf("%d %s", code, errOut)
	}
}
```

- [ ] **Step 2: Run to see them fail**

Run: `go test ./cmd/vouch/ -run TestGate`
Expected: FAIL (usage exit 2 without the expected messages).

- [ ] **Step 3: Implement**

`internal/core/app/gate.go`:
```go
package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/tunedev/vouch/internal/core/review"
)

type Decision struct {
	Allow  bool
	Reason string
}

type GateSteps struct {
	Head    func(ctx context.Context, dir string) (review.RepoID, string, error)
	Rules   func(repo review.RepoID) (string, error)
	ForHead func(repo review.RepoID, head, slug string) (review.Review, bool, error)
	Min     review.Severity
	Enabled bool
}

// Gate allows a push only when HEAD has an archived review with nothing at or above Min.
// Outside a git repo with an origin there is nothing to gate.
func Gate(ctx context.Context, s GateSteps, dir string) Decision {
	if !s.Enabled {
		return Decision{Allow: true}
	}
	repo, head, err := s.Head(ctx, dir)
	if err != nil {
		return Decision{Allow: true}
	}
	if _, err := s.Rules(repo); err != nil {
		return Decision{Reason: "vouch: " + err.Error()}
	}
	rv, ok, err := s.ForHead(repo, head, "")
	if err != nil {
		return Decision{Reason: "vouch: " + err.Error()}
	}
	if !ok {
		return Decision{Reason: fmt.Sprintf("vouch: no review for %s: run vouch review, check the findings with the user, then retry", head[:7])}
	}
	blocking := rv.Result.AtOrAbove(s.Min)
	if len(blocking) == 0 {
		return Decision{Allow: true}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "vouch: review %s has %d finding(s) at %s or above:\n", rv.Meta.ID, len(blocking), s.Min)
	for _, f := range blocking {
		fmt.Fprintf(&b, "- %s %s:%d: %s\n", f.Severity, f.Path, f.Line, f.Body)
	}
	b.WriteString("Fix them, commit, run vouch review, then retry.")
	return Decision{Reason: b.String()}
}
```

Add to `cmd/vouch/wire.go`:
```go
func gateSteps(cfg config.Config) app.GateSteps {
	st := store.Store{Home: cfg.Home}
	g := gitx.Git{Timeout: cfg.CallTimeout.Duration}
	min, _ := review.ParseSeverity(cfg.GateSeverity)
	return app.GateSteps{
		Head: func(ctx context.Context, dir string) (review.RepoID, string, error) {
			root, err := g.Toplevel(ctx, dir)
			if err != nil {
				return review.RepoID{}, "", err
			}
			url, err := g.RemoteURL(ctx, root)
			if err != nil {
				return review.RepoID{}, "", err
			}
			repo, err := gitx.ParseRepoID(url)
			if err != nil {
				return repo, "", err
			}
			head, err := g.RevParse(ctx, root, "HEAD")
			return repo, head, err
		},
		Rules:   st.Rules,
		ForHead: st.ForHead,
		Min:     min,
		Enabled: cfg.GateEnabled,
	}
}
```

Add to the `switch` in `main.go`:
```go
	case "gate":
		cwd, _ := os.Getwd()
		d := app.Gate(ctx, gateSteps(cfg), cwd)
		if d.Allow {
			return 0
		}
		fmt.Fprintln(os.Stderr, d.Reason)
		return 2
```

- [ ] **Step 4: Run tests**

Run: `go test ./...`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add -A && git commit -m "Add vouch gate: block until HEAD has a review below the gate severity"
```

---

### Task 12: Claude `PreToolUse` hook and `install-hook`

Hook contract (confirmed against https://code.claude.com/docs/en/hooks.md): stdin JSON carries `tool_name`, `tool_input.command`, `cwd`; to block, print `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"..."}}` and exit 0; PreToolUse default timeout is 30s, `timeout` is in seconds.

**Files:**
- Create: `internal/adapters/inbound/hook/hook.go`, `internal/adapters/inbound/hook/hook_test.go`
- Modify: `cmd/vouch/main.go`, `cmd/vouch/e2e_test.go`

**Interfaces:**
- Consumes: `app.Gate`, `gateSteps(cfg)`
- Produces:
  - `hook.Payload{ToolName string; ToolInput struct{Command string}; Cwd string}`
  - `hook.ShouldGate(command, cwd string) (dir string, gate bool)`
  - `hook.Deny(reason string) []byte`
  - `hook.Install(settingsPath, command string) (changed bool, err error)`

- [ ] **Step 1: Failing unit test for command matching and install**

`internal/adapters/inbound/hook/hook_test.go`:
```go
package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestShouldGate(t *testing.T) {
	cases := []struct {
		cmd, wantDir string
		gate         bool
	}{
		{"git push origin feat", "/w", true},
		{"git add . && git commit -m x && git push", "/w", true},
		{"git -C ../other push", "/other", true},
		{"FOO=1 git push --force-with-lease", "/w", true},
		{"gh pr create --fill", "/w", true},
		{"git status", "", false},
		{"echo git push", "", false},
		{"ls", "", false},
	}
	for _, c := range cases {
		dir, gate := ShouldGate(c.cmd, "/w")
		if gate != c.gate || (gate && dir != c.wantDir) {
			t.Errorf("%q: got %q %v", c.cmd, dir, gate)
		}
	}
}

func TestInstallIsIdempotentAndPreservesSettings(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(p, []byte(`{"model":"x","hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`), 0o644)
	for i, want := range []bool{true, false} {
		changed, err := Install(p, "/bin/vouch hook")
		if err != nil || changed != want {
			t.Fatalf("run %d: changed %v err %v", i, changed, err)
		}
	}
	var s map[string]any
	b, _ := os.ReadFile(p)
	json.Unmarshal(b, &s)
	hooks := s["hooks"].(map[string]any)
	if s["model"] != "x" || hooks["Stop"] == nil || len(hooks["PreToolUse"].([]any)) != 1 {
		t.Fatalf("settings: %s", b)
	}
}
```
`echo git push` must not gate: matching runs on each `&&`/`;`/`|` segment and requires `git` as the segment's command word.

- [ ] **Step 2: Run to see it fail**

Run: `go test ./internal/adapters/inbound/hook/`
Expected: FAIL.

- [ ] **Step 3: Implement**

`internal/adapters/inbound/hook/hook.go`:
```go
// Package hook adapts Claude Code's PreToolUse hook to the vouch gate.
package hook

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type Payload struct {
	ToolName  string `json:"tool_name"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
	Cwd string `json:"cwd"`
}

var (
	segments  = regexp.MustCompile(`&&|\|\||;|\|`)
	assigns   = regexp.MustCompile(`^(\w+=\S*\s+)*`)
	gitPush   = regexp.MustCompile(`^git(?:\s+-C\s+(\S+))?\s+push\b`)
	ghPRCreate = regexp.MustCompile(`^gh\s+pr\s+create\b`)
)

// ShouldGate reports whether command pushes or opens a PR, and the directory it acts on.
func ShouldGate(command, cwd string) (string, bool) {
	for _, seg := range segments.Split(command, -1) {
		s := assigns.ReplaceAllString(strings.TrimSpace(seg), "")
		if m := gitPush.FindStringSubmatch(s); m != nil {
			if m[1] == "" {
				return cwd, true
			}
			if filepath.IsAbs(m[1]) {
				return m[1], true
			}
			return filepath.Join(cwd, m[1]), true
		}
		if ghPRCreate.MatchString(s) {
			return cwd, true
		}
	}
	return "", false
}

func Deny(reason string) []byte {
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason,
	}})
	return b
}

// Install adds a Bash PreToolUse hook running command to the settings file, once.
func Install(settingsPath, command string) (bool, error) {
	settings := map[string]any{}
	b, err := os.ReadFile(settingsPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &settings); err != nil {
			return false, err
		}
	}
	hooks, _ := settings["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	pre, _ := hooks["PreToolUse"].([]any)
	for _, entry := range pre {
		for _, h := range asList(entry, "hooks") {
			if m, ok := h.(map[string]any); ok && m["command"] == command {
				return false, nil
			}
		}
	}
	hooks["PreToolUse"] = append(pre, map[string]any{
		"matcher": "Bash",
		"hooks":   []any{map[string]any{"type": "command", "command": command, "timeout": 15, "statusMessage": "vouch gate"}},
	})
	settings["hooks"] = hooks
	out, _ := json.MarshalIndent(settings, "", "  ")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(settingsPath, append(out, '\n'), 0o644)
}

func asList(v any, key string) []any {
	m, _ := v.(map[string]any)
	l, _ := m[key].([]any)
	return l
}
```

- [ ] **Step 4: Wire `hook` and `install-hook`**

Add to the `switch` in `main.go`:
```go
	case "hook":
		return cmdHook(ctx, cfg)
	case "install-hook":
		return cmdInstallHook()
```
and:
```go
func cmdHook(ctx context.Context, cfg config.Config) int {
	var p hook.Payload
	if err := json.NewDecoder(os.Stdin).Decode(&p); err != nil {
		return 0
	}
	dir, gate := hook.ShouldGate(p.ToolInput.Command, p.Cwd)
	if !gate {
		return 0
	}
	if d := app.Gate(ctx, gateSteps(cfg), dir); !d.Allow {
		os.Stdout.Write(hook.Deny(d.Reason))
	}
	return 0
}

func cmdInstallHook() int {
	exe, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	path := filepath.Join(home, ".claude", "settings.json")
	changed, err := hook.Install(path, exe+" hook")
	if err != nil {
		return fail(err)
	}
	if changed {
		fmt.Println("vouch: hook added to", path)
	} else {
		fmt.Println("vouch: hook already present in", path)
	}
	return 0
}
```
Imports: `encoding/json`, `path/filepath`, `github.com/tunedev/vouch/internal/adapters/inbound/hook`.

An unreadable payload allows the call: the hook must never wedge Claude on input it does not understand.

- [ ] **Step 5: E2E hook tests**

Append to `cmd/vouch/e2e_test.go`:
```go
func hookInput(cmd, cwd string) string {
	b, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": cmd}, "cwd": cwd})
	return string(b)
}

func TestHookDeniesPushWithoutReview(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	out, _, code := w.vouch(hookInput("git add . && git push origin feat", w.checkout), "hook")
	if code != 0 || !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "no review for") {
		t.Fatalf("code %d out %s", code, out)
	}
	w.vouch("", "review")
	if out, _, _ := w.vouch(hookInput("git push", w.checkout), "hook"); out != "" {
		t.Fatalf("clean review must allow, got %s", out)
	}
	if out, _, _ := w.vouch(hookInput("ls -la", w.checkout), "hook"); out != "" {
		t.Fatalf("non-push must pass through, got %s", out)
	}
}

func TestHookAllowsOutsideGitRepo(t *testing.T) {
	w := newWorld(t)
	out, _, code := w.vouch(hookInput("git push", t.TempDir()), "hook")
	if code != 0 || out != "" {
		t.Fatalf("code %d out %s", code, out)
	}
}

func TestInstallHookWritesGlobalSettings(t *testing.T) {
	w := newWorld(t)
	w.vouch("", "install-hook")
	out, _, _ := w.vouch("", "install-hook")
	b, _ := os.ReadFile(filepath.Join(filepath.Dir(w.home), ".claude", "settings.json"))
	if !strings.Contains(out, "already present") || strings.Count(string(b), " hook\"") != 1 {
		t.Fatalf("out %s settings %s", out, b)
	}
}
```
`HOME` in the test world is the parent of `vouch-home`, so `install-hook` writes into the temp tree, never the real `~/.claude`.

- [ ] **Step 6: Run all tests**

Run: `go test ./...`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add -A && git commit -m "Add Claude PreToolUse hook and install-hook"
```

---

### Task 13: Install for real, acceptance run on #893, increment note, retire review-pr

**Files:**
- Create: `~/.vouch/repos/github.com/qonstrue/marketplace/rules.md` (copy of `~/work/pr-lens.md`)
- Create: `docs/notes/2026-10-01-vouch-review-engine.md`
- Modify: `README.md` (rewrite for vouch, succinct)
- Delete: `bin/review-pr` (only after Step 5 passes)
- Modify: `~/.zshrc` (remove the `forge/vouch/bin` PATH line once `bin/review-pr` is gone)

- [ ] **Step 1: Install binary and hook**

Run: `cd ~/forge/vouch && make install-hook && which vouch && jq '.hooks.PreToolUse' ~/.claude/settings.json`
Expected: `/home/tunedev/.local/bin/vouch`, and one PreToolUse entry with `"command": "/home/tunedev/.local/bin/vouch hook"`.

- [ ] **Step 2: Seed marketplace rules**

```bash
mkdir -p ~/.vouch/repos/github.com/qonstrue/marketplace
cp ~/work/pr-lens.md ~/.vouch/repos/github.com/qonstrue/marketplace/rules.md
```

- [ ] **Step 3: Acceptance review (user runs it; minutes long)**

Hand the user this command to run in their own terminal:
```bash
cd ~/qonstrue/marketplace && vouch review 893
```
Expected: first run clones the mirror and indexes it, then prints review.md; `vouch list` shows the id. Paste the stderr timing lines and `vouch list` output into the note.

- [ ] **Step 4: Inspect, then post on the user's go-ahead**

Show the user the findings from `review.json`. Only after they say post:
```bash
vouch post <id>
```
Expected: a review URL; `meta.json` has `posted_url`.

- [ ] **Step 5: Compare with prcheck**

Run: `cd ~/qonstrue/marketplace && ~/forge/vouch/bin/review-pr 893 --brief-only > /tmp/prcheck-brief.md` and diff its graph facts section against `prompt.md` of the vouch review. Expected: the same changed symbols and named risks. Record the comparison in the note.

- [ ] **Step 6: Increment note**

`docs/notes/2026-10-01-vouch-review-engine.md`: what the pattern was (steps injected into core use cases; two real ports), what surprised you, what you would do differently, what you still do not understand, with the pasted acceptance output.

- [ ] **Step 7: README and retire review-pr**

Rewrite `README.md` (succinct: what vouch is, install, commands, storage layout). Then:
```bash
git rm bin/review-pr
sed -i '\#forge/vouch/bin#d' ~/.zshrc
go test ./... && git add -A && git commit -m "Retire review-pr; vouch reviews PR 893 end to end"
```

---

## Decisions not taken

- The hook script named in the spec is `vouch hook`, a subcommand: no `jq` dependency, unit-testable.
- Blocking uses the JSON `deny` decision (exit 0), the documented recommendation, rather than exit 2.
- `vouch post --pr N` added so a review of local commits can be posted once the PR exists.
- No migration of `~/.prcheck` reviews.
- Out-of-diff findings are moved to the body before posting, using the mirror diff's hunks, instead of retrying after a 422.
