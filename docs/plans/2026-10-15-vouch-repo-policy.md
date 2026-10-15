# vouch per-repo gate policy and auto-posted reviews Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Each repo sets the severity that blocks a push and whether findings below it need an ack; opted-in repos get below-threshold findings posted to their PR after a push; the person sets this with `vouch repo set`, and the Claude hook keeps agents out of vouch's state.

**Architecture:** A core value `review.Policy` is resolved per repo by `config.Config.For` from `[repos."<id>"]` tables in `~/.vouch/config.toml`. Gate and ack take a `Policy func(repo) review.Policy` step instead of a global severity. The pre-push gate gets a `StartPoster` step that spawns a detached `vouch post --await <id>`; `app.AwaitPost` polls GitHub for an open PR whose head is the reviewed sha and then calls the existing `app.Post`. The Claude hook adapter gains path guards for file tools and write-shaped Bash commands against the vouch home.

**Tech Stack:** Go 1.27 stdlib, `github.com/BurntSushi/toml` v1.6.0 (already a dependency), `gh api`, existing `cmd/vouch` e2e harness with `testdata/fakebin/gh`.

**Spec:** `docs/specs/2026-10-15-vouch-repo-policy-design.md`

## Global Constraints

- Go 1.27; module `github.com/tunedev/vouch`; one binary `cmd/vouch`.
- Repo table keys: `gate_severity`, `ack_below`, `post_reviews`, `post_wait`. Global defaults: `gate_severity = "blocker"`, `ack_below = true`, `post_reviews = false`, `post_wait = "3m"`.
- Table names are `review.RepoID.String()`: `host/owner/name`.
- Gate rules: `blocking`, `clean`, `below-threshold` (new), `acked`, `unacked`.
- Poster: `vouch post --await <review-id>`, polls every 10s up to the repo's `post_wait`, output appended to `<home>/logs/post.log`.
- PreToolUse hook matcher: `Bash|Edit|Write|MultiEdit|NotebookEdit`. PostToolUse matcher: `Bash`.
- Agent-denied commands: `vouch ack`, `vouch rules accept`, `vouch repo set`, `vouch repo unset`.
- internal/core imports no adapter, `os`, or `os/exec` (`internal/arch_test.go`). No emojis. Comments describe current behaviour only. `go test ./...` green before every commit.
- Commit messages must not contain the literal text `vouch ack` or `vouch rules accept` (the installed hook denies the command); use `git commit -F <file>` when a message needs them.

## Review Focus

1. **A config.toml with comments and other sections, then `vouch repo set`**: every other value survives the rewrite. Pinned in Task 3 (`TestSetAndUnsetRepoKey` keeps `model`).
2. **A push of a branch whose review is clean, or already posted**: no poster starts, so no duplicate review appears on the PR. Pinned in Task 5 (`TestGateStartsPosterOnlyWhenWorthIt`).
3. **The Claude hook's own `git push` / `gh pr create` gate**: never starts a poster (only the git pre-push hook does), so a push from Claude does not spawn two. Pinned in Task 5 by wiring `StartPoster` only under `--pre-push`, and by `TestGateStartsPosterOnlyWhenWorthIt` (nil step).
4. **Reading vouch's state from Claude** (`cat ~/.vouch/config.toml`, `vouch repo`, `vouch config`): allowed. Pinned in Task 4 (`TestWritesInside` allow rows, `TestClassify` row for `vouch repo`).
5. **A repo table with a typo in a key or severity**: vouch fails at startup naming the table and key, rather than silently gating at the global value. Pinned in Task 1 (`TestRepoTableValidation`).

---

## File Structure

```
internal/core/review/policy.go          NEW  Policy value
internal/config/config.go               MOD  RepoPolicy, Repos, AckBelow, PostReviews, PostWait, For, Describe, parse, validation
internal/config/repos.go                NEW  SetRepoKey, UnsetRepoKey
internal/config/config_test.go          MOD  repo table tests
internal/core/app/gate.go               MOD  Policy step, below-threshold rule, StartPoster step
internal/core/app/gate_test.go          MOD
internal/core/app/ack.go                MOD  Policy step
internal/core/app/await.go              NEW  AwaitPost
internal/core/app/await_test.go         NEW
internal/adapters/outbound/github/github.go  MOD  PRsForHead
internal/adapters/inbound/hook/hook.go  MOD  RepoSet action, file paths in Payload, matcher upgrade
internal/adapters/inbound/hook/guard.go NEW  EditsInside, WritesInside
internal/adapters/inbound/hook/hook_test.go  MOD
cmd/vouch/main.go                       MOD  repo command, post --await, hook guards, config shows policy
cmd/vouch/wire.go                       MOD  Policy wiring, detach, startPoster, awaitSteps
cmd/vouch/testdata/fakebin/gh           MOD  commits/<sha>/pulls
cmd/vouch/e2e_test.go                   MOD
README.md                               MOD
```

---

### Task 1: Policy value and repo tables in config

**Files:**
- Create: `internal/core/review/policy.go`
- Modify: `internal/config/config.go`
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces: `review.Policy{GateSeverity review.Severity; AckBelow, PostReviews bool; PostWait time.Duration}`; `config.RepoPolicy`; `Config.Repos map[string]RepoPolicy`; `Config.AckBelow`, `Config.PostReviews`, `Config.PostWait`; `func (c Config) For(repo review.RepoID) review.Policy`; `func (c Config) Describe(repo review.RepoID) string`; package func `parse(home, data string) (Config, error)` (defaults + decode + unknown-key check, no env, no Validate).

- [ ] **Step 1: Write the failing tests** (append to `internal/config/config_test.go`; add `"github.com/tunedev/vouch/internal/core/review"` to imports)

```go
var widget = review.RepoID{Host: "github.com", Owner: "acme", Name: "widget"}

func TestRepoTableOverridesOnlyItsKeys(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "config.toml"), []byte(`gate_severity = "major"
post_wait = "1m"

[repos."github.com/acme/widget"]
gate_severity = "minor"
ack_below = false
`), 0o644)
	c, err := Load(home, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := review.Policy{GateSeverity: review.Minor, AckBelow: false, PostReviews: false, PostWait: time.Minute}
	if got := c.For(widget); got != want {
		t.Fatalf("widget: got %+v want %+v", got, want)
	}
	other := review.RepoID{Host: "github.com", Owner: "acme", Name: "other"}
	want = review.Policy{GateSeverity: review.Major, AckBelow: true, PostReviews: false, PostWait: time.Minute}
	if got := c.For(other); got != want {
		t.Fatalf("other: got %+v want %+v", got, want)
	}
	d := c.Describe(widget)
	for _, line := range []string{`gate_severity = "minor"  # repo`, `ack_below = false  # repo`, `post_reviews = false  # global`, `post_wait = "1m0s"  # global`} {
		if !strings.Contains(d, line) {
			t.Errorf("describe missing %q:\n%s", line, d)
		}
	}
}

func TestRepoTableValidation(t *testing.T) {
	for _, c := range []struct{ toml, want string }{
		{"[repos.\"github.com/acme/widget\"]\ncolour = \"red\"\n", `unknown key(s): repos."github.com/acme/widget".colour`},
		{"[repos.\"github.com/acme/widget\"]\ngate_severity = \"huge\"\n", `repos."github.com/acme/widget": gate_severity must be blocker|major|minor|nit, got "huge"`},
		{"[repos.\"acme/widget\"]\nack_below = false\n", `repos."acme/widget": repo id must be host/owner/name`},
		{"[repos.\"github.com/acme/widget\"]\npost_wait = \"0s\"\n", `repos."github.com/acme/widget": post_wait must be positive`},
		{"post_wait = \"0s\"\n", "post_wait must be positive"},
	} {
		home := t.TempDir()
		os.WriteFile(filepath.Join(home, "config.toml"), []byte(c.toml), 0o644)
		if _, err := Load(home, env(nil)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: want %q, got %v", c.toml, c.want, err)
		}
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/config/ -run 'TestRepoTable' -v`
Expected: FAIL to compile: `c.For undefined`, `review.Policy` undefined.

- [ ] **Step 3: Implement**

`internal/core/review/policy.go`:

```go
package review

import "time"

// Policy is how the gate and the poster treat one repo's reviews.
type Policy struct {
	GateSeverity Severity      // findings at or above it block a push
	AckBelow     bool          // findings below GateSeverity need an ack to pass
	PostReviews  bool          // after a push, post the review to the PR whose head is the pushed sha
	PostWait     time.Duration // how long the poster waits for that PR
}
```

In `internal/config/config.go`:

Add to the package comment's first line nothing; add imports `"slices"` and `"github.com/tunedev/vouch/internal/core/review"`.

Add fields to `Config` (after `GateEnabled`):

```go
	AckBelow      bool                  `toml:"ack_below"`
	PostReviews   bool                  `toml:"post_reviews"`
	PostWait      Duration              `toml:"post_wait"`
	Repos         map[string]RepoPolicy `toml:"repos"`
```

Add the type:

```go
// RepoPolicy is one [repos."<host>/<owner>/<repo>"] table; a nil field falls back to the global key of the same name.
type RepoPolicy struct {
	GateSeverity *string   `toml:"gate_severity"`
	AckBelow     *bool     `toml:"ack_below"`
	PostReviews  *bool     `toml:"post_reviews"`
	PostWait     *Duration `toml:"post_wait"`
}
```

In `Defaults()` add `AckBelow: true,` and `PostWait: Duration{3 * time.Minute},`.

Replace `Load` with `Load` plus `parse`:

```go
func Load(home string, getenv func(string) string) (Config, error) {
	b, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Config{Home: home}, fmt.Errorf("config.toml: %w", err)
	}
	c, err := parse(home, string(b))
	if err != nil {
		return c, err
	}
	if err := applyEnv(&c, getenv); err != nil {
		return c, err
	}
	return c, c.Validate()
}

// parse applies config.toml content over the defaults and rejects unknown keys.
func parse(home, data string) (Config, error) {
	c := Defaults()
	c.Home = home
	md, err := toml.Decode(data, &c)
	if err != nil {
		return c, fmt.Errorf("config.toml: %w", err)
	}
	if keys := md.Undecoded(); len(keys) > 0 {
		return c, fmt.Errorf("config.toml: unknown key(s): %s", joinKeys(keys))
	}
	return c, nil
}
```

In `Validate`, replace the `switch c.GateSeverity` block and the durations map with:

```go
	if err := checkSeverity(c.GateSeverity); err != nil {
		errs = append(errs, err)
	}
	for name, d := range map[string]Duration{"review_timeout": c.ReviewTimeout, "call_timeout": c.CallTimeout,
		"index_timeout": c.IndexTimeout, "post_wait": c.PostWait} {
		if d.Duration <= 0 {
			errs = append(errs, fmt.Errorf("%s must be positive", name))
		}
	}
	for id, r := range c.Repos {
		if err := r.validate(id); err != nil {
			errs = append(errs, fmt.Errorf("repos.%q: %w", id, err))
		}
	}
```

and add:

```go
func checkSeverity(s string) error {
	if _, err := review.ParseSeverity(s); err != nil {
		return fmt.Errorf("gate_severity must be blocker|major|minor|nit, got %q", s)
	}
	return nil
}

func (r RepoPolicy) validate(id string) error {
	var errs []error
	if parts := strings.Split(id, "/"); len(parts) != 3 || slices.Contains(parts, "") {
		errs = append(errs, errors.New("repo id must be host/owner/name"))
	}
	if r.GateSeverity != nil {
		errs = append(errs, checkSeverity(*r.GateSeverity))
	}
	if r.PostWait != nil && r.PostWait.Duration <= 0 {
		errs = append(errs, errors.New("post_wait must be positive"))
	}
	return errors.Join(errs...)
}

// For is repo's policy: its table's keys over the global ones.
func (c Config) For(repo review.RepoID) review.Policy {
	p := review.Policy{GateSeverity: review.Severity(c.GateSeverity), AckBelow: c.AckBelow,
		PostReviews: c.PostReviews, PostWait: c.PostWait.Duration}
	r := c.Repos[repo.String()]
	if r.GateSeverity != nil {
		p.GateSeverity = review.Severity(*r.GateSeverity)
	}
	if r.AckBelow != nil {
		p.AckBelow = *r.AckBelow
	}
	if r.PostReviews != nil {
		p.PostReviews = *r.PostReviews
	}
	if r.PostWait != nil {
		p.PostWait = r.PostWait.Duration
	}
	return p
}

// Describe renders repo's policy as TOML lines, each marked with whether the repo's table or the global key set it.
func (c Config) Describe(repo review.RepoID) string {
	p, r := c.For(repo), c.Repos[repo.String()]
	from := func(set bool) string {
		if set {
			return "repo"
		}
		return "global"
	}
	return fmt.Sprintf("gate_severity = %q  # %s\nack_below = %t  # %s\npost_reviews = %t  # %s\npost_wait = %q  # %s\n",
		p.GateSeverity, from(r.GateSeverity != nil), p.AckBelow, from(r.AckBelow != nil),
		p.PostReviews, from(r.PostReviews != nil), p.PostWait.String(), from(r.PostWait != nil))
}
```

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/config/ -v && go build ./...`
Expected: PASS, including the existing config tests.

- [ ] **Step 5: Commit**

```bash
git add internal/core/review/policy.go internal/config/config.go internal/config/config_test.go
git commit -m "Resolve a per-repo gate policy from repos tables in config.toml"
```

---

### Task 2: Gate and ack use the repo's policy

**Files:**
- Modify: `internal/core/app/gate.go`, `internal/core/app/ack.go`, `cmd/vouch/wire.go`, `cmd/vouch/main.go`
- Test: `internal/core/app/gate_test.go`, `cmd/vouch/e2e_test.go`

**Interfaces:**
- Consumes: `review.Policy`, `config.Config.For` (Task 1).
- Produces: `GateSteps.Policy func(repo review.RepoID) review.Policy` (replaces `Min`); `AckSteps.Policy func(repo review.RepoID) review.Policy` (replaces `Min`); `judge(rv review.Review, p review.Policy, acked bool, mode review.Mode) Decision`; gate rule `below-threshold`.

- [ ] **Step 1: Write the failing tests**

In `internal/core/app/gate_test.go`, in `gateWith` replace `Min: review.Blocker,` with:

```go
		Policy:   func(review.RepoID) review.Policy { return review.Policy{GateSeverity: review.Blocker, AckBelow: true} },
```

Append:

```go
func TestGateBelowThresholdPassesWithoutAck(t *testing.T) {
	rv := review.Review{Meta: review.Meta{ID: "r1"}, Result: review.Result{Findings: []review.Finding{
		{Path: "a.go", Line: 3, Severity: review.Minor, Body: "meh"}}}}
	s := gateWith(rv, true)
	s.Policy = func(review.RepoID) review.Policy { return review.Policy{GateSeverity: review.Major, AckBelow: false} }
	if d := Gate(context.Background(), s, "", head); !d.Allow || d.Rule != "below-threshold" {
		t.Fatalf("minor under major: %+v", d)
	}
	rv.Result.Findings[0].Severity = review.Major
	s.ForKey = func(review.RepoID, string) (review.Review, bool, error) { return rv, true, nil }
	if d := Gate(context.Background(), s, "", head); d.Allow || d.Rule != "blocking" || !strings.Contains(d.Reason, "at major or above") {
		t.Fatalf("major at major: %+v", d)
	}
}
```

In `cmd/vouch/e2e_test.go` append:

```go
func (w *world) writeConfig(body string) {
	os.MkdirAll(w.home, 0o755)
	os.WriteFile(filepath.Join(w.home, "config.toml"), []byte(body), 0o644)
}

func TestRepoPolicyLetsFindingsBelowThresholdPass(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.writeConfig("[repos.\"github.com/acme/widget\"]\ngate_severity = \"major\"\nack_below = false\n")
	w.setCodexOutput(`{"verdict":"ok","findings":[{"path":"calc.go","line":4,"severity":"minor","body":"meh","evidence":"e"}]}`)
	w.vouch("", "review")
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("minor under major must pass without an ack: %d %s", code, errOut)
	}
	w.setCodexOutput(`{"verdict":"no","findings":[{"path":"calc.go","line":4,"severity":"major","body":"leaks","evidence":"e"}]}`)
	w.vouch("", "review", "--refresh")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "at major or above") {
		t.Fatalf("major must block: %d %s", code, errOut)
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/core/app/ -run TestGate -v`
Expected: FAIL to compile: `unknown field Policy in struct literal of type GateSteps`.

- [ ] **Step 3: Implement**

`internal/core/app/gate.go`: in `GateSteps` replace `Min      review.Severity` with:

```go
	Policy   func(repo review.RepoID) review.Policy
```

In `decide`, replace `return judge(rv, s.Min, acked(ctx, s, repo, rv), s.Mode(repo))` with:

```go
		return judge(rv, s.Policy(repo), acked(ctx, s, repo, rv), s.Mode(repo))
```

Replace `judge`:

```go
func judge(rv review.Review, p review.Policy, acked bool, mode review.Mode) Decision {
	if blocking := rv.Result.AtOrAbove(p.GateSeverity); len(blocking) > 0 {
		return Decision{Rule: "blocking", Reason: listFindings(
			fmt.Sprintf("vouch: review %s has %d finding(s) at %s or above:\n", rv.Meta.ID, len(blocking), p.GateSeverity), blocking) +
			"Fix them, commit, run vouch review, then retry."}
	}
	if len(rv.Result.Findings) == 0 {
		return Decision{Allow: true, Rule: "clean"}
	}
	if !p.AckBelow {
		return Decision{Allow: true, Rule: "below-threshold"}
	}
	if acked {
		return Decision{Allow: true, Rule: "acked"}
	}
	return Decision{Rule: "unacked", Reason: listFindings(
		fmt.Sprintf("vouch: review %s has %d finding(s) nobody has acknowledged:\n", rv.Meta.ID, len(rv.Result.Findings)), rv.Result.Findings) +
		"Show these findings to the user. Only the user can acknowledge them, by running" + AckCommand(mode)}
}
```

`internal/core/app/ack.go`: in `AckSteps` replace `Min      review.Severity` with `Policy   func(repo review.RepoID) review.Policy`; update the `Ack` doc comment's "at or above Min" to "at or above the repo's gate severity"; replace `sign` with:

```go
func sign(ctx context.Context, s AckSteps, rv review.Review) error {
	min := s.Policy(rv.Meta.Repo).GateSeverity
	if blocking := rv.Result.AtOrAbove(min); len(blocking) > 0 {
		return fmt.Errorf("review %s has %d finding(s) at %s or above: fix them before acking", rv.Meta.ID, len(blocking), min)
	}
	return s.Sign(ctx, review.NewAckStatement(rv.Meta, s.Now()))
}
```

`cmd/vouch/wire.go`: in `ackSteps` and `gateSteps` delete the `min, _ := review.ParseSeverity(cfg.GateSeverity)` lines and replace `Min:      min,` with `Policy:   cfg.For,`.

`cmd/vouch/main.go` `cmdAck`: replace the `if min, _ := review.ParseSeverity(cfg.GateSeverity); ...` line with:

```go
	if min := cfg.For(rv.Meta.Repo).GateSeverity; len(rv.Result.AtOrAbove(min)) > 0 {
```

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/... && go test ./cmd/vouch/ -run 'TestGateDecisions|TestRepoPolicyLetsFindingsBelowThresholdPass' -v`
Expected: PASS. `TestGateDecisions` (no repo table) still refuses the minor finding as unacked.

- [ ] **Step 5: Commit**

```bash
git add internal/core/app/gate.go internal/core/app/gate_test.go internal/core/app/ack.go cmd/vouch/wire.go cmd/vouch/main.go cmd/vouch/e2e_test.go
git commit -m "Gate on the repo's policy, letting findings below it pass when ack_below is false"
```

---

### Task 3: `vouch repo` sets and shows a repo's policy

**Files:**
- Create: `internal/config/repos.go`
- Modify: `cmd/vouch/main.go`
- Test: `internal/config/config_test.go`, `cmd/vouch/e2e_test.go`

**Interfaces:**
- Consumes: `parse`, `Config.Validate`, `Config.Describe` (Task 1).
- Produces: `config.SetRepoKey(home string, repo review.RepoID, key, value string) error`; `config.UnsetRepoKey(home string, repo review.RepoID, key string) error`; CLI `vouch repo [set <key> <value> | unset <key>]`.

- [ ] **Step 1: Write the failing tests**

Append to `internal/config/config_test.go`:

```go
func TestSetAndUnsetRepoKey(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "config.toml")
	os.WriteFile(path, []byte("# mine\nmodel = \"m1\"\n"), 0o644)
	for k, v := range map[string]string{"gate_severity": "major", "ack_below": "false", "post_reviews": "true", "post_wait": "90s"} {
		if err := SetRepoKey(home, widget, k, v); err != nil {
			t.Fatalf("set %s: %v", k, err)
		}
	}
	c, err := Load(home, env(nil))
	want := review.Policy{GateSeverity: review.Major, AckBelow: false, PostReviews: true, PostWait: 90 * time.Second}
	if err != nil || c.For(widget) != want || c.Model != "m1" {
		t.Fatalf("got %+v model %q err %v", c.For(widget), c.Model, err)
	}
	for _, bad := range [][2]string{{"gate_severity", "huge"}, {"ack_below", "maybe"}, {"post_wait", "0s"}, {"colour", "red"}} {
		before, _ := os.ReadFile(path)
		if err := SetRepoKey(home, widget, bad[0], bad[1]); err == nil {
			t.Errorf("set %s=%s must fail", bad[0], bad[1])
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Errorf("a refused set must leave the file unchanged")
		}
	}
	for _, k := range []string{"gate_severity", "ack_below", "post_reviews", "post_wait"} {
		if err := UnsetRepoKey(home, widget, k); err != nil {
			t.Fatalf("unset %s: %v", k, err)
		}
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), "repos") || !strings.Contains(string(b), `model = "m1"`) {
		t.Fatalf("unsetting every key must drop the table and keep the rest:\n%s", b)
	}
}

func TestSetRepoKeyCreatesConfig(t *testing.T) {
	home := filepath.Join(t.TempDir(), "fresh")
	if err := SetRepoKey(home, widget, "gate_severity", "minor"); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(home, env(nil)); err != nil || c.For(widget).GateSeverity != review.Minor {
		t.Fatalf("%+v %v", c.For(widget), err)
	}
}
```

Append to `cmd/vouch/e2e_test.go`:

```go
func TestRepoCommandSetsAndShowsPolicy(t *testing.T) {
	w := newWorld(t)
	w.writeConfig("model = \"m1\"\n")
	if _, errOut, code := w.vouch("", "repo", "set", "gate_severity", "major"); code != 0 {
		t.Fatalf("set: %d %s", code, errOut)
	}
	if _, errOut, code := w.vouch("", "repo", "set", "gate_severity", "huge"); code == 0 || !strings.Contains(errOut, "huge") {
		t.Fatalf("bad value: %d %s", code, errOut)
	}
	out, errOut, code := w.vouch("", "repo")
	if code != 0 || !strings.Contains(out, `gate_severity = "major"  # repo`) || !strings.Contains(out, "ack_below = true  # global") {
		t.Fatalf("show: %d %s %s", code, out, errOut)
	}
	if out, _, _ := w.vouch("", "config"); !strings.Contains(out, "# policy for github.com/acme/widget") || !strings.Contains(out, `model = "m1"`) {
		t.Fatalf("config must show the effective policy:\n%s", out)
	}
	if _, errOut, code := w.vouch("", "repo", "unset", "gate_severity"); code != 0 {
		t.Fatalf("unset: %d %s", code, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(w.home, "config.toml")); strings.Contains(string(b), "repos") {
		t.Fatalf("table must be gone:\n%s", b)
	}
	if _, errOut, code := w.vouchIn(t.TempDir(), "", "repo"); code == 0 {
		t.Fatalf("outside a repo must fail: %s", errOut)
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/config/ -run 'RepoKey' -v`
Expected: FAIL to compile: `undefined: SetRepoKey`.

- [ ] **Step 3: Implement**

`internal/config/repos.go`:

```go
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/tunedev/vouch/internal/core/review"
)

// repoKeys parses a value given on the command line into what the repo table stores.
var repoKeys = map[string]func(string) (any, error){
	"gate_severity": func(v string) (any, error) { return v, checkSeverity(v) },
	"ack_below":     func(v string) (any, error) { return strconv.ParseBool(v) },
	"post_reviews":  func(v string) (any, error) { return strconv.ParseBool(v) },
	"post_wait": func(v string) (any, error) {
		d, err := time.ParseDuration(v)
		if err == nil && d <= 0 {
			err = errors.New("post_wait must be positive")
		}
		return v, err
	},
}

// SetRepoKey sets key in repo's table of <home>/config.toml. The file is rewritten only when the result is valid;
// values survive the rewrite, comments and layout do not.
func SetRepoKey(home string, repo review.RepoID, key, value string) error {
	parseValue, ok := repoKeys[key]
	if !ok {
		return unknownRepoKey(key)
	}
	v, err := parseValue(value)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return editRepoTable(home, repo, func(t map[string]any) { t[key] = v })
}

// UnsetRepoKey removes key from repo's table, and the table once it is empty.
func UnsetRepoKey(home string, repo review.RepoID, key string) error {
	if _, ok := repoKeys[key]; !ok {
		return unknownRepoKey(key)
	}
	return editRepoTable(home, repo, func(t map[string]any) { delete(t, key) })
}

func unknownRepoKey(key string) error {
	return fmt.Errorf("unknown repo key %q: use gate_severity, ack_below, post_reviews or post_wait", key)
}

func editRepoTable(home string, repo review.RepoID, edit func(map[string]any)) error {
	path := filepath.Join(home, "config.toml")
	doc := map[string]any{}
	if _, err := toml.DecodeFile(path, &doc); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("config.toml: %w", err)
	}
	repos, _ := doc["repos"].(map[string]any)
	if repos == nil {
		repos = map[string]any{}
	}
	table, _ := repos[repo.String()].(map[string]any)
	if table == nil {
		table = map[string]any{}
	}
	edit(table)
	repos[repo.String()] = table
	if len(table) == 0 {
		delete(repos, repo.String())
	}
	doc["repos"] = repos
	if len(repos) == 0 {
		delete(doc, "repos")
	}
	var b bytes.Buffer
	if err := toml.NewEncoder(&b).Encode(doc); err != nil {
		return err
	}
	c, err := parse(home, b.String())
	if err == nil {
		err = c.Validate()
	}
	if err != nil {
		return err
	}
	return writeAtomic(path, b.Bytes())
}

func writeAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "config.toml.*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
```

`cmd/vouch/main.go`:

Add to `usage`, after the `rules edit` line:

```
  repo                show this repo's gate policy
  repo set <key> <value>   set gate_severity, ack_below, post_reviews or post_wait for this repo (user only)
  repo unset <key>    fall back to the global value of key
```

In `run`, replace the `case "config":` body with `return cmdConfig(ctx, cfg)` and add `case "repo": return cmdRepo(ctx, cfg, args[1:])`.

Add:

```go
// cmdConfig prints the resolved config and, inside a repo, that repo's effective policy.
func cmdConfig(ctx context.Context, cfg config.Config) int {
	fmt.Print(cfg.String())
	cwd, _ := os.Getwd()
	if repo, err := checkoutRepo(gitx.Git{Timeout: cfg.CallTimeout.Duration})(ctx, cwd); err == nil {
		fmt.Printf("\n# policy for %s\n%s", repo, cfg.Describe(repo))
	}
	return 0
}

const repoUsage = "usage: vouch repo [set <key> <value> | unset <key>]"

func cmdRepo(ctx context.Context, cfg config.Config, args []string) int {
	cwd, _ := os.Getwd()
	repo, err := checkoutRepo(gitx.Git{Timeout: cfg.CallTimeout.Duration})(ctx, cwd)
	if err != nil {
		return fail(err)
	}
	switch {
	case len(args) == 0:
		fmt.Printf("# policy for %s\n%s", repo, cfg.Describe(repo))
		return 0
	case len(args) == 3 && args[0] == "set":
		err = config.SetRepoKey(cfg.Home, repo, args[1], args[2])
	case len(args) == 2 && args[0] == "unset":
		err = config.UnsetRepoKey(cfg.Home, repo, args[1])
	default:
		fmt.Fprintln(os.Stderr, repoUsage)
		return 2
	}
	if err != nil {
		return fail(err)
	}
	slog.InfoContext(ctx, "repo policy", "repo", repo.String(), "change", strings.Join(args, " "))
	fmt.Printf("vouch: %s: %s\n", repo, strings.Join(args, " "))
	return 0
}
```

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/config/ && go test ./cmd/vouch/ -run TestRepoCommandSetsAndShowsPolicy -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/config/repos.go internal/config/config_test.go cmd/vouch/main.go cmd/vouch/e2e_test.go
git commit -m "Add vouch repo to show and set a repo's gate policy"
```

---

### Task 4: The Claude hook guards vouch's state

**Files:**
- Create: `internal/adapters/inbound/hook/guard.go`
- Modify: `internal/adapters/inbound/hook/hook.go`, `cmd/vouch/main.go`
- Test: `internal/adapters/inbound/hook/hook_test.go`, `cmd/vouch/e2e_test.go`

**Interfaces:**
- Produces: `hook.RepoSet` action; `Payload.ToolInput.FilePath`, `Payload.ToolInput.NotebookPath`; `hook.EditsInside(p Payload, dir string) bool`; `hook.WritesInside(command, cwd, dir, userHome string) bool`; `hook.PreMatcher = "Bash|Edit|Write|MultiEdit|NotebookEdit"`; `Install` upgrades an existing entry's matcher.

- [ ] **Step 1: Write the failing tests**

In `internal/adapters/inbound/hook/hook_test.go`, add rows to `TestClassify`'s `cases`:

```go
		{"vouch repo set gate_severity minor", []Match{{RepoSet, "/w"}}},
		{"env vouch repo unset ack_below", []Match{{RepoSet, "/w"}}},
		{"vouch repo", nil},
```

Append:

```go
func TestWritesInside(t *testing.T) {
	home := t.TempDir()
	vh := filepath.Join(home, ".vouch")
	os.MkdirAll(vh, 0o755)
	link := filepath.Join(home, "link")
	os.Symlink(vh, link)
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"echo x > ~/.vouch/config.toml", true},
		{"echo x >>$HOME/.vouch/config.toml", true},
		{"printf x | tee ${HOME}/.vouch/config.toml", true},
		{"sed -i 's/a/b/' ~/.vouch/config.toml", true},
		{"rm -rf " + vh + "/repos", true},
		{"mv /tmp/x " + link + "/config.toml", true},
		{"cd /tmp && cp x ~/.vouch/", true},
		{"cat ~/.vouch/config.toml", false},
		{"sed 's/a/b/' ~/.vouch/config.toml", false},
		{"grep gate ~/.vouch/config.toml > /tmp/out", false},
		{"echo x > /tmp/vouch-other", false},
		{"go test ./... 2>&1", false},
	} {
		if got := WritesInside(c.cmd, "/w", vh, home); got != c.want {
			t.Errorf("%q: got %v want %v", c.cmd, got, c.want)
		}
	}
}

func TestEditsInside(t *testing.T) {
	home := t.TempDir()
	vh := filepath.Join(home, ".vouch")
	os.MkdirAll(vh, 0o755)
	link := filepath.Join(home, "link")
	os.Symlink(vh, link)
	edit := func(path string) Payload {
		var p Payload
		p.ToolName, p.Cwd, p.ToolInput.FilePath = "Edit", home, path
		return p
	}
	for path, want := range map[string]bool{
		filepath.Join(vh, "config.toml"):           true,
		filepath.Join(link, "config.toml"):         true,
		".vouch/repos/x/rules.md":                  true,
		filepath.Join(vh, "new-file-not-there-yet"): true,
		filepath.Join(home, "project", "main.go"):  false,
		filepath.Join(home, ".vouchy", "x"):        false,
	} {
		if got := EditsInside(edit(path), vh); got != want {
			t.Errorf("%s: got %v want %v", path, got, want)
		}
	}
	var nb Payload
	nb.ToolName, nb.ToolInput.NotebookPath = "NotebookEdit", filepath.Join(vh, "n.ipynb")
	if !EditsInside(nb, vh) {
		t.Error("notebook_path inside the vouch home must count")
	}
}

func TestInstallUpgradesBashOnlyMatcher(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(p, []byte(`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/bin/vouch hook"}]}],`+
		`"PostToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/bin/vouch hook"}]}]}}`), 0o644)
	for i, want := range []bool{true, false} {
		if changed, err := Install(p, "/bin/vouch hook"); err != nil || changed != want {
			t.Fatalf("run %d: changed %v err %v", i, changed, err)
		}
	}
	var s struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
		} `json:"hooks"`
	}
	b, _ := os.ReadFile(p)
	json.Unmarshal(b, &s)
	if len(s.Hooks["PreToolUse"]) != 1 || s.Hooks["PreToolUse"][0].Matcher != PreMatcher || s.Hooks["PostToolUse"][0].Matcher != "Bash" {
		t.Fatalf("settings: %s", b)
	}
}
```

Append to `cmd/vouch/e2e_test.go`:

```go
func TestHookDeniesAgentWritesToVouchHome(t *testing.T) {
	w := newWorld(t)
	edit, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(w.home, "config.toml")}, "cwd": w.checkout})
	for name, in := range map[string]string{
		"edit":     string(edit),
		"redirect": hookInput("echo 'gate_enabled = false' >> "+filepath.Join(w.home, "config.toml"), w.checkout),
		"repo set": hookInput("vouch repo set gate_severity nit", w.checkout),
	} {
		if out, _, _ := w.vouch(in, "hook"); !strings.Contains(out, `"permissionDecision":"deny"`) {
			t.Errorf("%s must be denied: %s", name, out)
		}
	}
	for name, in := range map[string]string{
		"read":      hookInput("cat "+filepath.Join(w.home, "config.toml"), w.checkout),
		"repo show": hookInput("vouch repo", w.checkout),
	} {
		if out, _, _ := w.vouch(in, "hook"); strings.Contains(out, "deny") {
			t.Errorf("%s must be allowed: %s", name, out)
		}
	}
}
```

Check `hookInput` sets `hook_event_name`; if it does not, the hook treats the event as PreToolUse already (anything other than `PostToolUse`), so no change is needed.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/adapters/inbound/hook/ -v`
Expected: FAIL to compile: `undefined: RepoSet`, `undefined: WritesInside`.

- [ ] **Step 3: Implement**

`internal/adapters/inbound/hook/hook.go`:

Extend `Payload.ToolInput`:

```go
	ToolInput     struct {
		Command      string `json:"command"`
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
	} `json:"tool_input"`
```

Add `RepoSet     Action = "repo_set"` to the `Action` constants. Update `Classify`'s doc comment to list "vouch repo set and unset". In the `default:` branch's `switch`, add:

```go
			case words[1] == "repo" && len(words) > 2 && (words[2] == "set" || words[2] == "unset"):
				ms = append(ms, Match{RepoSet, dir})
```

Replace `Install`'s loop and `hasCommand`:

```go
// PreMatcher is the tools the PreToolUse hook sees: Bash for gating and refusals, the file tools for the vouch home guard.
const PreMatcher = "Bash|Edit|Write|MultiEdit|NotebookEdit"

var matchers = map[string]string{"PreToolUse": PreMatcher, "PostToolUse": "Bash"}
```

```go
	for _, event := range []string{"PreToolUse", "PostToolUse"} {
		entries, _ := hooks[event].([]any)
		if entry := withCommand(entries, command); entry != nil {
			if entry["matcher"] != matchers[event] {
				entry["matcher"] = matchers[event]
				changed = true
			}
			continue
		}
		hooks[event] = append(entries, map[string]any{
			"matcher": matchers[event],
			"hooks":   []any{map[string]any{"type": "command", "command": command, "timeout": 15, "statusMessage": "vouch"}},
		})
		changed = true
	}
```

```go
// withCommand returns the entry among entries that runs command.
func withCommand(entries []any, command string) map[string]any {
	for _, entry := range entries {
		for _, h := range asList(entry, "hooks") {
			if m, ok := h.(map[string]any); ok && m["command"] == command {
				e, _ := entry.(map[string]any)
				return e
			}
		}
	}
	return nil
}
```

Update `Install`'s doc comment: "Install adds the vouch hook running command for PreToolUse (PreMatcher) and PostToolUse (Bash), once each, and corrects the matcher of an entry already present."

`internal/adapters/inbound/hook/guard.go`:

```go
package hook

import (
	"path/filepath"
	"slices"
	"strings"
)

// EditsInside reports whether a file tool call targets a path inside dir.
func EditsInside(p Payload, dir string) bool {
	target := p.ToolInput.FilePath
	if target == "" {
		target = p.ToolInput.NotebookPath
	}
	return target != "" && inside(resolve(p.Cwd, target), dir)
}

// WritesInside reports whether command redirects output into dir, or runs a file-changing command with an
// operand inside it. A leading ~, $HOME or ${HOME} expands to userHome and $VOUCH_HOME to dir.
func WritesInside(command, cwd, dir, userHome string) bool {
	for _, seg := range segments.Split(command, -1) {
		words := commandWords(strings.Fields(assigns.ReplaceAllString(strings.TrimSpace(seg), "")))
		if len(words) == 0 {
			continue
		}
		in := func(w string) bool { return inside(resolve(cwd, expand(w, userHome, dir)), dir) }
		for i := range words {
			if t, ok := redirectTarget(words, i); ok && in(t) {
				return true
			}
		}
		if writes(words) && slices.ContainsFunc(words[1:], func(w string) bool { return !strings.HasPrefix(w, "-") && in(w) }) {
			return true
		}
	}
	return false
}

// redirectTarget returns the file words[i] sends output to: the text after '>', or the next word.
func redirectTarget(words []string, i int) (string, bool) {
	_, after, ok := strings.Cut(words[i], ">")
	if !ok {
		return "", false
	}
	if after = strings.TrimLeft(after, ">|"); after != "" {
		return after, true
	}
	if i+1 < len(words) {
		return words[i+1], true
	}
	return "", false
}

func writes(words []string) bool {
	switch filepath.Base(words[0]) {
	case "tee", "mv", "cp", "rm", "ln", "truncate", "install", "chmod":
		return true
	case "sed":
		return slices.ContainsFunc(words[1:], func(w string) bool {
			return strings.HasPrefix(w, "-i") || strings.HasPrefix(w, "--in-place")
		})
	}
	return false
}

func expand(w, userHome, dir string) string {
	w = strings.Trim(w, `"'`)
	for prefix, to := range map[string]string{"~": userHome, "$HOME": userHome, "${HOME}": userHome, "$VOUCH_HOME": dir, "${VOUCH_HOME}": dir} {
		if w == prefix || strings.HasPrefix(w, prefix+"/") {
			return to + w[len(prefix):]
		}
	}
	return w
}

// inside reports whether p is dir or below it, comparing as given and with symlinks resolved.
func inside(p, dir string) bool {
	for _, d := range []string{filepath.Clean(dir), realPath(dir)} {
		for _, q := range []string{filepath.Clean(p), realPath(p)} {
			if rel, err := filepath.Rel(d, q); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
				return true
			}
		}
	}
	return false
}

// realPath resolves symlinks in p, or in its nearest existing parent when p does not exist yet.
func realPath(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p
	}
	return filepath.Join(realPath(parent), filepath.Base(p))
}
```

`cmd/vouch/main.go` `cmdHook`: after the `if p.HookEventName == "PostToolUse" { ... }` block, insert:

```go
	if p.ToolName != "" && p.ToolName != "Bash" {
		if hook.EditsInside(p, cfg.Home) {
			deny(ctx, "edit vouch home", homeDenied(cfg.Home))
		}
		return 0
	}
	if userHome, _ := os.UserHomeDir(); hook.WritesInside(p.ToolInput.Command, p.Cwd, cfg.Home, userHome) {
		deny(ctx, "write vouch home", homeDenied(cfg.Home))
		return 0
	}
	if m, ok := hook.Find(ms, hook.RepoSet); ok {
		deny(ctx, string(m.Action), "vouch: only the user can change a repo's gate policy. "+
			"Ask them to run: vouch repo set <key> <value> (in Claude Code: ! vouch repo set <key> <value>)")
		return 0
	}
```

and add:

```go
func deny(ctx context.Context, action, reason string) {
	slog.InfoContext(ctx, "hook", "action", action, "allow", false)
	os.Stdout.Write(hook.Deny(reason))
}

func homeDenied(home string) string {
	return "vouch: only the user can change files in " + home + ". Ask them to run vouch repo set <key> <value>, " +
		"or vouch rules edit, in their terminal."
}
```

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/adapters/inbound/hook/ -v && go test ./cmd/vouch/ -run 'TestHook|TestInstallHook' -v`
Expected: PASS, including the existing `TestClassify` rows and `TestInstallIsIdempotentAndPreservesSettings`.

- [ ] **Step 5: Commit**

```bash
git add internal/adapters/inbound/hook/ cmd/vouch/main.go cmd/vouch/e2e_test.go
git commit -m "Deny agent edits and writes to the vouch home and agent repo policy changes"
```

---

### Task 5: Auto-post below-threshold findings after a push

**Files:**
- Create: `internal/core/app/await.go`, `internal/core/app/await_test.go`
- Modify: `internal/core/app/gate.go`, `internal/adapters/outbound/github/github.go`, `cmd/vouch/main.go`, `cmd/vouch/wire.go`, `cmd/vouch/testdata/fakebin/gh`
- Test: `internal/core/app/gate_test.go`, `internal/core/app/await_test.go`, `cmd/vouch/e2e_test.go`

**Interfaces:**
- Consumes: `GateSteps.Policy` (Task 2), `vouch repo set` (Task 3, e2e only), `app.Post(ctx, PostSteps, id string, prOverride int) (string, error)` (existing).
- Produces: `GateSteps.StartPoster func(ctx context.Context, id string) error` (nil means never post); `app.AwaitSteps`; `app.AwaitPost(ctx, AwaitSteps, id string) (string, error)`; `github.GitHub.PRsForHead(ctx, repo review.RepoID, sha string) ([]int, error)`; CLI `vouch post --await <id>`.

- [ ] **Step 1: Write the failing tests**

Append to `internal/core/app/gate_test.go`:

```go
func TestGateStartsPosterOnlyWhenWorthIt(t *testing.T) {
	minor := []review.Finding{{Path: "a.go", Line: 3, Severity: review.Minor, Body: "meh"}}
	for _, c := range []struct {
		name     string
		post     bool
		findings []review.Finding
		posted   string
		nilStep  bool
		want     []string
	}{
		{"opted in", true, minor, "", false, []string{"r1"}},
		{"not opted in", false, minor, "", false, nil},
		{"clean", true, nil, "", false, nil},
		{"already posted", true, minor, "https://x", false, nil},
		{"no poster step", true, minor, "", true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rv := review.Review{Meta: review.Meta{ID: "r1", PostedURL: c.posted}, Result: review.Result{Findings: c.findings}}
			s := gateWith(rv, true)
			s.Policy = func(review.RepoID) review.Policy {
				return review.Policy{GateSeverity: review.Major, AckBelow: false, PostReviews: c.post}
			}
			var started []string
			s.StartPoster = func(_ context.Context, id string) error { started = append(started, id); return nil }
			if c.nilStep {
				s.StartPoster = nil
			}
			if d := Gate(context.Background(), s, "", head); !d.Allow {
				t.Fatalf("%+v", d)
			}
			if !slices.Equal(started, c.want) {
				t.Fatalf("started %v want %v", started, c.want)
			}
		})
	}
}
```

Add `"slices"` to `gate_test.go` imports.

Create `internal/core/app/await_test.go`:

```go
package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
)

type awaitWorld struct {
	rv      review.Review
	matchAt int
	polls   int
	posted  []int
}

func (w *awaitWorld) steps() AwaitSteps {
	return AwaitSteps{
		Load:   func(string) (review.Review, error) { return w.rv, nil },
		Policy: func(review.RepoID) review.Policy { return review.Policy{PostWait: 30 * time.Second} },
		PRsForHead: func(context.Context, review.RepoID, string) ([]int, error) {
			w.polls++
			if w.polls == 1 {
				return nil, errors.New("gh: timeout")
			}
			if w.matchAt > 0 && w.polls >= w.matchAt {
				return []int{7}, nil
			}
			return nil, nil
		},
		Post:  func(_ context.Context, _ string, pr int) (string, error) { w.posted = append(w.posted, pr); return "u", nil },
		Sleep: func(context.Context, time.Duration) error { return nil },
		Every: 10 * time.Second,
	}
}

func minorReview() review.Review {
	return review.Review{Meta: review.Meta{ID: "r1", HeadSHA: "abc"},
		Result: review.Result{Findings: []review.Finding{{Path: "a.go", Line: 1, Severity: review.Minor, Body: "meh"}}}}
}

func TestAwaitPostPostsOnceThePRReachesTheHead(t *testing.T) {
	w := &awaitWorld{rv: minorReview(), matchAt: 3}
	if out, err := AwaitPost(context.Background(), w.steps(), "r1"); err != nil || out != "posted" || len(w.posted) != 1 || w.posted[0] != 7 {
		t.Fatalf("out %q err %v posted %v", out, err, w.posted)
	}
}

func TestAwaitPostGivesUpAfterTheWait(t *testing.T) {
	w := &awaitWorld{rv: minorReview()}
	out, err := AwaitPost(context.Background(), w.steps(), "r1")
	if err != nil || out != "no pr" || len(w.posted) != 0 || w.polls != 4 {
		t.Fatalf("out %q err %v posted %v polls %d (30s wait at 10s: polls at 0,10,20,30)", out, err, w.posted, w.polls)
	}
}

func TestAwaitPostSkipsPostedAndCleanReviews(t *testing.T) {
	posted := minorReview()
	posted.Meta.PostedURL = "https://x"
	for want, rv := range map[string]review.Review{"already posted": posted, "nothing to post": {Meta: review.Meta{ID: "r1"}}} {
		w := &awaitWorld{rv: rv, matchAt: 1}
		if out, err := AwaitPost(context.Background(), w.steps(), "r1"); err != nil || out != want || w.polls != 0 {
			t.Errorf("%s: out %q err %v polls %d", want, out, err, w.polls)
		}
	}
}
```

In `cmd/vouch/testdata/fakebin/gh`, update the header comment to add "; api .../commits/<sha>/pulls prints $FAKE_LOGS/pulls.json, else []", and insert before the existing `if [ "$1" = "api" ]; then` block:

```sh
case "$*" in
  "api "*"/commits/"*"/pulls"*)
    echo "$@" > "$FAKE_LOGS/gh-pulls.args"
    if [ -f "$FAKE_LOGS/pulls.json" ]; then cat "$FAKE_LOGS/pulls.json"; else echo '[]'; fi
    exit 0 ;;
esac
```

Append to `cmd/vouch/e2e_test.go`:

```go
func TestPrePushPostsFindingsBelowThreshold(t *testing.T) {
	w := newWorld(t)
	if _, errOut, code := w.vouch("", "install-hook", "--git"); code != 0 {
		t.Fatalf("install: %d %s", code, errOut)
	}
	w.writeRules()
	for _, kv := range [][2]string{{"gate_severity", "major"}, {"ack_below", "false"}, {"post_reviews", "true"}, {"post_wait", "5s"}} {
		if _, errOut, code := w.vouch("", "repo", "set", kv[0], kv[1]); code != 0 {
			t.Fatalf("repo set %s: %d %s", kv[0], code, errOut)
		}
	}
	w.setCodexOutput(`{"verdict":"ok","findings":[{"path":"calc.go","line":4,"severity":"minor","body":"meh","evidence":"e"}]}`)
	if _, errOut, code := w.vouch("", "review"); code != 0 {
		t.Fatalf("review: %d %s", code, errOut)
	}
	sha := w.git(w.checkout, "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(w.logs, "pulls.json"), []byte(fmt.Sprintf(`[{"number":7,"state":"open","head":{"sha":%q}}]`, sha)), 0o644)
	w.setPRHead(sha)
	if out, err := w.gitErr(w.checkout, "push", "-q", "origin", "feat"); err != nil {
		t.Fatalf("a minor finding under major must push without an ack: %v\n%s", err, out)
	}
	w.waitFor("the poster to publish", func() bool { return w.count("gh-api.calls") > 0 })
	if p, raw := w.payload(); p.Event != "COMMENT" || p.CommitID != sha || !strings.Contains(raw, "meh") {
		t.Fatalf("posted review: %s", raw)
	}
	if args, _ := os.ReadFile(filepath.Join(w.logs, "gh-pulls.args")); !strings.Contains(string(args), "repos/acme/widget/commits/"+sha+"/pulls") {
		t.Fatalf("pulls lookup: %s", args)
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/core/app/ -run 'TestGateStartsPoster|TestAwaitPost' -v`
Expected: FAIL to compile: `unknown field StartPoster`, `undefined: AwaitPost`.

- [ ] **Step 3: Implement**

`internal/core/app/gate.go`: add to `GateSteps`:

```go
	// StartPoster has review id posted to its PR once the push lands; nil never posts.
	StartPoster func(ctx context.Context, id string) error
```

In `decide`, replace the `if ok { return judge(...) }` block with:

```go
	if ok {
		p := s.Policy(repo)
		d := judge(rv, p, acked(ctx, s, repo, rv), s.Mode(repo))
		if d.Allow {
			startPoster(ctx, s, p, rv)
		}
		return d
	}
```

and add:

```go
// startPoster starts posting rv when the repo opts in, there is something to post, and it is not posted yet.
func startPoster(ctx context.Context, s GateSteps, p review.Policy, rv review.Review) {
	if s.StartPoster == nil || !p.PostReviews || len(rv.Result.Findings) == 0 || rv.Meta.PostedURL != "" {
		return
	}
	if err := s.StartPoster(ctx, rv.Meta.ID); err != nil {
		slog.ErrorContext(ctx, "poster start", "review_id", rv.Meta.ID, "error", err.Error())
	}
}
```

`internal/core/app/await.go`:

```go
package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/logx"
)

type AwaitSteps struct {
	Load       func(id string) (review.Review, error)
	Policy     func(repo review.RepoID) review.Policy
	PRsForHead func(ctx context.Context, repo review.RepoID, sha string) ([]int, error)
	Post       func(ctx context.Context, id string, pr int) (string, error)
	Sleep      func(ctx context.Context, d time.Duration) error
	Every      time.Duration
}

// AwaitPost polls every Every, for up to the repo's PostWait, for an open PR whose head is review id's head, then
// posts the review to it. It reports "already posted", "nothing to post", "posted" or "no pr". A failed lookup
// is logged and polled again.
func AwaitPost(ctx context.Context, s AwaitSteps, id string) (string, error) {
	rv, err := s.Load(id)
	if err != nil {
		return "", err
	}
	ctx = logx.With(ctx, "review_id", id, "repo", rv.Meta.Repo.String())
	switch {
	case rv.Meta.PostedURL != "":
		return awaited(ctx, "already posted")
	case len(rv.Result.Findings) == 0:
		return awaited(ctx, "nothing to post")
	}
	wait := s.Policy(rv.Meta.Repo).PostWait
	for waited := time.Duration(0); ; waited += s.Every {
		prs, err := s.PRsForHead(ctx, rv.Meta.Repo, rv.Meta.HeadSHA)
		if err != nil {
			slog.WarnContext(ctx, "await post lookup", "error", err.Error())
		}
		if len(prs) > 0 {
			url, err := s.Post(ctx, id, prs[0])
			if err != nil {
				return "post failed", err
			}
			slog.InfoContext(ctx, "await post", "outcome", "posted", "pr", prs[0], "url", url)
			return "posted", nil
		}
		if waited >= wait {
			return awaited(ctx, "no pr")
		}
		if err := s.Sleep(ctx, s.Every); err != nil {
			return "cancelled", err
		}
	}
}

func awaited(ctx context.Context, outcome string) (string, error) {
	slog.InfoContext(ctx, "await post", "outcome", outcome)
	return outcome, nil
}
```

`internal/adapters/outbound/github/github.go`: append:

```go
// PRsForHead lists the open pull requests in repo whose head is sha.
func (g GitHub) PRsForHead(ctx context.Context, repo review.RepoID, sha string) ([]int, error) {
	path := fmt.Sprintf("repos/%s/%s/commits/%s/pulls", repo.Owner, repo.Name, sha)
	out, err := run.Cmd(ctx, g.Timeout, "", nil, "gh", "api", "--hostname", repo.Host, path)
	if err != nil {
		return nil, err
	}
	var prs []struct {
		Number int    `json:"number"`
		State  string `json:"state"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := json.Unmarshal(out, &prs); err != nil {
		return nil, err
	}
	var open []int
	for _, p := range prs {
		if p.State == "open" && p.Head.SHA == sha {
			open = append(open, p.Number)
		}
	}
	return open, nil
}
```

`cmd/vouch/wire.go`: replace `spawn` with `detach` plus a thin `spawn`:

```go
func spawn(ctx context.Context, st store.Store, lock *os.File, dir, key string, childArgs []string) (int, error) {
	return detach(ctx, dir, st.LogPath(key), []*os.File{lock}, append([]string{"review", "--lock-key", key}, childArgs...)...)
}

// detach starts vouch with args in its own session in dir, appending its output to logPath. extra are
// inherited from fd 3.
func detach(ctx context.Context, dir, logPath string, extra []*os.File, args ...string) (int, error) {
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	c := exec.Command(exe, args...)
	c.Dir, c.Env, c.Stdout, c.Stderr = dir, runner.Env(), f, f
	c.ExtraFiles = extra
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return 0, err
	}
	pid := c.Process.Pid
	if err := c.Process.Release(); err != nil {
		slog.ErrorContext(ctx, "detach release", "error", err.Error())
	}
	return pid, nil
}

// startPoster runs `vouch post --await <id>` detached from the push, appending to <home>/logs/post.log.
func startPoster(cfg config.Config, dir string) func(ctx context.Context, id string) error {
	return func(ctx context.Context, id string) error {
		pid, err := detach(ctx, dir, filepath.Join(cfg.Home, "logs", "post.log"), nil, "post", "--await", id)
		if err == nil {
			slog.InfoContext(ctx, "poster spawned", "review_id", id, "child_pid", pid)
		}
		return err
	}
}

func awaitSteps(cfg config.Config) app.AwaitSteps {
	ps := postSteps(cfg)
	return app.AwaitSteps{
		Load:       store.Store{Home: cfg.Home}.Load,
		Policy:     cfg.For,
		PRsForHead: github.GitHub{Timeout: cfg.CallTimeout.Duration}.PRsForHead,
		Post:       func(ctx context.Context, id string, pr int) (string, error) { return app.Post(ctx, ps, id, pr) },
		Sleep:      sleep,
		Every:      10 * time.Second,
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
```

`cmd/vouch/main.go`:

In `usage`, change the post line to:

```
  post [--await] <review-id>   publish an archived review to its PR; --await waits for the PR to reach its commit
```

In `cmdGate`, replace `d := app.Gate(ctx, gateSteps(cfg), cwd, revs)` with:

```go
	steps := gateSteps(cfg)
	if *prePush {
		steps.StartPoster = startPoster(cfg, cwd)
	}
	d := app.Gate(ctx, steps, cwd, revs)
```

In `cmdPost`, add the flag and branch:

```go
	await := fs.Bool("await", false, "wait for an open PR whose head is the reviewed commit, then post to it")
```

after the usage check:

```go
	if *await {
		out, err := app.AwaitPost(ctx, awaitSteps(cfg), fs.Arg(0))
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(os.Stderr, "vouch: post:", out)
		return 0
	}
```

Update the usage message to `usage: vouch post [--await] [--pr N] <review-id>`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/... && go test ./cmd/vouch/ -run 'TestPrePush|TestPost|TestBackground|TestGitHooks' -v`
Expected: PASS. The background-review tests confirm the `detach` refactor kept `spawn` working.

- [ ] **Step 5: Commit**

```bash
git add internal/core/app/ internal/adapters/outbound/github/github.go cmd/vouch/
git commit -m "Post below-threshold findings to the PR after a push in opted-in repos"
```

---

### Task 6: README and full verification

**Files:**
- Modify: `README.md`

- [ ] **Step 1: Update README**

In "Commit, review, ack, push", after the paragraph ending "so it survives an amend that leaves the code unchanged.", add:

```markdown
### Per-repo policy

Each repo can override the global keys:

    vouch repo                              # show this repo's policy and where each value comes from
    vouch repo set gate_severity major      # findings at or above major block the push
    vouch repo set ack_below false          # findings below it pass without an ack
    vouch repo set post_reviews true        # after a push, post those findings to the PR as a vouch review
    vouch repo unset gate_severity          # back to the global value

The values live in `[repos."<host>/<owner>/<repo>"]` tables in `~/.vouch/config.toml`;
`vouch repo set` rewrites that file, keeping values but not comments. With `post_reviews`,
the pre-push hook starts `vouch post --await`, which waits up to `post_wait` (default 3m)
for an open PR whose head is the pushed commit, then posts one COMMENT review. Its output
goes to `~/.vouch/logs/post.log`.

Claude's hook refuses `vouch repo set` and `unset`, and any edit or shell write to files
under `~/.vouch`. Like the `vouch ack` refusal, this is a guardrail: rerun
`vouch install-hook` once so the hook also sees Claude's file tools.
```

In "Commands", add lines matching the new `usage` entries for `repo`, `repo set`, `repo unset` and `post [--await]`.

- [ ] **Step 2: Run the full suite and vet**

Run: `go vet ./... && go test ./...`
Expected: every package `ok`.

- [ ] **Step 3: Commit**

```bash
git add README.md
git commit -m "README: per-repo policy, auto-posted reviews, vouch home guard"
```
