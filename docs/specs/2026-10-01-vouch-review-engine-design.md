# vouch: review engine, gate and Claude hook

`vouch` reviews a change set before it is pushed or opened as a PR. GitNexus supplies
structural evidence, Codex is the independent reviewer, and each repo's own rules are
the lens. Every review is archived under the home directory and can be posted to the
PR on request. A Claude Code hook blocks `git push` and `gh pr create` until the
current HEAD has a clean review.

It evolves `prcheck` (`bin/review-pr`) into a Go binary. prcheck's proven behaviour is
kept: a mirror clone the tool owns, immutable SHAs, head-SHA caching, re-review deltas,
and code-first ranking of changed symbols.

## Scope

This spec is sub-project 1 of 3.

| # | Sub-project | This spec |
|---|---|---|
| 1 | Review engine, global install, gate, Claude `PreToolUse` hook | yes |
| 2 | `vouch init`: detect environment, draft rules from the codebase | no |
| 3 | Claude Code plugin: `/vouch` command, skill, packaged hook | no |

Out of scope here: the rules wizard (rules are hand-written in this sub-project),
multi-lens `--deep` review, Gitea publishing, fork PRs across orgs.

## Audience and constraints

- Built for one user now, shareable later: no hard-coded personal paths; every
  location is derived from `$HOME` or `VOUCH_HOME`.
- Go 1.27, one static binary, installed globally to `~/.local/bin/vouch` via
  `make install`.
- Requires `git`, `gh` (authenticated), `codex` (logged in), `gitnexus` on `PATH`.
  Missing tools fail at startup with the exact install or login command.

## Commands

```
vouch review [target]     run a review and archive it; print review.md
vouch post <review-id>    publish an archived review to its PR (inline comments + verdict)
vouch gate                exit 0 if HEAD has a review with no blockers; exit 2 otherwise
vouch list [repo]         list archived reviews, newest first
vouch config              print the resolved effective config
```

`target` accepts a PR number or URL, a branch, `base...head`, or `local`. With no
target: the current branch's open PR, otherwise the current branch against the
default branch.

## Architecture

One use case, `RunReview(ctx, target)`, composed of named steps:

```
resolve target -> sync mirror -> ensure index -> gather graph facts
  -> load rules -> build prompt -> review -> archive
```

`vouch post` is a separate use case: `load archived review -> publish`.

| Step | Shape | Second implementation |
|---|---|---|
| Resolve target | concrete (`git`, `gh`) | none |
| Sync mirror | concrete (`git`) | none |
| Ensure index / graph facts | concrete (`gitnexus` CLI) | none |
| Load rules | concrete (files) | none |
| **Reviewer** | **port** | `codex exec` (default), `claude -p` (prcheck's reviewer) |
| Archive | concrete (files) | none |
| **Publisher** | **port** | GitHub (`gh api`); Gitea later |

Layout follows the Forge hexagonal convention: `internal/core/review` (entities:
`Target`, `Finding`, `Review`), `internal/core/ports` (`Reviewer`, `Publisher`),
`internal/core/app` (use cases), `internal/adapters/outbound/{codex,claude,github}`,
`internal/adapters/inbound/cli`, `cmd/vouch/main.go`.

### Target resolution

- Every target resolves to immutable SHAs: base, head, merge-base. Branch names are
  never used as diff endpoints.
- PR targets use `baseRefOid` / `headRefOid` from `gh pr view`.
- `local` and the gate review the user's local HEAD, including unpushed commits:
  the mirror fetches the head commit from the local checkout path.

### Mirror and index

- The tool owns a mirror clone per repo and never modifies the user's working tree.
- The GitNexus index lives in the mirror (`<mirror>/.gitnexus`). `repo.toml` records
  its path and the commit it was built from. It is re-analysed when that commit
  differs from the review head.

### Graph facts and prompt

- Graph facts: `gitnexus detect-changes` over the merge-base diff, then `impact` per
  changed symbol, ranked code-first, capped by config. Caps that cut something are
  stated in the prompt.
- The prompt is: review discipline (from the `gitnexus-review` skill) + repo
  `rules.md` + target metadata + diff + graph facts + previous review for the same
  target at an earlier head, when one exists.
- Codex runs with `-s read-only`, `-C <mirror>`, `--output-schema`, and the gitnexus
  MCP server available, so it can query beyond the precomputed facts.

### Finding schema

```json
{
  "verdict": "string",
  "findings": [
    {
      "path": "string",
      "line": 0,
      "severity": "blocker | major | minor | nit",
      "body": "failure scenario, then suggested fix",
      "evidence": "gitnexus queries and code that back the finding"
    }
  ]
}
```

`line` is on the new side of the diff, inside a changed hunk.

## Storage

```
${VOUCH_HOME:-~/.vouch}/
  config.toml
  repos/<host>/<owner>/<repo>/
    repo.toml                 local checkout path, default branch, index path, indexed commit
    rules.md                  review rules for this repo
    mirror/                   clone owned by vouch, holds .gitnexus
    reviews/<YYYY-MM-DDTHHMM>-<target>-<head7>/
      review.json             structured findings as returned
      review.md               rendered review; the posted body
      prompt.md               exact prompt sent to the reviewer
      meta.json               SHAs, reviewer + version + model, duration, posted URL
```

Archived reviews are immutable; a re-run writes a new directory. A review for an
already-reviewed head SHA is served from the archive unless `--refresh` is passed.
`~/.prcheck` is left untouched.

## Publishing

- Never automatic. `vouch post <review-id>` only.
- GitHub: one review via `POST /repos/{o}/{r}/pulls/{n}/reviews`, `event: COMMENT`,
  verdict as body, one inline comment per finding. `COMMENT` because GitHub rejects
  approve / request-changes on the author's own PR.
- A finding whose line is outside the diff is moved into the review body rather than
  failing the post.
- The posted URL is written to `meta.json`.

## Gate and Claude hook

`vouch gate` runs in the current checkout:

| State | Exit | Output |
|---|---|---|
| Review exists for HEAD SHA, no blockers | 0 | none |
| Review exists for HEAD SHA, has blockers | 2 | blockers, to stderr |
| No review for HEAD SHA | 2 | `no review for <sha7>: run vouch review` |
| Repo has no `rules.md` | 2 | path to create it |

The hook is a `PreToolUse` hook on `Bash`, installed in the global
`~/.claude/settings.json` by `make install-hook`. It reads the tool input, and when
the command contains `git push` or `gh pr create` it runs `vouch gate` in the
command's working directory; exit 2 blocks the call and feeds stderr to Claude.
Other commands pass through. Pushes made outside Claude are not gated.

The exact hook schema (matcher syntax, input fields, block semantics) is confirmed
against current Claude Code docs during planning.

## Configuration

Precedence: defaults -> `config.toml` -> `VOUCH_*` environment -> flags.
Validated at startup. `vouch config` prints the resolved values.

Configurable: reviewer (`codex` | `claude`), model, review timeout, sandbox mode,
symbol caps, gate blocking severity (default `blocker`), retry count.

## Error handling

| Failure | Class | Behaviour |
|---|---|---|
| Tool missing, not logged in, no `rules.md` | fail fast | exit with the exact fix command |
| Reviewer timeout, network error | transient | retry once, then fail |
| Reviewer output fails schema validation | fail fast | archive raw output for inspection, exit non-zero |
| Post rejected (422 on a line) | partial | move that finding to the body, post the rest |

Every external call carries a timeout from config.

## Testing

End-to-end tests against a throwaway git repo, with fake `codex`, `gh` and `gitnexus`
binaries on `PATH` returning fixed output. They cover:

- target resolution to SHAs for PR, branch, range and local targets;
- archive layout and immutability; cache hit on a repeated head SHA;
- re-review includes the previous review;
- gate decisions for each row of the gate table;
- post payload: inline comments, out-of-diff findings moved to the body;
- hook script: blocks `git push` without a review, passes `ls`.

One manual acceptance run: `vouch review 893` against `qonstrue/marketplace`, then
`vouch post`, with output pasted into the increment note.

## Migration from prcheck

- The repo is renamed `~/forge/prcheck` -> `~/forge/vouch`; history and `NOTES.md`
  are kept. The `~/.zshrc` reference is updated.
- `bin/review-pr` stays until `vouch review` matches it on a real PR, then is removed.

## Decisions not taken

- No copy of the GitNexus index in the home directory; the mirror holds it.
- No automatic posting, and no review run inside the hook.
- No `--deep` multi-lens review yet; the Reviewer port admits it without core change.
