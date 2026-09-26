# prcheck

A local command that reviews a GitHub pull request by combining a code knowledge
graph (GitNexus) with an LLM review (`claude -p`), and prints the result to the
terminal. It reproduces, locally and for free, what a hosted PR-review bot does:
graph analysis feeding structured facts into a reviewer.

## The three parts

1. **Trigger** — `bin/review-pr [PR_NUMBER]` resolves the PR via `gh pr view`
   (current branch if no number given), then clones or updates a mirror of the
   repo that this tool owns and checks out the PR head there. It never touches
   the user's working tree except to run read-only `gh`/`git` lookups to
   identify the current repo and branch.
2. **Analysis** — GitNexus indexes the mirror (`gitnexus analyze`), maps the PR's
   diff to indexed symbols (`gitnexus detect-changes`), and for each changed
   symbol runs `gitnexus impact` to find its upstream dependents. Each dependent
   becomes a named risk in the brief: a concrete thing for the reviewer to check.
3. **Review** — the diff, the graph facts, and (on a re-run at a new head SHA)
   the previous review are assembled into a brief and piped to `claude -p`,
   with a review discipline embedded in the prompt (verify claims against the
   diff, severity-tag findings, cite file:line, state what was checked clean).

## Layout

```
${PRCHECK_HOME:-$HOME/.prcheck}/
  repos/<owner>/<repo>/                       mirror clone this tool owns
  briefs/<owner>/<repo>/<pr>/<head-sha>.md    exact brief sent to the reviewer
  reviews/<owner>/<repo>/<pr>/<head-sha>.md   cached findings
```

## Running it

```
cd /path/to/your/checkout/of/owner/repo   # only used to resolve the PR via gh
review-pr 19                              # full run, prints to terminal
review-pr                                 # PR for the current branch
review-pr 19 --brief-only                 # build and print the brief, no LLM call
review-pr 19 --no-graph                   # skip GitNexus, review the diff alone
review-pr 19 --refresh                    # ignore the cache, re-run
review-pr 19 --post                       # also publish as a single PR comment
review-pr 19 --offline                    # print the cached review, no network at all
```

Requires `gh` (authenticated), `gitnexus`, `claude`, `jq`, `git` on `PATH`. The
script checks for all of them up front and fails loudly if one is missing.

Nothing is posted to GitHub without `--post`. A re-run at the same head SHA
resolves the head SHA with one `gh` call, finds the cached review, and prints
it - it does not fetch the mirror, check index freshness, or run any graph
analysis, since none of that feeds a cache hit. That one `gh` call is the
floor: a cache hit cannot be instantaneous while online. `--offline` skips
even that - it reads `owner/repo` from the local `origin` remote instead of
`gh pr view`, and prints the most recently cached review for that PR number
(by file mtime), naming the head SHA it used. A re-run at a new head SHA,
where an earlier review exists for the same PR, feeds that earlier review
back into the brief so the reviewer reports what's new, what's still open,
and what was addressed.

## Current limits

- `gitnexus detect-changes` has no JSON output mode (only `check` does); this
  tool parses its human-readable text summary to recover changed-symbol names
  and file paths. The type it reports is a generic "Symbol", not the specific
  kind (`Function`, `Method`, ...) — that only shows up once `impact` resolves
  the symbol.
- Named-risk drill-down is capped at 5 changed symbols per run, and
  `detect-changes` itself is asked for at most 8; both caps are stated in the
  brief when they cut something off. GitNexus indexes Markdown headings as
  symbols too, so changed symbols are ranked code-first (by file extension)
  before the cap is applied; excluded headings are counted and stated in the
  brief, and a documentation-only PR states that plainly and skips the
  drill-down rather than drilling into headings or printing nothing.
- The mirror is a full clone, not shallow — fine for repos this size, worth
  revisiting if a target repo is large.
- No support yet for PRs from a fork with a different base owner across two
  distinct GitHub orgs beyond what `gh pr view`'s URL already encodes.
- `--post` edits a single marked comment in place; it does not do inline
  per-line comments.
