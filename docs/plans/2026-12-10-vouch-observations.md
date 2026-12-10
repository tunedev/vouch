# vouch observations Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The reviewer reports points that need no code change as observations. Observations never gate and never need an ack. They are rendered, posted in opted-in repos, and appended to a per-repo running list.

**Architecture:** `review.Result` gains an `Observations` list beside `Findings`. The gate keeps reading `Findings` only. The post path (`startPoster`, `AwaitPost`, `BuildPublication`) treats observations as postable. `store.Save` appends them to `~/.vouch/repos/<repo>/observations.md`.

**Tech Stack:** Go 1.27, standard library only.

**Spec:** `docs/specs/2026-12-09-vouch-observations-design.md`

## Global Constraints

- The gate (`judge` in `internal/core/app/gate.go`) is not changed. Observations never reach it.
- `observations` is required in `schema.json`: both reviewers (`codex`, `claude --json-schema`) use structured output.
- Archived `review.json` files without `observations` still load (the store uses plain `json.Unmarshal`).
- Posting stays behind `post_reviews`.
- No emojis. Comments describe current behaviour only.

## Review Focus

- A review with only observations, in a repo with `ack_below = true`, must pass the gate with rule `clean` and no ack. This test belongs in Task 2.
- A review with only observations, in an opted-in repo, must start the poster, and `AwaitPost` must post it rather than report "nothing to post". These tests belong in Task 2.
- An observation whose line is outside the diff goes into the post body, not an inline comment. This test belongs in Task 2.
- A second `Save` appends to `observations.md` and does not overwrite it. A review without observations leaves the file alone. These tests belong in Task 3.
- An archived `review.json` that has no `observations` key loads with nil observations. This test belongs in Task 3.

---

### Task 1: Observations in the review result, schema, prompt and render

**Files:**
- Modify: `internal/core/review/finding.go`, `internal/core/review/schema.json`, `internal/core/review/render.go`, `internal/core/app/discipline.md`
- Test: `internal/core/review/finding_test.go`, new `internal/core/review/render_test.go`

**Interfaces:**
- Produces: `type Observation struct { Path string \`json:"path"\`; Line int \`json:"line"\`; Body string \`json:"body"\`; Evidence string \`json:"evidence"\` }`, and the field `Result.Observations []Observation \`json:"observations"\``.

- [ ] **Step 1: Write the failing tests**

In `TestParseResultValidates`:
- Change `ok` to include `"observations":[{"path":"b.go","line":2,"body":"watch the retry","evidence":"e"}]`.
- Assert `len(r.Observations) == 1 && r.Observations[0].Body == "watch the retry"`.
- Add these bad cases, each checked with the existing contains-check loop:
  - `"observation 0: line"`: `{"verdict":"x","findings":[],"observations":[{"path":"a.go","line":0,"body":"b","evidence":"e"}]}`
  - `"observation 0: path"`: `{"verdict":"x","findings":[],"observations":[{"path":"","line":1,"body":"b","evidence":"e"}]}`

In `render_test.go`, `TestRenderListsObservationsApartFromFindings`:
- Render a `Result` with no findings and one observation `{Path:"a.go", Line:5, Body:"watch the retry", Evidence:"read a.go"}`.
- Assert the output contains `"No findings."`, `"### Observations"`, `"a.go:5"`, `"watch the retry"` and `"read a.go"`.
- Assert that rendering a `Result` without observations does **not** contain `"### Observations"`.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/core/review/ -run 'TestParseResultValidates|TestRenderListsObservations' -v`
Expected: FAIL. The `ok` case fails decoding with unknown field "observations", and Render has no Observations section.

- [ ] **Step 3: Implement**

- `finding.go`: add `Observation` and `Result.Observations`. In `ParseResult`, validate each observation the same way as findings, with the messages `observation %d: path is empty` and `observation %d: line must be >= 1`. Do not require the key: the schema already enforces it.
- `schema.json`: add `"observations"` to the top-level `required` list. Add an `observations` array whose items have `additionalProperties: false`, require `path`, `line`, `body` and `evidence`, and have the same property types as findings, with no `severity`.
- `render.go`: when `len(r.Observations) > 0`, after the findings (and after "No findings." when there are none), write `\n### Observations\n`, then for each observation `\n- \`%s:%d\`: %s\n  *Evidence:* %s\n`.
- `discipline.md`: after the Severity bullet, add:
  `- A point that needs no code change but is worth watching goes in \`observations\`, not \`findings\`. If code should change, it is a finding.`
  Change the previous-review bullet to:
  `- If a previous review is included, keep still-open findings, drop addressed ones, and say in the verdict what was addressed. Do not repeat an observation the previous review already reported.`

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/core/... -v 2>&1 | tail -20`
Expected: PASS. If any app test embeds `discipline.md` text that changed, it must still pass.

- [ ] **Step 5: Commit**

```bash
git add internal/core/review internal/core/app/discipline.md
git commit -m "Add observations to the review result, schema, prompt and render"
```

### Task 2: Post observations; prove they never gate

**Files:**
- Modify: `internal/core/review/finding.go` (`Postable`), `internal/core/app/gate.go` (`startPoster`), `internal/core/app/await.go` (`AwaitPost`), `internal/core/app/post.go` (`BuildPublication`)
- Test: `internal/core/app/gate_test.go`, `internal/core/app/await_test.go`, `internal/core/app/post_test.go`

**Interfaces:**
- Consumes: `review.Observation` and `Result.Observations` from Task 1.
- Produces: `func (r Result) Postable() bool` in `internal/core/review/finding.go`, which reports `len(r.Findings)+len(r.Observations) > 0`.

- [ ] **Step 1: Write the failing tests**

- `gate_test.go`, `TestGateObservationsNeverNeedAnAck`: use `gateWith` with the default policy (`AckBelow: true`), a review whose `Findings` is nil and which has one observation. Assert `d.Allow && d.Rule == "clean"`.
- `gate_test.go`, `TestGateStartsPosterOnlyWhenWorthIt`: add an `observations` field to the case struct and add the case `{"observations only", true, nil, obs, "", false, []string{"r1"}}`, where `obs := []review.Observation{{Path: "a.go", Line: 3, Body: "watch"}}`.
- `await_test.go`, `TestAwaitPostPostsAReviewWithOnlyObservations`: `w := &awaitWorld{rv: review.Review{Meta: review.Meta{ID: "r1", HeadSHA: "abc"}, Result: review.Result{Observations: obs}}, matchAt: 3}`. Assert `out == "posted"`.
- `post_test.go`, `TestBuildPublicationPostsObservations`: one observation at `calc.go:4` (in the diff) and one at `calc.go:90` (outside it). Assert that the inline comment on line 4 starts with `**observation**:`. Assert that the body contains `"#### Observations outside the diff"`, `"calc.go:90"` and that observation's body text.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/core/app/ -run 'Observation|WorthIt' -v`
Expected: the gate ack test already PASSES, because the gate ignores observations. That is the invariant, and the test pins it. The poster, await and publication tests FAIL.

- [ ] **Step 3: Implement**

- Add `Result.Postable()`. Use it in place of `len(rv.Result.Findings) == 0` in `startPoster` (as `!rv.Result.Postable()`) and in `AwaitPost`'s `"nothing to post"` case. Update the `AwaitPost` doc comment if its wording says findings.
- `BuildPublication`: after the findings loop, run the same in-diff split for observations. Inline body: `**observation**: %s\n\n*Evidence:* %s`. Observations outside the diff go under `\n#### Observations outside the diff\n` using the findings' bullet format, without a severity: `\n- \`%s:%d\`: %s\n  *Evidence:* %s\n`. Update the function's doc comment to say it covers findings and observations.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/core/... 2>&1 | tail -5`
Expected: all `ok`.

- [ ] **Step 5: Commit**

```bash
git add internal/core
git commit -m "Post observations in opted-in repos; observations never gate"
```

### Task 3: Running list of observations per repo

**Files:**
- Modify: `internal/adapters/outbound/store/store.go` (`Save`, plus a new `ObservationsPath`)
- Test: `internal/adapters/outbound/store/store_test.go`

**Interfaces:**
- Consumes: `Result.Observations` from Task 1.
- Produces: `func (s Store) ObservationsPath(r review.RepoID) string`, which returns `filepath.Join(s.RepoDir(r), "observations.md")`.

- [ ] **Step 1: Write the failing tests**

- `TestSaveAppendsObservationsToTheRunningList`: save `r1` (slug `pr7`, head `aaaaaaaa1`) with one observation, `{Path:"a.go", Line:2, Body:"watch the retry", Evidence:"e"}`. Then save `r2` with a different observation, `"tables left in the shared db"`. Then save `r3` with none. Read `ObservationsPath(repo)` and assert:
  - it contains both bodies, and `"r1"` appears before `"r2"`;
  - it contains `"a.go:2"` and `"pr7"`;
  - it does not contain `"r3"`.
- `TestLoadReadsReviewWithoutObservations`: save `r1` with no observations. Overwrite its `review.json` with `{"verdict":"ok","findings":[]}`. `Load("r1")` must return no error and nil `Observations`.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/adapters/outbound/store/ -run 'Observations' -v`
Expected: FAIL, because `ObservationsPath` is undefined.

- [ ] **Step 3: Implement**

At the end of `Save`, after `writeAll` succeeds and when `len(rv.Result.Observations) > 0`, open `ObservationsPath` with `os.O_APPEND|os.O_CREATE|os.O_WRONLY`, mode `0o644`. Write `\n## %s %s %s\n` (id, slug, the first 8 characters of HeadSHA), then each observation as `\n- \`%s:%d\`: %s\n  *Evidence:* %s\n`. Return the review dir together with any append error.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./... 2>&1 | tail -15`
Expected: all `ok`.

- [ ] **Step 5: Commit**

```bash
git add internal/adapters/outbound/store
git commit -m "Append each review's observations to the repo's running list"
```

### Task 4: README

**Files:**
- Modify: `README.md`

- [ ] **Step 1:** In the section on findings and acks, add one short paragraph. Observations are points that need no code change. They never block and never need an ack. They are posted with the review in repos that opt in to `post_reviews`, and each one is appended to `~/.vouch/repos/<host>/<owner>/<repo>/observations.md`. First check the real repo path layout with `review.RepoID.Path()`.
- [ ] **Step 2:** Run `go build ./... && go test ./...`. Expected: all `ok`.
- [ ] **Step 3:** Commit with the message `README: observations`.
