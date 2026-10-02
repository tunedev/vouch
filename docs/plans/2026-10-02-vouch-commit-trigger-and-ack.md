# vouch review key, commit trigger and ack Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Reviews start on commit, are keyed by the code they cover, and only clear the push gate once a person has acknowledged their findings; every run is diagnosable from structured logs.

**Architecture:** Same hexagonal shape as today: use cases in `internal/core/app` composed from step functions that `cmd/vouch/wire.go` injects. New inbound adapter `internal/adapters/inbound/githooks` for the global git hooks; new `internal/logx` for context-carried slog attributes. Background reviews are a detached re-exec of `vouch review --lock-key <key>`, coordinated by lock files in the store.

**Tech Stack:** Go 1.27 stdlib (`log/slog`, `os/exec`, `syscall`), `github.com/BurntSushi/toml`, external CLIs `git`, `gh`, `codex`/`claude`, `gitnexus`.

**Spec:** `docs/specs/2026-10-02-vouch-commit-trigger-and-ack-design.md`

## Global Constraints

- Go 1.27; module `github.com/tunedev/vouch`; one binary `cmd/vouch`.
- Home: `${VOUCH_HOME:-~/.vouch}`. New paths: `logs/vouch.jsonl`, `logs/<key>.log`, `running/<key>.lock`, `failed/<key>`, `githooks/`.
- Review key: `<head tree, 12 chars>-<merge-base tree, 12 chars>`.
- Lock file content: `<pid> <RFC3339 start>\n`.
- Config precedence: defaults -> `config.toml` -> `VOUCH_*` env -> flags; new key `log_level` (default `info`), env `VOUCH_LOG_LEVEL`.
- `internal/core/...` imports no adapter and not `os/exec` (enforced by `internal/arch_test.go`). `log/slog` and `internal/logx` are allowed.
- Logs never go to the terminal; prompts, diffs and review bodies are never logged.
- No emojis in code, output or logs. Comments describe current behaviour only.
- Run the whole suite with `go test ./...` before every commit; it must be green.

## Review Focus

1. **A repo with its own `.git/hooks/pre-commit` after the global hooks path is set**: that hook must still run. Pinned in Task 5 (`TestGitHooksReviewOnCommitAndGatePush`).
2. **A repo that has not opted in, under the global hooks**: commits and pushes must behave exactly as without vouch. Pinned in Task 5 (same test, the push before `rules.md` exists).
3. **A background run that crashed or was killed, leaving its lock**: it must not block the key forever. Pinned in Task 4 (`TestStaleLockIsReplaced`).
4. **A message-only amend after review and ack**: the gate must still allow. Pinned in Task 7 (`TestAckSurvivesMessageOnlyAmend`).
5. **A PR target whose head commit is not in the local checkout**: the local cache key cannot be computed; the review must proceed as a cache miss, not fail. Pinned in Task 3 (`TestReviewPRWhoseHeadIsNotLocal`).

---

## File Structure

```
internal/logx/logx.go                    NEW  context-carried slog attributes, JSON handler, Open
internal/logx/logx_test.go               NEW
internal/run/run.go                      MOD  log every external command
internal/config/config.go                MOD  log_level
internal/core/review/snapshot.go         NEW  Snapshot and Key
internal/core/review/meta.go             MOD  Meta.Key/HeadTree/BaseTree, Review.AckedAt
internal/core/app/step.go                NEW  step(): start/done/failed logging around a use-case step
internal/core/app/runreview.go           MOD  logging, snapshot, key-based cache
internal/core/app/gate.go                MOD  opt-in, key, running/failed, ack
internal/core/app/background.go          NEW  StartBackground
internal/core/app/ack.go                 NEW  Ack
internal/adapters/outbound/gitx/git.go   MOD  Snapshot
internal/adapters/outbound/target/resolve.go  MOD  BaseSHA from local origin/<default>
internal/adapters/outbound/store/store.go     MOD  ForKey, Ack, ack.json
internal/adapters/outbound/store/locks.go     NEW  Lock, SetLockPID, Running, Unlock, MarkFailed, Failed, ClearFailed, LogPath
internal/adapters/inbound/hook/hook.go   MOD  Classify, PostToolUse install
internal/adapters/inbound/githooks/githooks.go NEW  scripts, Install, Covers
cmd/vouch/main.go                        MOD  logging setup, review flags, ack, hook dispatch, install-hook --git
cmd/vouch/wire.go                        MOD  steps for snapshot, background, gate, ack; spawn
cmd/vouch/e2e_test.go                    MOD  new end-to-end tests
README.md                                REWRITE
NOTES.md                                 MOD  increment note
```

---

### Task 1: Structured log foundation

**Files:**
- Create: `internal/logx/logx.go`, `internal/logx/logx_test.go`
- Modify: `internal/run/run.go`, `internal/run/run_test.go`, `internal/config/config.go`, `internal/config/config_test.go`, `cmd/vouch/main.go`, `cmd/vouch/e2e_test.go`

**Interfaces:**
- Produces: `logx.With(ctx context.Context, args ...any) context.Context`; `logx.NewHandler(w io.Writer, level slog.Level) slog.Handler`; `logx.Open(home string, level slog.Level) (io.Closer, error)`; `config.Config.LogLevel string`; `config.Config.Level() slog.Level`; e2e helper `(*world).logLines() []map[string]any`.

- [ ] **Step 1: Write the failing logx tests**

`internal/logx/logx_test.go`:

```go
package logx

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

func decode(t *testing.T, line string) map[string]any {
	t.Helper()
	var rec map[string]any
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		t.Fatalf("not a JSON line: %v\n%s", err, line)
	}
	return rec
}

func TestContextAttrsReachEveryRecord(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(NewHandler(&buf, slog.LevelInfo))
	ctx := With(With(context.Background(), "cmd", "review"), "key", "k1")
	log.InfoContext(ctx, "step done", "step", "index")
	log.DebugContext(ctx, "below level")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("want one line, got %d:\n%s", len(lines), buf.String())
	}
	rec := decode(t, lines[0])
	for k, v := range map[string]any{"msg": "step done", "cmd": "review", "key": "k1", "step": "index", "level": "INFO"} {
		if rec[k] != v {
			t.Errorf("%s = %v, want %v", k, rec[k], v)
		}
	}
}

func TestWithDoesNotLeakBetweenSiblings(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(NewHandler(&buf, slog.LevelInfo))
	base := With(With(context.Background(), "a", 1), "b", 2)
	x := With(base, "x", 1)
	y := With(base, "y", 1)
	log.InfoContext(x, "x")
	log.InfoContext(y, "y")
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if rec := decode(t, lines[0]); rec["y"] != nil {
		t.Errorf("x record carries y: %v", rec)
	}
	if rec := decode(t, lines[1]); rec["x"] != nil {
		t.Errorf("y record carries x: %v", rec)
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/logx/`
Expected: FAIL, `undefined: NewHandler` / `undefined: With`.

- [ ] **Step 3: Implement logx**

`internal/logx/logx.go`:

```go
// Package logx writes structured JSON logs whose records carry attributes accumulated on the context.
package logx

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
)

type ctxKey struct{}

// With returns ctx carrying args, slog key-value pairs, in addition to those it already carries.
func With(ctx context.Context, args ...any) context.Context {
	prev, _ := ctx.Value(ctxKey{}).([]any)
	return context.WithValue(ctx, ctxKey{}, append(prev[:len(prev):len(prev)], args...))
}

type handler struct{ slog.Handler }

func (h handler) Handle(ctx context.Context, r slog.Record) error {
	if args, ok := ctx.Value(ctxKey{}).([]any); ok {
		r = r.Clone()
		r.Add(args...)
	}
	return h.Handler.Handle(ctx, r)
}

func (h handler) WithAttrs(as []slog.Attr) slog.Handler { return handler{h.Handler.WithAttrs(as)} }
func (h handler) WithGroup(name string) slog.Handler    { return handler{h.Handler.WithGroup(name)} }

// NewHandler writes one JSON object per record at level and above, including the context's attributes.
func NewHandler(w io.Writer, level slog.Level) slog.Handler {
	return handler{slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})}
}

// Open appends to <home>/logs/vouch.jsonl and makes it the default slog destination.
func Open(home string, level slog.Level) (io.Closer, error) {
	dir := filepath.Join(home, "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "vouch.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	slog.SetDefault(slog.New(NewHandler(f, level)))
	return f, nil
}
```

- [ ] **Step 4: Run logx tests**

Run: `go test ./internal/logx/`
Expected: PASS.

- [ ] **Step 5: Write the failing run.Cmd logging test**

Append to `internal/run/run_test.go` (add imports `bytes`, `encoding/json`, `log/slog`, `strings`, `github.com/tunedev/vouch/internal/logx`):

```go
func TestFailureLogsStderrTailWithContextAttrs(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(logx.NewHandler(&buf, slog.LevelDebug)))
	defer slog.SetDefault(prev)

	ctx := logx.With(context.Background(), "key", "k1")
	Cmd(ctx, time.Minute, "", nil, "sh", "-c", "echo boom >&2; exit 3")

	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
		t.Fatalf("want one JSON line: %v\n%s", err, buf.String())
	}
	if rec["level"] != "WARN" || rec["msg"] != "exec failed" || rec["exit"] != float64(3) || rec["key"] != "k1" ||
		!strings.Contains(rec["stderr"].(string), "boom") {
		t.Fatalf("record: %v", rec)
	}
}
```

- [ ] **Step 6: Run to verify failure**

Run: `go test ./internal/run/ -run TestFailureLogs`
Expected: FAIL, no JSON line (nothing logged).

- [ ] **Step 7: Log in run.Cmd**

Replace the body of `Cmd` in `internal/run/run.go` (add imports `log/slog`):

```go
// Cmd runs name in dir and returns stdout. Errors carry the command line and stderr.
// After the timeout it waits at most 5s more for children still holding the output pipes.
// Every run is logged: DEBUG on success, WARN with the stderr tail on failure.
func Cmd(ctx context.Context, timeout time.Duration, dir string, stdin io.Reader, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.Dir = dir
	c.WaitDelay = 5 * time.Second
	c.Stdin = stdin
	var stderr bytes.Buffer
	c.Stderr = &stderr
	start := time.Now()
	out, err := c.Output()
	exit := -1
	if c.ProcessState != nil {
		exit = c.ProcessState.ExitCode()
	}
	attrs := []any{"argv", append([]string{name}, args...), "dir", dir, "duration_ms", time.Since(start).Milliseconds(), "exit", exit}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		slog.WarnContext(ctx, "exec timed out", append(attrs, "stderr", tail(stderr.String()))...)
		return out, fmt.Errorf("%s %s: %w after %s", name, strings.Join(args, " "), ErrTimeout, timeout)
	}
	if err != nil {
		slog.WarnContext(ctx, "exec failed", append(attrs, "stderr", tail(stderr.String()))...)
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	slog.DebugContext(ctx, "exec", attrs...)
	return out, nil
}

// tail keeps the last 2 KB of s, where a failing command's reason usually is.
func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 2048 {
		return s[len(s)-2048:]
	}
	return s
}
```

- [ ] **Step 8: Run run tests**

Run: `go test ./internal/run/`
Expected: PASS.

- [ ] **Step 9: Write the failing config test**

Append to `internal/config/config_test.go` (add import `log/slog` if missing):

```go
func TestLogLevelFromEnvAndValidated(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "VOUCH_LOG_LEVEL" {
				return v
			}
			return ""
		}
	}
	c, err := Load(t.TempDir(), env("debug"))
	if err != nil || c.Level() != slog.LevelDebug {
		t.Fatalf("debug: %v %v", c.Level(), err)
	}
	if c, _ := Load(t.TempDir(), env("")); c.Level() != slog.LevelInfo {
		t.Fatalf("default must be info, got %v", c.Level())
	}
	if _, err := Load(t.TempDir(), env("loud")); err == nil {
		t.Fatal("unknown level must fail validation")
	}
}
```

- [ ] **Step 10: Run to verify failure**

Run: `go test ./internal/config/ -run TestLogLevel`
Expected: FAIL, `c.Level undefined`.

- [ ] **Step 11: Add log_level**

In `internal/config/config.go` (add import `log/slog`):
- Add field after `GitNexusBin`: `LogLevel string \`toml:"log_level"\``
- In `Defaults()`: `LogLevel: "info",`
- In `applyEnv` `strs` map: `"VOUCH_LOG_LEVEL": &c.LogLevel,`
- In `Validate()`, before `return`:

```go
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(c.LogLevel)); err != nil {
		errs = append(errs, fmt.Errorf("log_level must be debug|info|warn|error, got %q", c.LogLevel))
	}
```

- Add method:

```go
// Level is LogLevel as a slog level; Validate has already rejected anything else.
func (c Config) Level() slog.Level {
	var lvl slog.Level
	lvl.UnmarshalText([]byte(c.LogLevel))
	return lvl
}
```

- [ ] **Step 12: Run config tests**

Run: `go test ./internal/config/`
Expected: PASS.

- [ ] **Step 13: Open the log in main**

In `cmd/vouch/main.go` `run()` (add imports `runtime/debug`, `github.com/tunedev/vouch/internal/logx`), replace `ctx := context.Background()` with:

```go
	logs, err := logx.Open(cfg.Home, cfg.Level())
	if err != nil {
		fmt.Fprintln(os.Stderr, "vouch: logs:", err)
		return 1
	}
	defer logs.Close()
	ctx := logx.With(context.Background(), "cmd", args[0], "pid", os.Getpid(), "version", version())
```

Add:

```go
// version is the VCS revision the binary was built from, when the build recorded one.
func version() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" {
			return s.Value[:min(12, len(s.Value))]
		}
	}
	return bi.Main.Version
}
```

- [ ] **Step 14: Write the failing e2e test**

In `cmd/vouch/e2e_test.go`, add helper:

```go
func (w *world) logLines() []map[string]any {
	b, _ := os.ReadFile(filepath.Join(w.home, "logs", "vouch.jsonl"))
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(l), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out
}

func (w *world) logHas(match func(map[string]any) bool) bool {
	for _, l := range w.logLines() {
		if match(l) {
			return true
		}
	}
	return false
}
```

Extend `TestTransientFailureRetriedOnce`, after the existing assertion:

```go
	if !w.logHas(func(l map[string]any) bool {
		s, _ := l["stderr"].(string)
		return l["cmd"] == "review" && l["msg"] == "exec failed" && strings.Contains(s, "boom")
	}) {
		t.Fatalf("the failed codex run must be logged with its stderr: %v", w.logLines())
	}
```

- [ ] **Step 15: Run the whole suite**

Run: `go test ./...`
Expected: PASS (the e2e binary is rebuilt by `TestMain`).

- [ ] **Step 16: Commit**

```bash
git add internal/logx internal/run internal/config cmd/vouch
git commit -m "Log every vouch run as JSON lines with context-carried attributes"
```

---

### Task 2: Review steps logged under the review's namespace

**Files:**
- Create: `internal/core/app/step.go`
- Modify: `internal/core/app/runreview.go`, `cmd/vouch/e2e_test.go`

**Interfaces:**
- Consumes: `logx.With` (Task 1).
- Produces: `step(ctx context.Context, name string, fn func() error) error` (package `app`, unexported); `newMeta(t review.Target, id, reviewer string, out ports.ReviewOutput, started, finished time.Time) review.Meta`.

- [ ] **Step 1: Write the failing e2e test**

Append to `cmd/vouch/e2e_test.go`:

```go
func TestReviewStepsLoggedUnderTheReview(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.vouch("", "review")
	done := map[string]map[string]any{}
	for _, l := range w.logLines() {
		if l["cmd"] == "review" && l["msg"] == "step done" {
			done[l["step"].(string)] = l
		}
	}
	for _, s := range []string{"resolve", "prepare", "index", "diff", "facts", "review", "parse", "save"} {
		if done[s] == nil {
			t.Fatalf("no step done record for %s", s)
		}
	}
	for _, s := range []string{"index", "review", "save"} {
		l := done[s]
		if l["repo"] != "github.com/acme/widget" || l["slug"] != "local-feat" || l["head_sha"] == nil {
			t.Errorf("%s record not namespaced: %v", s, l)
		}
	}
	if id, _ := done["save"]["review_id"].(string); !strings.HasSuffix(w.reviewDirs()[0], id) || id == "" {
		t.Errorf("save record review_id %q does not match %s", id, w.reviewDirs()[0])
	}
}
```

Extend `TestTransientFailureRetriedOnce` with:

```go
	if !w.logHas(func(l map[string]any) bool { return l["msg"] == "reviewer retry" && l["slug"] == "local-feat" }) {
		t.Fatal("the retry must be logged under the review")
	}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./cmd/vouch/ -run 'TestReviewStepsLogged|TestTransientFailure'`
Expected: FAIL, `no step done record for resolve`.

- [ ] **Step 3: Add step**

`internal/core/app/step.go`:

```go
package app

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/tunedev/vouch/internal/core/ports"
)

// step runs fn as the named use-case step, logging its start, outcome and duration.
func step(ctx context.Context, name string, fn func() error) error {
	slog.InfoContext(ctx, "step start", "step", name)
	start := time.Now()
	err := fn()
	attrs := []any{"step", name, "duration_ms", time.Since(start).Milliseconds()}
	if err != nil {
		slog.ErrorContext(ctx, "step failed", append(attrs, "error", err.Error(), "class", class(err))...)
		return err
	}
	slog.InfoContext(ctx, "step done", attrs...)
	return nil
}

func class(err error) string {
	if errors.Is(err, ports.ErrTransient) {
		return "transient"
	}
	return "fail_fast"
}
```

- [ ] **Step 4: Rewrite RunReview with steps**

In `internal/core/app/runreview.go` (add imports `log/slog`, `github.com/tunedev/vouch/internal/logx`), replace `RunReview`, `reviewWithRetry` and `newMeta`:

```go
func RunReview(ctx context.Context, s ReviewSteps, cwd, arg string, refresh bool) (review.Review, bool, error) {
	var t review.Target
	if err := step(ctx, "resolve", func() (err error) { t, err = s.Resolve(ctx, cwd, arg); return }); err != nil {
		return review.Review{}, false, fmt.Errorf("resolve target: %w", err)
	}
	ctx = logx.With(ctx, "repo", t.Repo.String(), "kind", string(t.Kind), "slug", t.Slug(), "head_sha", t.HeadSHA)
	if !refresh {
		rv, ok, err := s.Cached(t.Repo, t.HeadSHA, t.Slug())
		slog.InfoContext(ctx, "cache lookup", "hit", ok)
		if err != nil || ok {
			return rv, ok, err
		}
	}
	rules, err := s.Rules(t.Repo)
	if err != nil {
		return review.Review{}, false, err
	}
	var mirror string
	if err := step(ctx, "prepare", func() (err error) { t, mirror, err = s.Prepare(ctx, t); return }); err != nil {
		return review.Review{}, false, fmt.Errorf("prepare mirror: %w", err)
	}
	ctx = logx.With(ctx, "base_sha", t.BaseSHA, "merge_base", t.MergeBase)
	if err := step(ctx, "index", func() error { return s.EnsureIndex(ctx, t, mirror) }); err != nil {
		return review.Review{}, false, fmt.Errorf("index: %w", err)
	}
	var diff, facts string
	if err := step(ctx, "diff", func() (err error) { diff, err = s.Diff(ctx, t, mirror); return }); err != nil {
		return review.Review{}, false, fmt.Errorf("diff: %w", err)
	}
	step(ctx, "facts", func() error { facts = s.Facts(ctx, t, mirror); return nil })
	prompt := BuildPrompt(PromptInput{Target: t, Rules: rules, Diff: diff, Facts: facts, Previous: previous(s, t)})

	started := s.Now()
	id := review.NewID(started, t.Slug(), t.HeadSHA)
	ctx = logx.With(ctx, "review_id", id, "reviewer", s.Reviewer.Name())
	var out ports.ReviewOutput
	if err := step(ctx, "review", func() (err error) {
		out, err = reviewWithRetry(ctx, s, ports.ReviewRequest{Prompt: prompt, WorkDir: mirror, Schema: review.Schema})
		return
	}); err != nil {
		return review.Review{}, false, err
	}
	meta := newMeta(t, id, s.Reviewer.Name(), out, started, s.Now())
	var result review.Result
	if err := step(ctx, "parse", func() (err error) { result, err = review.ParseResult(out.Raw); return }); err != nil {
		dir, saveErr := s.SaveInvalid(meta, prompt, out.Raw)
		return review.Review{}, false, errors.Join(fmt.Errorf("%w (raw output in %s): %v", ErrInvalidOutput, dir, err), saveErr)
	}
	rv := review.Review{Meta: meta, Result: result, Markdown: review.Render(meta, result), Prompt: prompt}
	err = step(ctx, "save", func() (err error) { _, err = s.Save(rv); return })
	return rv, false, err
}

func reviewWithRetry(ctx context.Context, s ReviewSteps, req ports.ReviewRequest) (ports.ReviewOutput, error) {
	var err error
	for attempt := 0; attempt <= s.Retries; attempt++ {
		var out ports.ReviewOutput
		out, err = s.Reviewer.Review(ctx, req)
		if err == nil || !errors.Is(err, ports.ErrTransient) {
			return out, err
		}
		if attempt < s.Retries {
			slog.WarnContext(ctx, "reviewer retry", "attempt", attempt+1, "error", err.Error())
		}
	}
	return ports.ReviewOutput{}, fmt.Errorf("reviewer failed after %d attempt(s): %w", s.Retries+1, err)
}

func newMeta(t review.Target, id, reviewer string, out ports.ReviewOutput, started, finished time.Time) review.Meta {
	return review.Meta{
		ID: id, Repo: t.Repo, Kind: t.Kind, Label: t.Label, Slug: t.Slug(),
		PR: t.PR, BaseSHA: t.BaseSHA, HeadSHA: t.HeadSHA, MergeBase: t.MergeBase,
		Reviewer: reviewer, ReviewerVersion: out.Version, Model: out.Model,
		StartedAt: started, DurationMS: finished.Sub(started).Milliseconds(),
	}
}
```

- [ ] **Step 5: Run the whole suite**

Run: `go test ./...`
Expected: PASS, including `TestCoreImportsNoDriver`.

- [ ] **Step 6: Commit**

```bash
git add internal/core/app cmd/vouch/e2e_test.go
git commit -m "Log each review step under the review's repo, slug, head and id"
```

---

### Task 3: Review key from trees, and the README

**Files:**
- Create: `internal/core/review/snapshot.go`
- Modify: `internal/core/review/meta.go`, `internal/adapters/outbound/gitx/git.go`, `internal/adapters/outbound/gitx/gitx_test.go`, `internal/adapters/outbound/target/resolve.go`, `internal/adapters/outbound/store/store.go`, `internal/adapters/outbound/store/store_test.go`, `internal/core/app/runreview.go`, `internal/core/app/gate.go`, `internal/core/app/gate_test.go`, `cmd/vouch/wire.go`, `cmd/vouch/e2e_test.go`, `README.md`

**Interfaces:**
- Consumes: `step`, `logx.With` (Tasks 1-2).
- Produces:
  - `review.Snapshot{MergeBase, HeadTree, BaseTree string}`, `(review.Snapshot).Key() string`
  - `review.Meta.Key`, `.HeadTree`, `.BaseTree` (JSON `key`, `head_tree`, `base_tree`)
  - `(gitx.Git).Snapshot(ctx context.Context, dir, base, head string) (review.Snapshot, error)`
  - `(store.Store).ForKey(r review.RepoID, key string) (review.Review, bool, error)` (replaces `ForHead`)
  - `app.ReviewSteps.Snapshot func(ctx context.Context, dir, base, head string) (review.Snapshot, error)`; `app.ReviewSteps.Cached func(repo review.RepoID, key string) (review.Review, bool, error)`
  - `app.GateSteps.Snapshot func(ctx context.Context, dir string) (review.RepoID, review.Snapshot, error)`; `app.GateSteps.ForKey`
  - `checkoutSnapshot(g gitx.Git) func(ctx context.Context, dir string) (review.RepoID, review.Snapshot, error)` in `cmd/vouch/wire.go`
  - e2e helper `(*world).key() string`

- [ ] **Step 1: Write the failing gitx test**

Append to `internal/adapters/outbound/gitx/gitx_test.go` (imports as needed):

```go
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
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/adapters/outbound/gitx/ -run TestSnapshot`
Expected: FAIL, `Snapshot undefined`.

- [ ] **Step 3: Add Snapshot**

`internal/core/review/snapshot.go`:

```go
package review

// Snapshot pins the code a review covers: the merge-base commit and the trees at head and at merge-base.
type Snapshot struct {
	MergeBase string
	HeadTree  string
	BaseTree  string
}

// Key identifies the diff from the merge-base tree to the head tree, whatever commits carry them.
func (s Snapshot) Key() string { return s.HeadTree[:12] + "-" + s.BaseTree[:12] }
```

In `internal/core/review/meta.go`, add to `Meta` after `MergeBase`:

```go
	Key             string    `json:"key"`
	HeadTree        string    `json:"head_tree"`
	BaseTree        string    `json:"base_tree"`
```

Append to `internal/adapters/outbound/gitx/git.go`:

```go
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
```

(add import `github.com/tunedev/vouch/internal/core/review` to `git.go`).

- [ ] **Step 4: Run gitx tests**

Run: `go test ./internal/adapters/outbound/gitx/`
Expected: PASS.

- [ ] **Step 5: Store lookup by key (test first)**

In `internal/adapters/outbound/store/store_test.go`, change the `rv` helper to set a key:

```go
	m := review.Meta{ID: id, Repo: repo, Slug: slug, HeadSHA: head, Key: "key-" + head, StartedAt: at}
```

Replace the two `ForHead` assertions with:

```go
	got, ok, _ := s.ForKey(repo, "key-bbb")
	if !ok || got.Meta.ID != "r3" {
		t.Fatalf("ForKey: want newest r3, got %v %v", got.Meta.ID, ok)
	}
	if _, ok, _ := s.ForKey(repo, "key-zzz"); ok {
		t.Fatal("ForKey matched an unknown key")
	}
```

Run: `go test ./internal/adapters/outbound/store/`
Expected: FAIL, `s.ForKey undefined`.

In `store.go`, replace `ForHead` with:

```go
// ForKey returns the newest valid review of the code identified by key.
func (s Store) ForKey(r review.RepoID, key string) (review.Review, bool, error) {
	all, err := s.all(r)
	for _, rv := range all {
		if rv.Meta.Key == key {
			return rv, true, nil
		}
	}
	return review.Review{}, false, err
}
```

Run: `go test ./internal/adapters/outbound/store/`
Expected: PASS.

- [ ] **Step 6: Write the failing e2e tests**

In `cmd/vouch/e2e_test.go` add the helper:

```go
// key is the review key of the checkout's HEAD against origin/main.
func (w *world) key() string {
	mb := w.git(w.checkout, "merge-base", "origin/main", "HEAD")
	return w.git(w.checkout, "rev-parse", "HEAD^{tree}")[:12] + "-" + w.git(w.checkout, "rev-parse", mb+"^{tree}")[:12]
}
```

In `TestReviewLocalArchivesEverything`, extend the meta assertion:

```go
	if m := w.meta(dirs[0]); m["head_sha"] != head || m["kind"] != "local" || m["merge_base"] == "" || m["key"] != w.key() {
		t.Errorf("meta: %v", m)
	}
```

Add:

```go
func TestMessageOnlyAmendReusesReview(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.vouch("", "review")
	w.git(w.checkout, "commit", "-q", "--amend", "-m", "reworded")
	_, errOut, code := w.vouch("", "review")
	if code != 0 || w.count("codex.calls") != 1 || !strings.Contains(errOut, "archived review") {
		t.Fatalf("amend must hit the cache: code %d calls %d %s", code, w.count("codex.calls"), errOut)
	}
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("gate after amend: %d %s", code, errOut)
	}
	w.commit("real change")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "no review for "+w.key()) {
		t.Fatalf("gate after code change: %d %s", code, errOut)
	}
}

func TestReviewPRWhoseHeadIsNotLocal(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	other := filepath.Join(t.TempDir(), "other")
	w.git("", "clone", "-q", w.origin, other)
	os.WriteFile(filepath.Join(other, "calc.go"), []byte("package calc\n\n// remote only\n"), 0o644)
	w.git(other, "commit", "-qam", "remote only")
	head := w.git(other, "rev-parse", "HEAD")
	w.git(other, "push", "-q", "origin", "HEAD:refs/pull/8/head")
	w.setPR(`{"number":8,"title":"t","body":"","url":"u","headRefOid":"` + head + `","baseRefOid":"` + w.git(w.checkout, "rev-parse", "main") + `"}`)

	_, errOut, code := w.vouch("", "review", "8")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if m := w.meta(w.reviewDirs()[0]); m["key"] == "" || m["head_sha"] != head {
		t.Fatalf("meta %v", m)
	}
	if !w.logHas(func(l map[string]any) bool { return l["msg"] == "cache key unavailable" }) {
		t.Fatal("an uncomputable local key must be logged as a cache miss")
	}
}
```

In `TestGateBlocksAfterNewCommit`, the expected text `"no review for"` stays valid.

- [ ] **Step 7: Run to verify failure**

Run: `go test ./cmd/vouch/ -run 'TestMessageOnlyAmend|TestReviewPRWhoseHead|TestReviewLocalArchives'`
Expected: FAIL to compile (`st.ForHead` gone) - that is the expected red; the next steps rewire.

- [ ] **Step 8: Resolve the base locally for branch and local targets**

In `internal/adapters/outbound/target/resolve.go`, add:

```go
// defaultBase is the checkout's origin/<default>, the base the gate also computes keys against.
func (r Resolver) defaultBase(ctx context.Context, root string) (string, error) {
	return r.Git.RevParse(ctx, root, "origin/"+r.Git.DefaultBranch(ctx, root))
}
```

In `Resolve`, replace the `default:` branch with:

```go
	default:
		t.Kind, t.Label = review.KindBranch, arg
		if t.BaseSHA, err = r.defaultBase(ctx, root); err != nil {
			return t, err
		}
		t.HeadSHA, err = r.Git.RevParse(ctx, root, arg)
		return t, err
```

Replace `local` with:

```go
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
```

- [ ] **Step 9: Key the review use case**

In `internal/core/app/runreview.go`:
- In `ReviewSteps`, replace the `Cached` line and add `Snapshot`:

```go
	Snapshot    func(ctx context.Context, dir, base, head string) (review.Snapshot, error)
	Cached      func(repo review.RepoID, key string) (review.Review, bool, error)
```

- Change the `Prepare` comment to `// syncs the mirror; returns the target with its default branch, and the mirror dir`.
- In `RunReview`, replace the `if !refresh { ... }` block with:

```go
	if !refresh {
		if rv, ok, err := cached(ctx, s, t); err != nil || ok {
			return rv, ok, err
		}
	}
```

- After the `prepare` step, replace `ctx = logx.With(ctx, "base_sha", t.BaseSHA, "merge_base", t.MergeBase)` with:

```go
	var snap review.Snapshot
	if err := step(ctx, "snapshot", func() (err error) { snap, err = s.Snapshot(ctx, mirror, t.BaseSHA, t.HeadSHA); return }); err != nil {
		return review.Review{}, false, fmt.Errorf("snapshot: %w", err)
	}
	t.MergeBase = snap.MergeBase
	ctx = logx.With(ctx, "base_sha", t.BaseSHA, "merge_base", t.MergeBase, "key", snap.Key())
```

- Change `meta := newMeta(t, id, ...)` to `meta := newMeta(t, snap, id, s.Reviewer.Name(), out, started, s.Now())` and `newMeta` to:

```go
func newMeta(t review.Target, snap review.Snapshot, id, reviewer string, out ports.ReviewOutput, started, finished time.Time) review.Meta {
	return review.Meta{
		ID: id, Repo: t.Repo, Kind: t.Kind, Label: t.Label, Slug: t.Slug(),
		PR: t.PR, BaseSHA: t.BaseSHA, HeadSHA: t.HeadSHA, MergeBase: t.MergeBase,
		Key: snap.Key(), HeadTree: snap.HeadTree, BaseTree: snap.BaseTree,
		Reviewer: reviewer, ReviewerVersion: out.Version, Model: out.Model,
		StartedAt: started, DurationMS: finished.Sub(started).Milliseconds(),
	}
}
```

- Add:

```go
// cached looks the review up by the key computed in the checkout. A key the checkout cannot compute,
// such as a PR head that was never fetched locally, is a miss.
func cached(ctx context.Context, s ReviewSteps, t review.Target) (review.Review, bool, error) {
	snap, err := s.Snapshot(ctx, t.Checkout, t.BaseSHA, t.HeadSHA)
	if err != nil {
		slog.WarnContext(ctx, "cache key unavailable", "error", err.Error())
		return review.Review{}, false, nil
	}
	rv, ok, err := s.Cached(t.Repo, snap.Key())
	slog.InfoContext(ctx, "cache lookup", "key", snap.Key(), "hit", ok)
	return rv, ok, err
}
```

- [ ] **Step 10: Key the gate**

In `internal/core/app/gate.go`, replace `GateSteps` and `Gate`'s lookup:

```go
type GateSteps struct {
	Snapshot func(ctx context.Context, dir string) (review.RepoID, review.Snapshot, error)
	Rules    func(repo review.RepoID) (string, error)
	ForKey   func(repo review.RepoID, key string) (review.Review, bool, error)
	Min      review.Severity
	Enabled  bool
}

// Gate allows a push only when the code at HEAD has an archived review with nothing at or above Min.
// Outside a git repo with an origin there is nothing to gate.
func Gate(ctx context.Context, s GateSteps, dir string) Decision {
	if !s.Enabled {
		return Decision{Allow: true}
	}
	repo, snap, err := s.Snapshot(ctx, dir)
	if err != nil {
		return Decision{Allow: true}
	}
	if _, err := s.Rules(repo); err != nil {
		return Decision{Reason: "vouch: " + err.Error()}
	}
	rv, ok, err := s.ForKey(repo, snap.Key())
	if err != nil {
		return Decision{Reason: "vouch: " + err.Error()}
	}
	if !ok {
		return Decision{Reason: fmt.Sprintf("vouch: no review for %s: run vouch review in the background (it can take many minutes) "+
			"or ask the user to run it, check the findings with the user, then retry", snap.Key())}
	}
	// the blocking-findings part of the function stays as it is
```

Keep the rest of `Gate` (from `blocking := rv.Result.AtOrAbove(s.Min)`) unchanged.

In `internal/core/app/gate_test.go`, update the steps and the expected key:

```go
	s := GateSteps{
		Snapshot: func(context.Context, string) (review.RepoID, review.Snapshot, error) {
			return review.RepoID{}, review.Snapshot{HeadTree: strings.Repeat("a", 40), BaseTree: strings.Repeat("b", 40)}, nil
		},
		Rules:   func(review.RepoID) (string, error) { return "", nil },
		ForKey:  func(review.RepoID, string) (review.Review, bool, error) { return review.Review{}, false, nil },
		Enabled: true,
	}
```

and replace `"no review for abcdef0"` with `"no review for aaaaaaaaaaaa-bbbbbbbbbbbb"`.

- [ ] **Step 11: Rewire**

In `cmd/vouch/wire.go`:

Add:

```go
// checkoutSnapshot computes the review key of a checkout's HEAD against its local origin/<default>.
func checkoutSnapshot(g gitx.Git) func(ctx context.Context, dir string) (review.RepoID, review.Snapshot, error) {
	return func(ctx context.Context, dir string) (review.RepoID, review.Snapshot, error) {
		root, err := g.Toplevel(ctx, dir)
		if err != nil {
			return review.RepoID{}, review.Snapshot{}, err
		}
		repo, err := g.RepoID(ctx, root)
		if err != nil {
			return repo, review.Snapshot{}, err
		}
		base, err := g.RevParse(ctx, root, "origin/"+g.DefaultBranch(ctx, root))
		if err != nil {
			return repo, review.Snapshot{}, err
		}
		snap, err := g.Snapshot(ctx, root, base, "HEAD")
		return repo, snap, err
	}
}
```

In `reviewSteps`, set `Snapshot: g.Snapshot,` and `Cached: st.ForKey,`, and replace `Prepare` with:

```go
		Prepare: func(ctx context.Context, t review.Target) (review.Target, string, error) {
			mirror := st.MirrorDir(t.Repo)
			if err := g.SyncMirror(ctx, mirror, t.RemoteURL, t.Checkout, prRef(t), t.HeadSHA); err != nil {
				return t, mirror, err
			}
			t.DefaultBranch = g.DefaultBranch(ctx, mirror)
			return t, mirror, nil
		},
```

Replace `gateSteps` with:

```go
func gateSteps(cfg config.Config) app.GateSteps {
	st := store.Store{Home: cfg.Home}
	min, _ := review.ParseSeverity(cfg.GateSeverity)
	return app.GateSteps{
		Snapshot: checkoutSnapshot(gitx.Git{Timeout: cfg.CallTimeout.Duration}),
		Rules:    st.Rules,
		ForKey:   st.ForKey,
		Min:      min,
		Enabled:  cfg.GateEnabled,
	}
}
```

- [ ] **Step 12: Run the whole suite**

Run: `go test ./...`
Expected: PASS.

- [ ] **Step 13: Rewrite README.md**

Replace `README.md` entirely with:

````markdown
# vouch

Reviews a change set before it is pushed. GitNexus supplies graph evidence about what
the change touches, an LLM reviewer (Codex or Claude) reads the diff against the repo's
own rules, and every review is archived. A gate refuses pushes until the code being
pushed has a review that passes.

## Install

```
make install          # builds ~/.local/bin/vouch
vouch install-hook    # Claude Code hook in ~/.claude/settings.json
```

Requires `git`, `gh` (logged in), `gitnexus`, and `codex` (logged in) or `claude`.
A tool outside `PATH` is set in `~/.vouch/config.toml` (for example `gitnexus_bin`).

## Opt a repo in

Write its review rules to `~/.vouch/repos/<host>/<owner>/<repo>/rules.md`.

## Commands

```
vouch review [target]   review and archive; target: PR number or URL, branch, base...head, local
vouch post <id>         publish an archived review to its PR
vouch gate              exit 0 if the code at HEAD has a review that passes
vouch list              archived reviews for this repo
vouch config            resolved config
```

## How a review is identified

By `<head tree>-<merge-base tree>`, not by commit hash. An amend, squash or message
edit that leaves the code alone reuses the review; a rebase onto a newer default branch
does not.

## Where things live

```
~/.vouch/config.toml
~/.vouch/repos/<host>/<owner>/<repo>/rules.md
~/.vouch/repos/<host>/<owner>/<repo>/reviews/<id>/   review.md, review.json, prompt.md, meta.json
~/.vouch/logs/vouch.jsonl                            structured logs, one JSON object per line
```

Everything one review did, and every warning:

```
jq -c 'select(.key=="<key>")' ~/.vouch/logs/vouch.jsonl
jq -c 'select(.level=="WARN" or .level=="ERROR")' ~/.vouch/logs/vouch.jsonl
```

Set `log_level = "debug"` (or `VOUCH_LOG_LEVEL=debug`) to log every external command.
````

- [ ] **Step 14: Commit**

```bash
git add internal cmd/vouch README.md
git commit -m "Key reviews by head and merge-base trees so amends reuse them

A review was found by commit hash, so a squash, amend or message edit
re-ran a review of identical code (a15b0b6 had the same tree as the
already-reviewed 8a6fddc). The cache and the gate now look reviews up by
<head tree>-<merge-base tree>, computed in the checkout against its local
origin/<default>; branch and local targets take their base from there too
so lookup and archive agree. PR targets keep the base from gh. Archived
reviews without a key never match and are re-run once."
```

---

### Task 4: Background review, opt-in, and the gate's running and failed states

**Files:**
- Create: `internal/adapters/outbound/store/locks.go`, `internal/adapters/outbound/store/locks_test.go`, `internal/core/app/background.go`
- Modify: `internal/core/app/gate.go`, `internal/core/app/gate_test.go`, `cmd/vouch/main.go`, `cmd/vouch/wire.go`, `cmd/vouch/e2e_test.go`, `README.md`

**Interfaces:**
- Consumes: `checkoutSnapshot`, `store.ForKey`, `review.Snapshot` (Task 3); `logx.With`.
- Produces:
  - `store.Lock{PID int; Started time.Time}`
  - `(store.Store).Lock(key string, pid int, at time.Time) (bool, error)`, `.SetLockPID(key string, pid int, at time.Time) error`, `.Running(key string) (store.Lock, bool)`, `.Unlock(key string) error`, `.MarkFailed(key, log string) error`, `.Failed(key string) (string, bool)`, `.ClearFailed(key string) error`, `.LogPath(key string) string`
  - `app.BackgroundSteps`, `app.StartBackground(ctx context.Context, s app.BackgroundSteps, dir string) (string, error)` returning `"no repo" | "not opted in" | "reviewed" | "running" | "started"`
  - `app.Decision.Rule string`; `app.GateSteps` fields `Snapshot, OptedIn, ForKey, Running, Failed, Now, Min, Enabled`
  - wire: `optedIn(st store.Store) func(review.RepoID) bool`, `backgroundSteps(cfg config.Config) app.BackgroundSteps`
  - e2e helpers `(*world).waitFor(what string, cond func() bool)`, `(*world).exists(path string) bool`, `(*world).lockPath() string`

- [ ] **Step 1: Write the failing lock tests**

`internal/adapters/outbound/store/locks_test.go`:

```go
package store

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestLockIsExclusiveWhileHolderLives(t *testing.T) {
	s := Store{Home: t.TempDir()}
	now := time.Now().Truncate(time.Second)
	if ok, err := s.Lock("k", os.Getpid(), now); !ok || err != nil {
		t.Fatalf("first lock: %v %v", ok, err)
	}
	if ok, _ := s.Lock("k", os.Getpid(), now); ok {
		t.Fatal("second lock must fail while the holder lives")
	}
	l, ok := s.Running("k")
	if !ok || l.PID != os.Getpid() || !l.Started.Equal(now) {
		t.Fatalf("Running: %+v %v", l, ok)
	}
	s.Unlock("k")
	if _, ok := s.Running("k"); ok {
		t.Fatal("unlocked key still running")
	}
}

func TestLockHeldByDeadPIDIsReplaced(t *testing.T) {
	s := Store{Home: t.TempDir()}
	dead := exec.Command("true")
	dead.Run()
	s.Lock("k", dead.Process.Pid, time.Now())
	if _, ok := s.Running("k"); ok {
		t.Fatal("a dead PID must not count as running")
	}
	if ok, err := s.Lock("k", os.Getpid(), time.Now()); !ok || err != nil {
		t.Fatalf("stale lock must be replaced: %v %v", ok, err)
	}
}

func TestFailedMarker(t *testing.T) {
	s := Store{Home: t.TempDir()}
	if _, ok := s.Failed("k"); ok {
		t.Fatal("no marker yet")
	}
	s.MarkFailed("k", "/logs/k.log")
	if log, ok := s.Failed("k"); !ok || log != "/logs/k.log" {
		t.Fatalf("Failed: %q %v", log, ok)
	}
	s.ClearFailed("k")
	if _, ok := s.Failed("k"); ok {
		t.Fatal("cleared marker still present")
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/adapters/outbound/store/ -run 'TestLock|TestFailed'`
Expected: FAIL, `s.Lock undefined`.

- [ ] **Step 3: Implement locks**

`internal/adapters/outbound/store/locks.go`:

```go
package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Lock is a background review in progress: the process holding it and when it started.
type Lock struct {
	PID     int
	Started time.Time
}

func (s Store) lockPath(key string) string   { return filepath.Join(s.Home, "running", key+".lock") }
func (s Store) failedPath(key string) string { return filepath.Join(s.Home, "failed", key) }

// LogPath is where a detached review of key writes its raw output.
func (s Store) LogPath(key string) string { return filepath.Join(s.Home, "logs", key+".log") }

// Lock claims key for pid. It fails while a live process holds the key; a lock held by a dead PID is replaced.
func (s Store) Lock(key string, pid int, at time.Time) (bool, error) {
	if _, ok := s.Running(key); ok {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(s.lockPath(key)), 0o755); err != nil {
		return false, err
	}
	if err := os.Remove(s.lockPath(key)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	f, err := os.OpenFile(s.lockPath(key), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%d %s\n", pid, at.Format(time.RFC3339))
	return err == nil, err
}

// SetLockPID records pid as the holder of key.
func (s Store) SetLockPID(key string, pid int, at time.Time) error {
	return os.WriteFile(s.lockPath(key), fmt.Appendf(nil, "%d %s\n", pid, at.Format(time.RFC3339)), 0o644)
}

// Running reports the lock on key when its holder is alive.
func (s Store) Running(key string) (Lock, bool) {
	b, err := os.ReadFile(s.lockPath(key))
	if err != nil {
		return Lock{}, false
	}
	var l Lock
	var at string
	if _, err := fmt.Sscanf(string(b), "%d %s", &l.PID, &at); err != nil {
		return Lock{}, false
	}
	l.Started, _ = time.Parse(time.RFC3339, at)
	err = syscall.Kill(l.PID, 0)
	return l, err == nil || errors.Is(err, syscall.EPERM)
}

func (s Store) Unlock(key string) error { return removeIfExists(s.lockPath(key)) }

// MarkFailed records that the detached review of key failed, and where its output is.
func (s Store) MarkFailed(key, log string) error {
	if err := os.MkdirAll(filepath.Dir(s.failedPath(key)), 0o755); err != nil {
		return err
	}
	return os.WriteFile(s.failedPath(key), []byte(log+"\n"), 0o644)
}

// Failed returns the log path of a failed detached review of key.
func (s Store) Failed(key string) (string, bool) {
	b, err := os.ReadFile(s.failedPath(key))
	return strings.TrimSpace(string(b)), err == nil
}

func (s Store) ClearFailed(key string) error { return removeIfExists(s.failedPath(key)) }

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
```

- [ ] **Step 4: Run store tests**

Run: `go test ./internal/adapters/outbound/store/`
Expected: PASS.

- [ ] **Step 5: Write the failing gate unit tests**

Replace `internal/core/app/gate_test.go` with:

```go
package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
)

func gateWith(rv review.Review, found bool) GateSteps {
	return GateSteps{
		Snapshot: func(context.Context, string) (review.RepoID, review.Snapshot, error) {
			return review.RepoID{}, review.Snapshot{HeadTree: strings.Repeat("a", 40), BaseTree: strings.Repeat("b", 40)}, nil
		},
		OptedIn: func(review.RepoID) bool { return true },
		ForKey:  func(review.RepoID, string) (review.Review, bool, error) { return rv, found, nil },
		Running: func(string) (time.Time, bool) { return time.Time{}, false },
		Failed:  func(string) (string, bool) { return "", false },
		Now:     time.Now,
		Min:     review.Blocker,
		Enabled: true,
	}
}

func TestGateNoReviewSaysHowToRunIt(t *testing.T) {
	d := Gate(context.Background(), gateWith(review.Review{}, false), "")
	for _, want := range []string{"no review for aaaaaaaaaaaa-bbbbbbbbbbbb", "vouch review --background", "many minutes",
		"ask the user", "Check the findings with the user"} {
		if d.Allow || !strings.Contains(d.Reason, want) {
			t.Errorf("reason missing %q: %s", want, d.Reason)
		}
	}
}

func TestGateArchivedReviewWinsOverRunningLock(t *testing.T) {
	s := gateWith(review.Review{}, true)
	s.Running = func(string) (time.Time, bool) { return time.Now(), true }
	if d := Gate(context.Background(), s, ""); !d.Allow {
		t.Fatalf("an archived clean review must decide: %+v", d)
	}
}

func TestGateAllowsRepoNotOptedIn(t *testing.T) {
	s := gateWith(review.Review{}, false)
	s.OptedIn = func(review.RepoID) bool { return false }
	if d := Gate(context.Background(), s, ""); !d.Allow || d.Rule != "not opted in" {
		t.Fatalf("%+v", d)
	}
}
```

- [ ] **Step 6: Run to verify failure**

Run: `go test ./internal/core/app/`
Expected: FAIL to compile, unknown fields `OptedIn`, `Running`, `Failed`, `Now`.

- [ ] **Step 7: Rewrite the gate**

Replace `internal/core/app/gate.go` with:

```go
package app

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
)

// Decision is the gate's answer; Rule names the row of the gate table that decided it.
type Decision struct {
	Allow  bool
	Rule   string
	Reason string
}

type GateSteps struct {
	Snapshot func(ctx context.Context, dir string) (review.RepoID, review.Snapshot, error)
	OptedIn  func(repo review.RepoID) bool
	ForKey   func(repo review.RepoID, key string) (review.Review, bool, error)
	Running  func(key string) (time.Time, bool)
	Failed   func(key string) (string, bool)
	Now      func() time.Time
	Min      review.Severity
	Enabled  bool
}

// Gate allows a push only when the code at HEAD has an archived review that passes.
// Directories outside a git repo with an origin, and repos without rules, are not gated.
func Gate(ctx context.Context, s GateSteps, dir string) Decision {
	d := decide(ctx, s, dir)
	slog.InfoContext(ctx, "gate", "rule", d.Rule, "allow", d.Allow)
	return d
}

func decide(ctx context.Context, s GateSteps, dir string) Decision {
	if !s.Enabled {
		return Decision{Allow: true, Rule: "disabled"}
	}
	repo, snap, err := s.Snapshot(ctx, dir)
	if err != nil {
		slog.InfoContext(ctx, "gate: no snapshot", "error", err.Error())
		return Decision{Allow: true, Rule: "no repo"}
	}
	if !s.OptedIn(repo) {
		return Decision{Allow: true, Rule: "not opted in"}
	}
	key := snap.Key()
	rv, ok, err := s.ForKey(repo, key)
	if err != nil {
		return Decision{Rule: "error", Reason: "vouch: " + err.Error()}
	}
	if ok {
		return judge(rv, s.Min)
	}
	if started, ok := s.Running(key); ok {
		return Decision{Rule: "running", Reason: fmt.Sprintf("vouch: review %s running for %s, retry when done",
			key, s.Now().Sub(started).Round(time.Second))}
	}
	if log, ok := s.Failed(key); ok {
		return Decision{Rule: "failed", Reason: fmt.Sprintf("vouch: review %s failed, see %s; run vouch review to retry", key, log)}
	}
	return Decision{Rule: "no review", Reason: fmt.Sprintf("vouch: no review for %s: run `vouch review --background`, "+
		"or ask the user to run vouch review; it can take many minutes. Check the findings with the user, then retry", key)}
}

func judge(rv review.Review, min review.Severity) Decision {
	if blocking := rv.Result.AtOrAbove(min); len(blocking) > 0 {
		return Decision{Rule: "blocking", Reason: listFindings(
			fmt.Sprintf("vouch: review %s has %d finding(s) at %s or above:\n", rv.Meta.ID, len(blocking), min), blocking) +
			"Fix them, commit, run vouch review, then retry."}
	}
	return Decision{Allow: true, Rule: "clean"}
}

func listFindings(head string, fs []review.Finding) string {
	var b strings.Builder
	b.WriteString(head)
	for _, f := range fs {
		fmt.Fprintf(&b, "- %s %s:%d: %s\n", f.Severity, f.Path, f.Line, f.Body)
	}
	return b.String()
}
```

- [ ] **Step 8: Run gate tests**

Run: `go test ./internal/core/app/`
Expected: PASS.

- [ ] **Step 9: Add StartBackground**

`internal/core/app/background.go`:

```go
package app

import (
	"context"
	"errors"
	"log/slog"

	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/logx"
)

// BackgroundSteps start a review of a checkout's HEAD in a detached process.
type BackgroundSteps struct {
	Snapshot func(ctx context.Context, dir string) (review.RepoID, review.Snapshot, error)
	OptedIn  func(repo review.RepoID) bool
	Cached   func(repo review.RepoID, key string) (review.Review, bool, error)
	Lock     func(key string) (bool, error)
	Unlock   func(key string) error
	Spawn    func(ctx context.Context, dir, key string) error
}

// StartBackground starts a detached review of dir's HEAD and reports what it did:
// "no repo", "not opted in", "reviewed", "running" or "started".
func StartBackground(ctx context.Context, s BackgroundSteps, dir string) (string, error) {
	repo, snap, err := s.Snapshot(ctx, dir)
	if err != nil {
		return outcome(ctx, "no repo", nil)
	}
	key := snap.Key()
	ctx = logx.With(ctx, "repo", repo.String(), "key", key)
	if !s.OptedIn(repo) {
		return outcome(ctx, "not opted in", nil)
	}
	if _, ok, err := s.Cached(repo, key); err != nil || ok {
		return outcome(ctx, "reviewed", err)
	}
	if locked, err := s.Lock(key); err != nil || !locked {
		return outcome(ctx, "running", err)
	}
	if err := s.Spawn(ctx, dir, key); err != nil {
		return outcome(ctx, "spawn failed", errors.Join(err, s.Unlock(key)))
	}
	return outcome(ctx, "started", nil)
}

func outcome(ctx context.Context, what string, err error) (string, error) {
	if err != nil {
		slog.ErrorContext(ctx, "background", "outcome", what, "error", err.Error())
		return what, err
	}
	slog.InfoContext(ctx, "background", "outcome", what)
	return what, nil
}
```

- [ ] **Step 10: Wire background, opt-in and the new gate**

In `cmd/vouch/wire.go` (add import `syscall`):

```go
func optedIn(st store.Store) func(review.RepoID) bool {
	return func(r review.RepoID) bool {
		_, err := st.Rules(r)
		return err == nil
	}
}

func backgroundSteps(cfg config.Config) app.BackgroundSteps {
	st := store.Store{Home: cfg.Home}
	return app.BackgroundSteps{
		Snapshot: checkoutSnapshot(gitx.Git{Timeout: cfg.CallTimeout.Duration}),
		OptedIn:  optedIn(st),
		Cached:   st.ForKey,
		Lock:     func(key string) (bool, error) { return st.Lock(key, os.Getpid(), time.Now()) },
		Unlock:   st.Unlock,
		Spawn:    spawn(st),
	}
}

// spawn re-executes vouch as `review --lock-key <key>` in its own session, writing to the key's log,
// and hands the lock to the new process.
func spawn(st store.Store) func(ctx context.Context, dir, key string) error {
	return func(ctx context.Context, dir, key string) error {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(st.LogPath(key)), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(st.LogPath(key), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		c := exec.Command(exe, "review", "--lock-key", key)
		c.Dir, c.Stdout, c.Stderr = dir, f, f
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := c.Start(); err != nil {
			return err
		}
		slog.InfoContext(ctx, "background spawned", "child_pid", c.Process.Pid, "log", st.LogPath(key))
		if err := st.SetLockPID(key, c.Process.Pid, time.Now()); err != nil {
			return err
		}
		return c.Process.Release()
	}
}
```

(add import `log/slog` to `wire.go`). Replace `gateSteps` with:

```go
func gateSteps(cfg config.Config) app.GateSteps {
	st := store.Store{Home: cfg.Home}
	min, _ := review.ParseSeverity(cfg.GateSeverity)
	return app.GateSteps{
		Snapshot: checkoutSnapshot(gitx.Git{Timeout: cfg.CallTimeout.Duration}),
		OptedIn:  optedIn(st),
		ForKey:   st.ForKey,
		Running: func(key string) (time.Time, bool) {
			l, ok := st.Running(key)
			return l.Started, ok
		},
		Failed:  st.Failed,
		Now:     time.Now,
		Min:     min,
		Enabled: cfg.GateEnabled,
	}
}
```

- [ ] **Step 11: Add the review flags**

In `cmd/vouch/main.go` (add imports `log/slog`, `errors`, `github.com/tunedev/vouch/internal/logx`), replace `cmdReview` with:

```go
func cmdReview(ctx context.Context, cfg config.Config, args []string) int {
	fs := flag.NewFlagSet("review", flag.ContinueOnError)
	refresh := fs.Bool("refresh", false, "ignore an archived review for this code")
	background := fs.Bool("background", false, "start the review in a detached process and return")
	lockKey := fs.String("lock-key", "", "internal: the background lock this detached run releases")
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
	cwd, _ := os.Getwd()
	if *background {
		out, err := app.StartBackground(ctx, backgroundSteps(cfg), cwd)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(os.Stderr, "vouch: background review:", out)
		return 0
	}
	if *lockKey != "" {
		ctx = logx.With(ctx, "detached", true, "lock_key", *lockKey)
		code := reviewNow(ctx, cfg, cwd, fs.Arg(0), *refresh)
		release(ctx, store.Store{Home: cfg.Home}, *lockKey, code)
		return code
	}
	return reviewNow(ctx, cfg, cwd, fs.Arg(0), *refresh)
}

func reviewNow(ctx context.Context, cfg config.Config, cwd, arg string, refresh bool) int {
	if err := preflight(ctx, cfg, "git", "gh", cfg.Reviewer, cfg.GitNexusBin); err != nil {
		return fail(err)
	}
	rv, cached, err := app.RunReview(ctx, reviewSteps(cfg), cwd, arg, refresh)
	if err != nil {
		return fail(err)
	}
	if cached {
		fmt.Fprintf(os.Stderr, "vouch: archived review %s for key %s (use --refresh to re-run)\n", rv.Meta.ID, rv.Meta.Key)
	} else {
		fmt.Fprintf(os.Stderr, "vouch: review %s saved\n", rv.Meta.ID)
	}
	fmt.Print(rv.Markdown)
	return 0
}

// release ends a detached review: it records a failure for the gate to report, then frees the key.
func release(ctx context.Context, st store.Store, key string, code int) {
	var err error
	if code == 0 {
		err = st.ClearFailed(key)
	} else {
		err = st.MarkFailed(key, st.LogPath(key))
	}
	err = errors.Join(err, st.Unlock(key))
	slog.InfoContext(ctx, "background finished", "exit", code)
	if err != nil {
		slog.ErrorContext(ctx, "background release", "error", err.Error())
	}
}
```

- [ ] **Step 12: Write the failing e2e tests**

In `cmd/vouch/e2e_test.go` (add imports `fmt`, `time`), add helpers:

```go
func (w *world) exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (w *world) lockPath() string { return filepath.Join(w.home, "running", w.key()+".lock") }

func (w *world) waitFor(what string, cond func() bool) {
	w.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if cond() {
			return
		}
	}
	w.t.Fatalf("timed out waiting for %s", what)
}

func (w *world) writeLock(pid int, started time.Time) {
	os.MkdirAll(filepath.Join(w.home, "running"), 0o755)
	os.WriteFile(w.lockPath(), []byte(fmt.Sprintf("%d %s\n", pid, started.Format(time.RFC3339))), 0o644)
}
```

Add tests:

```go
func TestBackgroundReviewRunsDetached(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	_, errOut, code := w.vouch("", "review", "--background")
	if code != 0 || !strings.Contains(errOut, "started") {
		t.Fatalf("code %d: %s", code, errOut)
	}
	w.waitFor("detached review", func() bool { return len(w.reviewDirs()) == 1 && !w.exists(w.lockPath()) })
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("gate after background review: %d %s", code, errOut)
	}
	if _, errOut, _ := w.vouch("", "review", "--background"); !strings.Contains(errOut, "reviewed") {
		t.Fatalf("second launch must see the review: %s", errOut)
	}
	if !w.logHas(func(l map[string]any) bool {
		return l["detached"] == true && l["msg"] == "step done" && l["step"] == "save" && l["key"] == w.key()
	}) {
		t.Fatal("the detached run must log under its key")
	}
}

func TestBackgroundNotOptedInDoesNothing(t *testing.T) {
	w := newWorld(t)
	_, errOut, code := w.vouch("", "review", "--background")
	if code != 0 || !strings.Contains(errOut, "not opted in") || w.exists(w.lockPath()) {
		t.Fatalf("code %d: %s", code, errOut)
	}
}

func TestBackgroundFailureIsReportedByGate(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.setCodexOutput(`not json`)
	w.vouch("", "review", "--background")
	failed := filepath.Join(w.home, "failed", w.key())
	w.waitFor("failure marker", func() bool { return w.exists(failed) && !w.exists(w.lockPath()) })
	log := filepath.Join(w.home, "logs", w.key()+".log")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "failed, see "+log) {
		t.Fatalf("gate: %d %s", code, errOut)
	}
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "schema validation") {
		t.Fatalf("log must hold the failure:\n%s", b)
	}
}

func TestGateReportsRunningReview(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.writeLock(os.Getpid(), time.Now().Add(-3*time.Minute))
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "running for 3m") {
		t.Fatalf("gate: %d %s", code, errOut)
	}
	if _, errOut, _ := w.vouch("", "review", "--background"); !strings.Contains(errOut, "running") {
		t.Fatalf("launch while running: %s", errOut)
	}
}

func TestStaleLockIsReplaced(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	dead := exec.Command("true")
	dead.Run()
	w.writeLock(dead.Process.Pid, time.Now().Add(-time.Hour))
	if _, errOut, _ := w.vouch("", "review", "--background"); !strings.Contains(errOut, "started") {
		t.Fatalf("stale lock must be replaced: %s", errOut)
	}
	w.waitFor("review after stale lock", func() bool { return len(w.reviewDirs()) == 1 && !w.exists(w.lockPath()) })
}
```

In `TestGateDecisions`, replace the first assertion (no rules) with:

```go
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("a repo without rules is not gated: %d %s", code, errOut)
	}
```

- [ ] **Step 13: Run the whole suite**

Run: `go test ./...`
Expected: PASS.

- [ ] **Step 14: Update README**

In `README.md`, under `## Opt a repo in`, append:

```markdown
A repo without `rules.md` is never gated and never reviewed in the background.
```

In the Commands block, change the `review` line and add one:

```
vouch review [target]   review and archive; target: PR number or URL, branch, base...head, local
vouch review --background   review HEAD in a detached process; returns at once
```

Under `## Where things live`, add to the block:

```
~/.vouch/running/<key>.lock                          a background review in progress (pid, start)
~/.vouch/failed/<key>                                a failed background review; holds its log path
~/.vouch/logs/<key>.log                              raw output of a background review
```

- [ ] **Step 15: Commit**

```bash
git add internal cmd/vouch README.md
git commit -m "Run reviews in a detached background process; gate reports running and failed reviews

vouch review --background locks the review key, re-executes itself as a
detached review of HEAD and returns. The gate now distinguishes a review
that is running or failed from one never started, and allows repos that
have no rules.md, which makes a machine-wide hook safe."
```

---

### Task 5: Global git hooks

**Files:**
- Create: `internal/adapters/inbound/githooks/githooks.go`
- Modify: `cmd/vouch/main.go`, `cmd/vouch/e2e_test.go`, `README.md`

**Interfaces:**
- Consumes: `vouch review --background`, `vouch gate` (Task 4).
- Produces: `githooks.Dir(home string) string`; `githooks.Install(ctx context.Context, timeout time.Duration, dir, vouch string) (bool, error)`; `githooks.Covers(ctx context.Context, timeout time.Duration, repoDir, dir string) bool`; e2e helper `(*world).gitErr(dir string, args ...string) (string, error)`.

- [ ] **Step 1: Isolate test git config and add gitErr**

In `newWorld`, add to `w.env`: `"GIT_CONFIG_GLOBAL="+filepath.Join(root, ".gitconfig"), "GIT_CONFIG_NOSYSTEM=1",`.

Replace `(*world).git` with:

```go
func (w *world) gitErr(dir string, args ...string) (string, error) {
	c := exec.Command("git", args...)
	c.Dir, c.Env = dir, w.env
	out, err := c.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (w *world) git(dir string, args ...string) string {
	w.t.Helper()
	out, err := w.gitErr(dir, args...)
	if err != nil {
		w.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}
```

Run: `go test ./cmd/vouch/`
Expected: PASS (no behaviour change).

- [ ] **Step 2: Write the failing e2e tests**

```go
func TestGitHooksReviewOnCommitAndGatePush(t *testing.T) {
	w := newWorld(t)
	if _, errOut, code := w.vouch("", "install-hook", "--git"); code != 0 {
		t.Fatalf("install: %d %s", code, errOut)
	}
	if got := w.git(w.checkout, "config", "core.hooksPath"); got != filepath.Join(w.home, "githooks") {
		t.Fatalf("core.hooksPath = %q", got)
	}
	os.WriteFile(filepath.Join(w.checkout, ".git", "hooks", "pre-commit"),
		[]byte("#!/bin/sh\ntouch \"$FAKE_LOGS/repo-pre-commit\"\n"), 0o755)

	w.commit("before opt-in")
	if !w.exists(filepath.Join(w.logs, "repo-pre-commit")) {
		t.Fatal("the repo's own pre-commit hook must still run")
	}
	if out, err := w.gitErr(w.checkout, "push", "-q", "origin", "feat"); err != nil {
		t.Fatalf("a repo that has not opted in must push untouched: %v\n%s", err, out)
	}

	w.writeRules()
	f := filepath.Join(w.checkout, "calc.go")
	b, _ := os.ReadFile(f)
	os.WriteFile(f, append(b, []byte("// unhooked\n")...), 0o644)
	w.git(w.checkout, "-c", "core.hooksPath=/nonexistent", "commit", "-qam", "unhooked")
	if out, err := w.gitErr(w.checkout, "push", "-q", "origin", "feat"); err == nil || !strings.Contains(out, "no review for") {
		t.Fatalf("pre-push must refuse an unreviewed head: %v\n%s", err, out)
	}

	w.commit("after opt-in")
	w.waitFor("post-commit review", func() bool { return len(w.reviewDirs()) == 1 && !w.exists(w.lockPath()) })
	if out, err := w.gitErr(w.checkout, "push", "-q", "origin", "feat"); err != nil {
		t.Fatalf("a reviewed head must push: %v\n%s", err, out)
	}
}

func TestGitHooksInstallRefusesForeignHooksPath(t *testing.T) {
	w := newWorld(t)
	w.git("", "config", "--global", "core.hooksPath", "/elsewhere")
	if _, errOut, code := w.vouch("", "install-hook", "--git"); code == 0 || !strings.Contains(errOut, "/elsewhere") {
		t.Fatalf("code %d: %s", code, errOut)
	}
}
```

- [ ] **Step 3: Run to verify failure**

Run: `go test ./cmd/vouch/ -run TestGitHooks`
Expected: FAIL, `install` exits non-zero or `core.hooksPath` is empty (the `--git` flag does not exist).

- [ ] **Step 4: Implement githooks**

`internal/adapters/inbound/githooks/githooks.go`:

```go
// Package githooks installs a global git hooks directory that runs vouch on commit and push,
// and hands every hook on to the repo's own .git/hooks.
package githooks

import (
	"context"
	"fmt"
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
	"pre-push", "reference-transaction", "post-rewrite", "post-index-change", "sendemail-validate",
	"push-to-checkout", "pre-auto-gc",
}

// passthrough runs the repo's own hook of the same name, with the same arguments and stdin.
const passthrough = `h="$(git rev-parse --git-common-dir)/hooks/$(basename "$0")"
[ -x "$h" ] && exec "$h" "$@"
exit 0
`

func Dir(home string) string { return filepath.Join(home, "githooks") }

func script(name, vouch string) string {
	s := "#!/bin/sh\n" + marker + "\n"
	switch name {
	case "post-commit":
		s += "'" + vouch + "' review --background >/dev/null 2>&1\n"
	case "pre-push":
		s += "'" + vouch + "' gate </dev/null || exit 1\n"
	}
	return s + passthrough
}

// Install writes the hooks into dir and points the global core.hooksPath at it.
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
```

- [ ] **Step 5: Add `install-hook --git`**

In `cmd/vouch/main.go` (add import `github.com/tunedev/vouch/internal/adapters/inbound/githooks`), change the dispatch to `return cmdInstallHook(ctx, cfg, args[1:])`, update the usage line to `install-hook [--git]   add the Claude hooks, or with --git the global git hooks`, and replace `cmdInstallHook`:

```go
func cmdInstallHook(ctx context.Context, cfg config.Config, args []string) int {
	fs := flag.NewFlagSet("install-hook", flag.ContinueOnError)
	git := fs.Bool("git", false, "install global git hooks (core.hooksPath) instead of the Claude hooks")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	exe, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	if *git {
		dir := githooks.Dir(cfg.Home)
		changed, err := githooks.Install(ctx, cfg.CallTimeout.Duration, dir, exe)
		if err != nil {
			return fail(err)
		}
		if changed {
			fmt.Println("vouch: global core.hooksPath set to", dir)
		} else {
			fmt.Println("vouch: git hooks refreshed in", dir)
		}
		return 0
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

- [ ] **Step 6: Run the whole suite**

Run: `go test ./...`
Expected: PASS.

- [ ] **Step 7: Update README**

Under `## Install`, add after the code block:

````markdown
To review on every commit and gate pushes from any terminal:

```
vouch install-hook --git   # sets the global core.hooksPath to ~/.vouch/githooks
```

`post-commit` starts a background review; `pre-push` runs the gate. Every hook then
runs the repo's own `.git/hooks/<name>`, so existing per-repo hooks keep working.
Repos that set their own `core.hooksPath` (husky, lefthook) are not reached.
````

- [ ] **Step 8: Commit**

```bash
git add internal/adapters/inbound/githooks cmd/vouch README.md
git commit -m "Add install-hook --git: global post-commit review and pre-push gate"
```

---

### Task 6: Claude PostToolUse hook starts reviews on commit

**Files:**
- Modify: `internal/adapters/inbound/hook/hook.go`, `internal/adapters/inbound/hook/hook_test.go`, `cmd/vouch/main.go`, `cmd/vouch/e2e_test.go`, `README.md`

**Interfaces:**
- Consumes: `app.StartBackground`, `backgroundSteps` (Task 4); `githooks.Covers`, `githooks.Dir` (Task 5).
- Produces: `hook.Action` (`hook.Push`, `hook.PRCreate`, `hook.Commit`); `hook.Match{Action Action; Dir string}`; `hook.Classify(command, cwd string) []hook.Match` (replaces `ShouldGate`); `hook.Find(ms []hook.Match, as ...hook.Action) (hook.Match, bool)`; `hook.Payload.HookEventName`; `hook.Install` adds both `PreToolUse` and `PostToolUse`.

- [ ] **Step 1: Write the failing hook unit tests**

In `internal/adapters/inbound/hook/hook_test.go` (add import `reflect`), replace `TestShouldGate` with:

```go
func TestClassify(t *testing.T) {
	cases := []struct {
		cmd  string
		want []Match
	}{
		{"git push origin feat", []Match{{Push, "/w"}}},
		{"git add . && git commit -m x && git push", []Match{{Commit, "/w"}, {Push, "/w"}}},
		{"git -C ../other push", []Match{{Push, "/other"}}},
		{"FOO=1 git push --force-with-lease", []Match{{Push, "/w"}}},
		{"gh pr create --fill", []Match{{PRCreate, "/w"}}},
		{"git status", nil},
		{"echo git push", nil},
		{"ls", nil},
		{"git add .\ngit push", []Match{{Push, "/w"}}},
		{"(git push)", []Match{{Push, "/w"}}},
		{"{ git push; }", []Match{{Push, "/w"}}},
		{"git --no-pager push", []Match{{Push, "/w"}}},
		{"git -c core.x=y push origin", []Match{{Push, "/w"}}},
		{"git --git-dir=.git push", []Match{{Push, "/w"}}},
		{"cd ../repo && git push", []Match{{Push, "/repo"}}},
		{"cd /abs && git -C sub push", []Match{{Push, "/abs/sub"}}},
		{"git push-foo", nil},
		{"git log --oneline", nil},
		{"git commit -m x", []Match{{Commit, "/w"}}},
		{"git -C ../o commit --amend --no-edit", []Match{{Commit, "/o"}}},
		{"git commit-tree abc", nil},
	}
	for _, c := range cases {
		if got := Classify(c.cmd, "/w"); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %v want %v", c.cmd, got, c.want)
		}
	}
}
```

In `TestInstallIsIdempotentAndPreservesSettings`, change the final check to:

```go
	if s["model"] != "x" || hooks["Stop"] == nil || len(hooks["PreToolUse"].([]any)) != 1 || len(hooks["PostToolUse"].([]any)) != 1 {
		t.Fatalf("settings: %s", b)
	}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/adapters/inbound/hook/`
Expected: FAIL to compile, `undefined: Match`.

- [ ] **Step 3: Implement Classify and the two-event install**

In `internal/adapters/inbound/hook/hook.go`:

Change the package comment to `// Package hook adapts Claude Code's PreToolUse and PostToolUse hooks to vouch.` Add to `Payload`: `HookEventName string \`json:"hook_event_name"\``.

Replace `ShouldGate` and `gitPushDir` with:

```go
type Action string

const (
	Push     Action = "push"
	PRCreate Action = "pr_create"
	Commit   Action = "commit"
)

// Match is one action a command performs and the directory it acts on.
type Match struct {
	Action Action
	Dir    string
}

// Classify lists, in order, the pushes, PR creations and commits in command.
// A preceding `cd <path>` segment changes the directory for later segments.
func Classify(command, cwd string) []Match {
	dir := cwd
	var ms []Match
	for _, seg := range segments.Split(command, -1) {
		s := strings.TrimRight(strings.TrimLeft(strings.TrimSpace(seg), "({ \t"), ")} \t")
		words := strings.Fields(assigns.ReplaceAllString(s, ""))
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "cd":
			if len(words) > 1 {
				dir = resolve(dir, words[1])
			}
		case "git":
			switch sub, d := gitSub(words[1:], dir); sub {
			case "push":
				ms = append(ms, Match{Push, d})
			case "commit":
				ms = append(ms, Match{Commit, d})
			}
		case "gh":
			if len(words) > 2 && words[1] == "pr" && words[2] == "create" {
				ms = append(ms, Match{PRCreate, dir})
			}
		}
	}
	return ms
}

// Find returns the first match whose action is one of as.
func Find(ms []Match, as ...Action) (Match, bool) {
	for _, m := range ms {
		if slices.Contains(as, m.Action) {
			return m, true
		}
	}
	return Match{}, false
}

// gitSub skips git global options and returns the subcommand and the directory it acts on.
func gitSub(args []string, dir string) (string, string) {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-C" && i+1 < len(args):
			i++
			dir = resolve(dir, args[i])
		case a == "-c" && i+1 < len(args):
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return a, dir
		}
	}
	return "", dir
}
```

(add import `slices`). Replace `Install` with:

```go
// Install adds a Bash hook running command for PreToolUse and for PostToolUse to the settings file, once each.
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
	changed := false
	for _, event := range []string{"PreToolUse", "PostToolUse"} {
		entries, _ := hooks[event].([]any)
		if hasCommand(entries, command) {
			continue
		}
		hooks[event] = append(entries, map[string]any{
			"matcher": "Bash",
			"hooks":   []any{map[string]any{"type": "command", "command": command, "timeout": 15, "statusMessage": "vouch"}},
		})
		changed = true
	}
	if !changed {
		return false, nil
	}
	settings["hooks"] = hooks
	out, _ := json.MarshalIndent(settings, "", "  ")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(settingsPath, append(out, '\n'), 0o644)
}

func hasCommand(entries []any, command string) bool {
	for _, entry := range entries {
		for _, h := range asList(entry, "hooks") {
			if m, ok := h.(map[string]any); ok && m["command"] == command {
				return true
			}
		}
	}
	return false
}
```

- [ ] **Step 4: Run hook unit tests**

Run: `go test ./internal/adapters/inbound/hook/`
Expected: PASS.

- [ ] **Step 5: Write the failing e2e tests**

In `cmd/vouch/e2e_test.go`:

```go
func hookEvent(event, cmd, cwd string) string {
	b, _ := json.Marshal(map[string]any{"hook_event_name": event, "tool_name": "Bash",
		"tool_input": map[string]any{"command": cmd}, "cwd": cwd})
	return string(b)
}

func TestPostToolUseCommitStartsBackgroundReview(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	if out, _, code := w.vouch(hookEvent("PostToolUse", "git add . && git commit -m x", w.checkout), "hook"); code != 0 || out != "" {
		t.Fatalf("code %d out %s", code, out)
	}
	w.waitFor("review started by PostToolUse", func() bool { return len(w.reviewDirs()) == 1 && !w.exists(w.lockPath()) })
}

func TestPostToolUseSkipsRepoCoveredByGitHooks(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.git("", "config", "--global", "core.hooksPath", filepath.Join(w.home, "githooks"))
	w.vouch(hookEvent("PostToolUse", "git commit -m x", w.checkout), "hook")
	if w.exists(w.lockPath()) || len(w.reviewDirs()) != 0 {
		t.Fatal("a repo covered by the git post-commit hook must not get a second review")
	}
	if !w.logHas(func(l map[string]any) bool { return l["outcome"] == "covered by git hook" }) {
		t.Fatal("the skip must be logged")
	}
}
```

In `TestInstallHookWritesGlobalSettings`, change `strings.Count(string(b), " hook\"") != 1` to `!= 2`.

- [ ] **Step 6: Run to verify failure**

Run: `go test ./cmd/vouch/ -run 'TestPostToolUse|TestInstallHook'`
Expected: FAIL to compile (`hook.ShouldGate` is gone from `main.go`).

- [ ] **Step 7: Dispatch on the hook event**

In `cmd/vouch/main.go`, replace `cmdHook` with:

```go
func cmdHook(ctx context.Context, cfg config.Config) int {
	var p hook.Payload
	if err := json.NewDecoder(os.Stdin).Decode(&p); err != nil {
		return 0
	}
	ms := hook.Classify(p.ToolInput.Command, p.Cwd)
	ctx = logx.With(ctx, "event", p.HookEventName)
	if p.HookEventName == "PostToolUse" {
		if m, ok := hook.Find(ms, hook.Commit); ok {
			postCommit(logx.With(ctx, "action", string(m.Action), "dir", m.Dir), cfg, m.Dir)
		}
		return 0
	}
	if m, ok := hook.Find(ms, hook.Push, hook.PRCreate); ok {
		ctx = logx.With(ctx, "action", string(m.Action), "dir", m.Dir)
		if d := app.Gate(ctx, gateSteps(cfg), m.Dir); !d.Allow {
			os.Stdout.Write(hook.Deny(d.Reason))
		}
	}
	return 0
}

// postCommit starts a background review after Claude commits, unless vouch's git post-commit hook already did.
func postCommit(ctx context.Context, cfg config.Config, dir string) {
	if githooks.Covers(ctx, cfg.CallTimeout.Duration, dir, githooks.Dir(cfg.Home)) {
		slog.InfoContext(ctx, "hook", "outcome", "covered by git hook")
		return
	}
	app.StartBackground(ctx, backgroundSteps(cfg), dir)
}
```

- [ ] **Step 8: Run the whole suite**

Run: `go test ./...`
Expected: PASS.

- [ ] **Step 9: Update README**

Change the `vouch install-hook` comment in `## Install` to `# Claude Code hooks: gate pushes, review commits`, and add under the `--git` paragraph:

```markdown
The Claude Code hooks gate `git push` and `gh pr create` before they run, and start a
background review after Claude commits in a repo the git hooks do not reach.
```

- [ ] **Step 10: Commit**

```bash
git add internal/adapters/inbound/hook cmd/vouch README.md
git commit -m "Start a background review from Claude's PostToolUse hook on commit"
```

---

### Task 7: Human-only ack

**Files:**
- Create: `internal/core/app/ack.go`
- Modify: `internal/core/review/meta.go`, `internal/adapters/outbound/store/store.go`, `internal/adapters/outbound/store/store_test.go`, `internal/core/app/gate.go`, `internal/core/app/gate_test.go`, `internal/adapters/inbound/hook/hook.go`, `internal/adapters/inbound/hook/hook_test.go`, `cmd/vouch/main.go`, `cmd/vouch/wire.go`, `cmd/vouch/e2e_test.go`, `README.md`

**Interfaces:**
- Consumes: `checkoutSnapshot`, `store.ForKey` (Task 3); `judge`, `listFindings` (Task 4); `hook.Classify`, `hook.Find` (Task 6).
- Produces: `review.Review.AckedAt time.Time`; `(store.Store).Ack(id string, at time.Time) error`; `app.AckSteps`; `app.Ack(ctx context.Context, s app.AckSteps, dir, id string) (review.Review, error)`; `hook.AckAction` value `"ack"`.

- [ ] **Step 1: Store ack (test first)**

Append to `internal/adapters/outbound/store/store_test.go`:

```go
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
```

Run: `go test ./internal/adapters/outbound/store/ -run TestAck`
Expected: FAIL, `got.AckedAt undefined`.

In `internal/core/review/meta.go`, add to `Review`: `AckedAt  time.Time`.

In `store.go`, add:

```go
// Ack records that a person has seen review id's findings.
func (s Store) Ack(id string, at time.Time) error {
	rv, err := s.Load(id)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.reviewsDir(rv.Meta.Repo), id, "ack.json"), mustJSON(ack{AckedAt: at}), 0o644)
}

type ack struct {
	AckedAt time.Time `json:"acked_at"`
}
```

In `loadDir`, before `return rv, nil`:

```go
	var a ack
	if readJSON(filepath.Join(dir, "ack.json"), &a) == nil {
		rv.AckedAt = a.AckedAt
	}
```

(add import `time` to `store.go`). Run: `go test ./internal/adapters/outbound/store/` - Expected: PASS.

- [ ] **Step 2: Gate requires an ack (test first)**

Append to `internal/core/app/gate_test.go`:

```go
func TestGateNeedsAckForNonBlockingFindings(t *testing.T) {
	rv := review.Review{Meta: review.Meta{ID: "r1"}, Result: review.Result{Findings: []review.Finding{
		{Path: "a.go", Line: 3, Severity: review.Minor, Body: "meh"}}}}
	d := Gate(context.Background(), gateWith(rv, true), "")
	for _, want := range []string{"meh", "Only the user can acknowledge", "! vouch ack"} {
		if d.Allow || d.Rule != "unacked" || !strings.Contains(d.Reason, want) {
			t.Errorf("unacked: missing %q: %+v", want, d)
		}
	}
	rv.AckedAt = time.Now()
	if d := Gate(context.Background(), gateWith(rv, true), ""); !d.Allow || d.Rule != "acked" {
		t.Fatalf("acked: %+v", d)
	}
	rv.Result.Findings[0].Severity = review.Blocker
	if d := Gate(context.Background(), gateWith(rv, true), ""); d.Allow {
		t.Fatal("an ack must not clear a blocker")
	}
}
```

Run: `go test ./internal/core/app/ -run TestGateNeedsAck` - Expected: FAIL (`Allow` is true for the minor finding).

In `gate.go`, replace `judge` with:

```go
func judge(rv review.Review, min review.Severity) Decision {
	if blocking := rv.Result.AtOrAbove(min); len(blocking) > 0 {
		return Decision{Rule: "blocking", Reason: listFindings(
			fmt.Sprintf("vouch: review %s has %d finding(s) at %s or above:\n", rv.Meta.ID, len(blocking), min), blocking) +
			"Fix them, commit, run vouch review, then retry."}
	}
	if len(rv.Result.Findings) == 0 {
		return Decision{Allow: true, Rule: "clean"}
	}
	if !rv.AckedAt.IsZero() {
		return Decision{Allow: true, Rule: "acked"}
	}
	return Decision{Rule: "unacked", Reason: listFindings(
		fmt.Sprintf("vouch: review %s has %d finding(s) nobody has acknowledged:\n", rv.Meta.ID, len(rv.Result.Findings)), rv.Result.Findings) +
		"Show these findings to the user. Only the user can acknowledge them, by running: vouch ack (in Claude Code: ! vouch ack)"}
}
```

Run: `go test ./internal/core/app/` - Expected: PASS.

- [ ] **Step 3: Add the Ack use case**

`internal/core/app/ack.go`:

```go
package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
)

type AckSteps struct {
	Snapshot func(ctx context.Context, dir string) (review.RepoID, review.Snapshot, error)
	ForKey   func(repo review.RepoID, key string) (review.Review, bool, error)
	Load     func(id string) (review.Review, error)
	Ack      func(id string, at time.Time) error
	Now      func() time.Time
}

// Ack records that a person has seen the findings of review id, or of the review for dir's HEAD when id is empty.
func Ack(ctx context.Context, s AckSteps, dir, id string) (review.Review, error) {
	rv, err := ackTarget(ctx, s, dir, id)
	if err != nil {
		return rv, err
	}
	if err := s.Ack(rv.Meta.ID, s.Now()); err != nil {
		return rv, err
	}
	slog.InfoContext(ctx, "ack", "review_id", rv.Meta.ID, "key", rv.Meta.Key, "findings", len(rv.Result.Findings))
	return rv, nil
}

func ackTarget(ctx context.Context, s AckSteps, dir, id string) (review.Review, error) {
	if id != "" {
		return s.Load(id)
	}
	repo, snap, err := s.Snapshot(ctx, dir)
	if err != nil {
		return review.Review{}, err
	}
	rv, ok, err := s.ForKey(repo, snap.Key())
	if err == nil && !ok {
		err = fmt.Errorf("no review for %s: run vouch review first", snap.Key())
	}
	return rv, err
}
```

- [ ] **Step 4: Hook denies ack (test first)**

In `hook_test.go` `TestClassify`, add cases:

```go
		{"vouch ack", []Match{{AckAction, "/w"}}},
		{"cd /r && ~/.local/bin/vouch ack 2026-x", []Match{{AckAction, "/r"}}},
		{"vouch list", nil},
```

Run: `go test ./internal/adapters/inbound/hook/` - Expected: FAIL to compile, `undefined: AckAction`.

In `hook.go`, add to the `Action` constants: `AckAction Action = "ack"`, and in `Classify`'s `switch words[0]`, add a `default:` case:

```go
		default:
			if filepath.Base(words[0]) == "vouch" && len(words) > 1 && words[1] == "ack" {
				ms = append(ms, Match{AckAction, dir})
			}
```

Run: `go test ./internal/adapters/inbound/hook/` - Expected: PASS.

- [ ] **Step 5: Write the failing e2e tests**

In `TestGateDecisions`, replace the final block (minor review, expect allow) with:

```go
	w.setCodexOutput(`{"verdict":"ok","findings":[{"path":"calc.go","line":4,"severity":"minor","body":"meh","evidence":"e"}]}`)
	w.vouch("", "review", "--refresh")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "vouch ack") {
		t.Fatalf("unacked: %d %s", code, errOut)
	}
	if out, errOut, code := w.vouch("", "ack"); code != 0 || !strings.Contains(out, "meh") {
		t.Fatalf("ack: %d %s %s", code, out, errOut)
	}
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("acked: %d %s", code, errOut)
	}
```

Add:

```go
func TestAckSurvivesMessageOnlyAmend(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.setCodexOutput(`{"verdict":"ok","findings":[{"path":"calc.go","line":4,"severity":"minor","body":"meh","evidence":"e"}]}`)
	w.vouch("", "review")
	w.vouch("", "ack")
	w.git(w.checkout, "commit", "-q", "--amend", "-m", "reworded")
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("ack must follow the review across a same-tree amend: %d %s", code, errOut)
	}
}

func TestAckWithoutReviewFails(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	if _, errOut, code := w.vouch("", "ack"); code != 1 || !strings.Contains(errOut, "no review for") {
		t.Fatalf("%d %s", code, errOut)
	}
}

func TestHookDeniesAckFromClaude(t *testing.T) {
	w := newWorld(t)
	out, _, code := w.vouch(hookInput("vouch ack", w.checkout), "hook")
	if code != 0 || !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "only the user") {
		t.Fatalf("code %d out %s", code, out)
	}
}
```

- [ ] **Step 6: Run to verify failure**

Run: `go test ./cmd/vouch/ -run 'TestGateDecisions|TestAck|TestHookDeniesAck'`
Expected: FAIL, `vouch ack` prints usage and exits 2.

- [ ] **Step 7: Wire ack**

In `cmd/vouch/wire.go`:

```go
func ackSteps(cfg config.Config) app.AckSteps {
	st := store.Store{Home: cfg.Home}
	return app.AckSteps{
		Snapshot: checkoutSnapshot(gitx.Git{Timeout: cfg.CallTimeout.Duration}),
		ForKey:   st.ForKey,
		Load:     st.Load,
		Ack:      st.Ack,
		Now:      time.Now,
	}
}
```

In `cmd/vouch/main.go`, add the usage line `  ack [review-id]     acknowledge a review's findings (user only)`, the dispatch case `case "ack": return cmdAck(ctx, cfg, args[1:])`, and:

```go
func cmdAck(ctx context.Context, cfg config.Config, args []string) int {
	if len(args) > 1 {
		fmt.Fprintln(os.Stderr, "usage: vouch ack [review-id]")
		return 2
	}
	id := ""
	if len(args) == 1 {
		id = args[0]
	}
	cwd, _ := os.Getwd()
	rv, err := app.Ack(ctx, ackSteps(cfg), cwd, id)
	if err != nil {
		return fail(err)
	}
	fmt.Printf("vouch: acknowledged review %s\n", rv.Meta.ID)
	for _, f := range rv.Result.Findings {
		fmt.Printf("- %s %s:%d: %s\n", f.Severity, f.Path, f.Line, f.Body)
	}
	return 0
}
```

In `cmdHook`, before the push/PR gate block, add:

```go
	if m, ok := hook.Find(ms, hook.AckAction); ok {
		slog.InfoContext(ctx, "hook", "action", string(m.Action), "dir", m.Dir, "allow", false)
		os.Stdout.Write(hook.Deny("vouch: only the user can acknowledge review findings. " +
			"Show them the findings and ask them to run: ! vouch ack"))
		return 0
	}
```

- [ ] **Step 8: Run the whole suite**

Run: `go test ./...`
Expected: PASS.

- [ ] **Step 9: Update README**

In the Commands block add `vouch ack [id]          acknowledge a review's findings; only you, never Claude`, and add a section after `## How a review is identified`:

```markdown
## Commit, review, ack, push

A commit starts a background review. The gate refuses a push while the review is
running, if it failed, or if it has findings at or above `gate_severity` (fix those).
Any other findings need `vouch ack` (`! vouch ack` inside Claude Code) after you have
read them; Claude's hook refuses to run `vouch ack` itself. An ack belongs to the
review, so it survives an amend that leaves the code unchanged.
```

- [ ] **Step 10: Commit**

```bash
git add internal cmd/vouch README.md
git commit -m "Require a user-only vouch ack before pushing a review with findings

The gate only checked that a review existed, so a review full of major
findings let the push through and 'check with the user' was a convention.
Non-blocking findings now need vouch ack, recorded as ack.json beside the
review. Claude's PreToolUse hook denies vouch ack, so only the user can
run it. Blockers still need fixing; an ack never clears them."
```

---

### Task 8: Missing-gitnexus message, and the increment note

**Files:**
- Modify: `cmd/vouch/wire.go`, `cmd/vouch/e2e_test.go`, `NOTES.md`

**Interfaces:**
- Consumes: nothing new.
- Produces: nothing new.

- [ ] **Step 1: Write the failing e2e test**

```go
func TestMissingGitNexusNamesConfigKey(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.env = append(w.env, "VOUCH_GITNEXUS_BIN=gitnexus-missing")
	_, errOut, code := w.vouch("", "review")
	want := "set gitnexus_bin in " + filepath.Join(w.home, "config.toml")
	if code != 1 || !strings.Contains(errOut, want) {
		t.Fatalf("code %d: %s", code, errOut)
	}
}
```

Run: `go test ./cmd/vouch/ -run TestMissingGitNexus`
Expected: FAIL, stderr holds `gitnexus-missing not found on PATH: ` with an empty fix.

- [ ] **Step 2: Fix the message**

In `preflight` in `cmd/vouch/wire.go`, replace the `cfg.GitNexusBin` entry of `fixes` with:

```go
		cfg.GitNexusBin: "install it (npm i -g gitnexus) or set gitnexus_bin in " + filepath.Join(cfg.Home, "config.toml"),
```

Run: `go test ./...`
Expected: PASS.

- [ ] **Step 3: Manual acceptance on this repo**

Run, from `~/forge/vouch` after `make install`:

```
vouch install-hook --git
vouch install-hook
git commit --allow-empty -m "probe"   # starts a background review
vouch gate; echo "exit $?"            # expect: running
jq -c 'select(.cmd=="review" and .detached==true) | {msg, step, duration_ms}' ~/.vouch/logs/vouch.jsonl | tail
git commit --amend -m "probe reworded" && vouch review   # expect: archived review, no reviewer call
git reset --hard HEAD~1
```

Paste the output into the note below.

- [ ] **Step 4: Write the increment note**

Append to `NOTES.md` a section `## Increment: review key, commit trigger, ack (2026-10-02)` with four subsections, each written from what actually happened during Tasks 1-8 and Step 3:

- `### Pattern` - tree-keyed caching, detached re-exec with a PID lock, global `core.hooksPath` with passthrough, context-carried slog attributes.
- `### What surprised me` - concrete observations, with the pasted acceptance output.
- `### What I would do differently`
- `### What I still do not understand`

- [ ] **Step 5: Commit**

```bash
git add cmd/vouch NOTES.md
git commit -m "Name gitnexus_bin when gitnexus is missing; note the increment"
```
