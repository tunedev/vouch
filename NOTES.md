# prcheck - working notes

## What this is

`bin/review-pr` reviews a GitHub PR by combining a GitNexus knowledge-graph pass
over a mirror clone with an LLM review (`claude -p`). See `README.md` for usage.
This file is the working record of how it was built and proven.

## GitNexus commands used, and why

Investigated with `gitnexus --help` and each subcommand's `--help`, plus reading
`dist/cli/tool.js` in the installed package
(`/home/tunedev/.local/share/pnpm/global/5/.pnpm/gitnexus@1.6.9.../node_modules/gitnexus/dist/cli/tool.js`)
to settle the output-format question the task flagged.

- `gitnexus status` (cwd = mirror dir) - no `--json`, no `-r` flag at all. It
  resolves the repo purely by the absolute cwd path against the global registry
  (`~/.gitnexus`), so running it from inside the mirror is enough regardless of
  how many other repos are registered elsewhere. Output is one of three fixed
  text shapes: `Repository not indexed.`, `... Status: up-to-date`, or
  `... Status: stale`. The script greps for these.
- `gitnexus analyze --name <owner>__<repo> [-f] --index-only` - indexes the
  mirror. `--name` sets a registry alias so two different repos that happen to
  share a basename (e.g. two `atlas`s under different owners) never collide;
  every later command passes `-r <owner>__<repo>` explicitly rather than
  relying on cwd (see below). `--index-only` skips writing `AGENTS.md` /
  `CLAUDE.md` / skill files into the mirror - this tool only wants the index,
  not GitNexus's own onboarding files inside a repo it doesn't own.
- `gitnexus detect-changes -r <alias> -s compare -b <base-sha> -l 8` - maps the
  PR's diff (base SHA to head SHA, both resolved from `gh pr view --json
  baseRefOid,headRefOid`, not branch names) to changed symbols and affected
  execution flows. `-l 8` caps changed symbols and affected processes.
- `gitnexus impact <name> -r <alias> -f <file> --direction upstream --depth 2
  --limit 5` - once per changed symbol (capped at 5 per run), to find its
  direct and one-hop-further dependents. `-f` disambiguates same-named symbols
  in different files; when GitNexus still reports `"status": "ambiguous"` the
  script says so in the brief rather than guessing a candidate.

### The `--json` question

The task asked me to find whether `detect-changes`/`impact` have a `--json`
flag. They don't - only `check` does. But reading `tool.js`'s `output()`
function settled it: `query`, `context`, `impact`, and `cypher` all pass a
plain JS object to `output()`, which `JSON.stringify`s anything that isn't
already a string. **Their default output is JSON**, no flag needed - I
initially expected to need `--json` and it doesn't exist for these because it
doesn't need to.

`detect-changes` is the one exception: its command handler always runs the
result through `formatDetectChangesResult()`, which returns a formatted text
string (not the raw object), so there is no way via the CLI to get raw JSON
out of `detect-changes`. The script parses that text format instead (see
"What I would change" below). The text format is stable and self-documenting
(`  Type Name → FilePath` per changed symbol, `  • Name → Name (N steps) —
changed: a, b` per affected flow), including its own "+N more" overflow lines
when GitNexus's own `-l` cap hides symbols - so the parsing is a plain
`awk -F' → '` split, not a fragile scrape.

## Indexing time (real numbers, tunedev/atlas)

- First `gitnexus analyze --index-only` on a fresh mirror clone of
  `tunedev/atlas` (206 commits, 125 Go files, 1.4 MB `.git`): **18-19 seconds**
  wall clock, twice measured (18.1s and 19s). `1,525 nodes | 5,589 edges | 53
  clusters | 75 flows` reported by GitNexus for the checked-out PR head.
  This is a small repo; the number matters for usability and it comfortably is
  usable - indexing is not the bottleneck.
- A re-run against an up-to-date index (`gitnexus status` reports up-to-date)
  costs one `git fetch` plus the status check: well under a second of actual
  GitNexus work.

## What the brief looks like

Written to
`~/.prcheck/briefs/tunedev/atlas/19/14379507d0343a93944e676d43e6bdd5b9be4cf9.md`,
3095 lines / ~120 KB for PR 19 (45 files changed). Sections, in order: PR
title/URL/base/head, the PR description verbatim, the full `git diff
<base>...<head>` fenced as `diff`, the GitNexus graph facts (`detect-changes`
text output, then one "named risk" bullet per direct dependent of each of the
first 5 changed symbols, or a "CLEAN (graph)" line when a changed symbol has no
dependents), and the review-instructions block embedded verbatim from the
task's discipline (verify claims against the diff, Important/Minor severity,
file:line + why + failure scenario per finding, state what was checked clean,
never suppress a finding). No previous-review section for this first run - it
only appears once an earlier review for the same PR number exists.

Example named-risk bullets actually produced for PR 19:
```
- RISK: `run` in `cmd/atlas/main.go` depends on changed Symbol `buildRegistry`
  (CALLS, confidence 0.85) — verify the change to `buildRegistry` still
  satisfies what `run` expects here; look for a broken signature, changed
  return shape, or removed behavior.
- CLEAN (graph): no direct callers/dependents found for `Symbol
  TestBuildRegistryRegistersTheJudgeTool` (cmd/atlas/main_test.go) — changing
  it should be locally contained.
```

## What the review actually said (PR 19, `--brief-only` then a full run, no `--post`)

Full run wall time: **2m25s** (`time` output: 24.9s user / 4.9s sys / 2:24.90
total - almost all of it is the `claude -p` call itself; brief assembly,
mirror fetch and the already-fresh index together cost only a few seconds). A
cache-hit re-run (same head SHA, no `--refresh`) took 24s and printed a
byte-identical result with no LLM call, confirming the cache path.

The reviewer's actual verdict on PR 19 (tunedev/atlas, "Epic 6: profile"):

- **One Important finding**, and it is a real one, not a graph false-positive:
  roadmap story 6.7 ("attribution check"), as currently worded, checks an
  entry's fields against "its own quote" - but the PR's own note documents a
  real failure (5 of an entry's claims attributed to the wrong employer) where
  the entry's own quote was correct and only its *claims'* quotes were wrong.
  As written, 6.7 could ship and still let that exact failure through, which
  matters because the PR explicitly tells Epic 7 not to trust `needs_review:
  "0"` until 6.7 lands.
- **Seven Minor findings**, each with file:line, a concrete failure scenario,
  and an explicit severity rationale - e.g. `safeRelPath` not rejecting a
  `.git/` path prefix (plausible-but-not-reproduced privilege issue on the
  local system of record), a millisecond-resolution decision-file timestamp
  that can collide, `checkSubjectID`'s `strings.Contains(id, "..")` rejecting
  legitimate ids like `v1..v2` rather than just a `..` path segment, and lost
  model/seed provenance on extracted profiles.
- A "Checked and clean" section explicitly confirming (with test references)
  the PR description's own claims: partial-commit-on-failure ordering,
  subject-id path traversal blocked before path construction, decision
  verdict-mismatch rejection, stale-status forcing on quote-less objects, and
  the hexagonal boundary (`ports.Extractor` stays in domain types, `tabula`
  stays under the adapter).
- It explicitly evaluated the two graph "named risks" (`buildRegistry` →
  `run`, `run` → `main`) and correctly called both clean, with a one-line
  reason each (signature preserved, only a new tool registered / a new
  propagated error path) - i.e. it did not just repeat the graph facts as
  findings, it verified them against the diff as instructed.

This is a materially real review: it found something the PR author's own
verification section did not surface (a gap in a not-yet-built future check),
and it correctly triaged five-plus real Minor issues without inventing filler.

## What did not work / surprised me

- My first end-to-end test looked broken: a `--brief-only` run's output,
  piped through `tee ... | head -100`, appeared to cut off partway through the
  diff with no graph-facts section at all. This was not a script bug - it was
  an artifact of piping a ~3,000-line, 120 KB combined stdout+stderr stream
  through `head -100` in an interactive command with mixed timing. Rerunning
  with stdout and stderr captured to separate files (no `head`) showed a clean
  exit 0 and the graph-facts section present and correct. Lesson: don't debug
  a script against a truncated view of its own output.
- `detect-changes` parses Markdown headings as "symbols" too (GitNexus indexes
  prose structure, not just code) - e.g. `docs/notes/2026-09-24-epic-6.md`'s
  headings showed up as changed "Symbol"s. `impact` handles this gracefully
  (returns `impactedCount: 0`, no error), so the script's existing
  clean/ambiguous/risk branching covers it without special-casing, but it does
  mean some of the 5-symbol drill-down budget on a docs-heavy PR goes to prose
  headings rather than code. Worth tightening later (e.g. skip non-code file
  extensions before spending an `impact` call).
- `baseRefName` from `gh pr view` is a moving branch ref (PR 19's base,
  `epic-6-plan`, had already absorbed the merge by the time I ran this), so
  diffing against it would not reproduce the PR's actual diff post-merge. Used
  `baseRefOid`/`headRefOid` (immutable commit SHAs) throughout instead - this
  is why the design note "resolve base ref" became "resolve base SHA" in the
  implementation.

## What I would change

- Ask upstream (or file an issue) for a `--json` mode on `detect-changes` that
  returns the raw pre-`formatDetectChangesResult` object - it already exists
  internally, it's just not exposed on this command the way it is on `query`/
  `context`/`impact`/`cypher`. That would give exact line numbers for changed
  symbols directly, instead of only through a follow-up `impact` call.
  (Actually: filed as an idea here, not upstream - out of scope for this task.)
- Skip non-source file extensions (`.md`, `.txt`, ...) before spending an
  `impact` call in the named-risk drill-down, so the 5-symbol budget is spent
  on code.
- Consider trimming the diff fed to the reviewer for very large PRs (this
  tool's only cap right now is on graph analysis, not on diff size) - PR 19's
  diff was manageable at ~1000 lines, but nothing stops a much larger PR from
  producing an oversized brief.
