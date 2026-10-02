# vouch: review key, commit trigger and ack

Reviews start when a commit lands, not when a push is attempted. A review is
identified by the code it covers, not by the commit hash, so an amend, squash or
message edit reuses it. The gate lets a push through only after a person has
acknowledged the findings.

## Scope

| # | Change | This spec |
|---|---|---|
| 1 | Review key from trees | yes |
| 2 | Commit trigger: global git hooks, Claude `PostToolUse` hook, background review | yes |
| 3 | `vouch ack`, human-only | yes |
| 4 | Missing-`gitnexus` error names `gitnexus_bin` | yes |
| 5 | Structured logs namespaced by review | yes |
| 6 | README rewritten for vouch | yes, with 1 |
| 7 | Reuse the GitNexus index from `indexed_commit` | no: first find out whether `analyze` is already incremental |
| 8 | Incremental reviews (delta since a reviewed head, findings carried forward) | no: own spec |
| 9 | Patch-id key (survives rebase onto a newer main) | no: revisit after 1 has been used |

Build order is 5, 1 (with 6), 2, 3, 4. Logging comes first so every later change is
diagnosable from its first run. Change 2 depends on 1, because the lock and the log
are named by the key.

## 1. Review key

```
key = <head tree, 12 chars>-<merge-base tree, 12 chars>
```

Equal keys mean `diff(merge-base, head)` is identical, so a key match can never pass
different code. A wrong miss costs one extra review.

- **Lookup** (cache check in `RunReview`, and the gate) computes the key in the local
  checkout before any network or mirror work: `HEAD^{tree}`, `merge-base HEAD <base>`,
  and that commit's `^{tree}`.
- **Archive**: the key is computed from the SHAs the review used and saved in
  `meta.json` as `key`, `head_tree`, `base_tree`.
- **Base agreement**: for branch and local targets the resolver sets `BaseSHA` from
  the local `origin/<default>`, so lookup and review start from the same base. PR
  targets keep the base from `gh`.
- `Store.ForHead(repo, head, slug)` is replaced by `Store.ForKey(repo, key)`, used by
  both the cache and the gate. Head-SHA matching is removed; archived reviews without
  a key never match.
- `Previous()` still selects by slug. `--refresh` still bypasses the cache.

## 2. Commit trigger

### Who owns each event

| Event | Owner | Action |
|---|---|---|
| Any commit | git `post-commit` (global) | `vouch review --background` |
| Any merge or pull without conflicts | git `post-merge` (global) | `vouch review --background` |
| Push from a terminal | git `pre-push` (global) | `vouch gate --pre-push` on the pushed refs; non-zero refuses the push |
| Push or `gh pr create` from Claude | Claude `PreToolUse` | `vouch gate` on HEAD; deny before the command runs |
| Push or `gh pr create` after a commit in the same Claude command | Claude `PreToolUse` | deny: commit and push in separate commands |
| Commit from Claude, in a repo the global hooks do not reach | Claude `PostToolUse` | `vouch review --background` |
| `vouch ack` from Claude | Claude `PreToolUse` | deny (see 3) |

A Claude push is gated twice (`PreToolUse` on HEAD, then `pre-push` on the pushed
refs). The gate is a fast read-only check.

### Global git hooks

`vouch install-hook --git`, run once per machine:

- writes `~/.vouch/githooks/` and runs
  `git config --global core.hooksPath ~/.vouch/githooks`;
- refuses if a global `core.hooksPath` is already set to another directory;
- `post-commit` and `post-merge` start the background review, then run the repo's
  own hook of the same name if present;
- `pre-push` buffers its stdin and hands it to `vouch gate --pre-push`; only if that
  passes does it run the repo's `.git/hooks/pre-push`, with the same arguments and stdin.
  `gate --pre-push` reads `<local ref> <local sha> <remote ref> <remote sha>` lines,
  skips deletions (all-zero local sha) and tags (`refs/tags/`), and gates each
  remaining local sha against the checkout's `origin/<default>`; all must pass, and the
  first refusal is reported;
- every other standard hook name gets a passthrough stub that runs
  `.git/hooks/<name>` if present, so existing per-repo hooks keep working, except
  `reference-transaction` and `post-index-change`: they fire per ref and per index
  write, so they are not installed (and removed from an existing install), and a
  repo's own copies of them do not run under the global hooks path;
- every external command vouch runs, and the detached review, runs without git's
  repo-local environment (`git rev-parse --local-env-vars`), so a hook's `GIT_DIR` or
  `GIT_INDEX_FILE` never redirects vouch's git commands to the user's repo.

Repos that set a local `core.hooksPath` (husky, lefthook) override the global one and
get no git-hook coverage; the Claude hooks still cover Claude's commits and pushes
there.

### Opt-in

A repo opts in by having `rules.md` in the vouch home. The gate, the background launch
and `ack` identify the repo and check opt-in before computing the key. Without
`rules.md`, the gate allows and `--background` exits 0 without doing anything. In an
opted-in repo a key that cannot be computed (no `origin/HEAD` and a default branch
other than `main`) refuses the gate with the error and the hint
`git remote set-head origin --auto`, and `--background` logs it and reports
`snapshot failed`. This replaces the current behaviour
where missing rules refuse the push, which would block every repo on the machine
under a global hook.

### Claude hooks

`vouch install-hook` (no flag) installs, in `~/.claude/settings.json`, the existing
`PreToolUse` Bash hook and a new `PostToolUse` Bash hook, both running `vouch hook`.
`vouch hook` dispatches on `hook_event_name`:

- `PreToolUse`: deny `vouch ack`; deny a push or `gh pr create` that follows a
  `git commit` in the same command, since the new commit does not exist yet to be
  reviewed; otherwise gate pushes and `gh pr create` on HEAD.
- `PostToolUse`: when the command contained `git commit`, and the repo's effective
  `core.hooksPath` is not the vouch directory, start `vouch review --background`.

The `PostToolUse` hook is synchronous and returns at once, because `--background`
detaches.

### Background review

`vouch review --background`:

1. identifies the repo and exits 0 if it is not opted in; computes the key and exits 0
   if a review for it exists, unless `--refresh` is given;
2. takes an exclusive `flock` on `~/.vouch/running/<key>.lock` (the file holds PID and
   start time); if another process holds it, exits 0;
3. re-executes itself detached (new session, stdin closed, output to
   `~/.vouch/logs/<key>.log`), passing it the locked file and any `--reviewer`,
   `--model`, `--refresh`, and returns;
4. the detached run holds the lock until it exits, however it exits. It first waits for
   the repo's review lock (below). If HEAD's key then no longer matches the locked key
   it exits 0 without reviewing. Otherwise it reviews and
   archives; on failure it writes `~/.vouch/failed/<key>` holding the log path. It never
   prints the review body, since its output is a log.

Lock files are never deleted; "running" means the flock is held.

### Repo review lock

The mirror is per repo, so every review run, foreground and detached, holds a blocking
`flock` on `~/.vouch/running/<host>__<owner>__<name>.repo.lock` from before the cache
lookup until it ends. A run that has to wait says so on stderr and logs
`waiting for repo`. Foreground reviews take no key lock.

## 3. Ack

`vouch ack [review-id]` acknowledges a review: with no ID, the review for the current
HEAD's key. It prints the findings it acknowledges and writes `ack.json` (time) into
the review's directory. An ack follows its review, so it survives an amend with the
same tree and is needed again after any code change.

An ack never clears findings at or above `gate_severity`; those must be fixed. A
false-positive blocker is handled with `vouch review --refresh` or by lowering
`gate_severity`.

Claude cannot ack: the `PreToolUse` hook denies any Bash command that runs `vouch ack`.
The user acks from a terminal or with `! vouch ack`, which is not a hooked tool call.

## Gate

Evaluated in order:

| State | Result |
|---|---|
| Gate disabled, or not a git repo with an origin | allow |
| No `rules.md` for the repo | allow |
| `--pre-push` with only tags and deletions | allow |
| Key cannot be computed | refuse: the error, and `git remote set-head origin --auto` |
| Head tree equals merge-base tree (empty diff) | allow |
| Review for the key: findings at or above `gate_severity` | refuse: list them, fix and commit |
| Review for the key: other findings, no ack | refuse: list them, `show these to the user, then they run: vouch ack` |
| Review for the key: no findings, or acked | allow |
| No review; lock for the key held | refuse: `review <key> running for <dur>, retry when done` |
| No review; `failed/<key>` exists | refuse: `review <key> failed, see <log>` |
| No review | refuse: `no review: run vouch review` |

With `--pre-push` the rows from the key down are evaluated for each pushed sha. An
archived review decides on its own, so a running `--refresh` or an old failure
marker never hides it. A successful detached review clears `failed/<key>`.

## 4. Missing gitnexus

The preflight error for a missing `gitnexus` becomes
`gitnexus not found on PATH: install it (npm i -g gitnexus) or set gitnexus_bin in <home>/config.toml`.
No search of package-manager bin directories.

## 5. Structured logs

Every vouch process (review, background review, gate, hook, ack, post) writes JSON
lines with the stdlib `log/slog` JSON handler to one append-only file,
`~/.vouch/logs/vouch.jsonl`. Each line is self-describing, so `jq` can filter one
review's whole story out of interleaved runs:

```
{"time":"...","level":"INFO","msg":"step done","cmd":"review","pid":4121,
 "repo":"github.com/tunedev/vouch","key":"3f9c1a2b7d0e-a1b2c3d4e5f6","slug":"branch-vouch-engine",
 "kind":"branch","head_sha":"0cab559...","review_id":"2026-10-02T101500.000-branch-vouch-engine-0cab559",
 "step":"index","duration_ms":81234}
```

**Namespacing.** Attributes accumulate as they become known and are carried on the
`context.Context`, not in structs:

| Known after | Attributes added |
|---|---|
| process start | `cmd`, `pid`, `version` |
| repo identified | `repo` |
| target resolved | `kind`, `slug`, `head_sha`, `key` (from the checkout) |
| mirror prepared | `base_sha`, `merge_base`, `key` (from the mirror) |
| review started | `review_id`, `reviewer` |

A small `logx` package provides `logx.With(ctx, attrs...) context.Context` and a
`slog.Handler` wrapper that adds the context's attributes to every record; a key the
context already carries takes the new value. The
composition root installs it with `slog.SetDefault`; code logs with
`slog.InfoContext(ctx, ...)`. No logger is threaded through ports or step structs.

**What is logged:**

| Where | Level | Event |
|---|---|---|
| `RunReview` | INFO | each step start and done, with `step`, `duration_ms`; cache hit or miss |
| `RunReview` | ERROR | step failure, with `step`, `error`, `class` (`transient` / `fail_fast`) |
| reviewer retry | WARN | `attempt`, `error` |
| `run.Cmd` | DEBUG | every external command: `argv`, `dir`, `duration_ms`, `exit` |
| `run.Cmd` | WARN | non-zero exit or timeout: the above plus the stderr tail (2 KB) |
| gate | INFO | the gate table row that decided, `allow`, with `repo`, `rev` and `key` once known |
| hook | INFO | `event`, matched command kind (`push`, `pr_create`, `commit`, `ack`), `dir`, decision |
| background | INFO | outcome (started, running, reviewed, not opted in, snapshot failed), detached PID, waiting for repo, head moved; detached runs carry `key` |

Human output on stdout and stderr is unchanged; logs never go to the terminal.
Prompts, diffs and review bodies are not logged (they are archived already). Secrets
are not logged: argv never carries tokens, since `gh` and the reviewers read their
own credential stores.

**Background runs** also redirect the detached process's raw stdout and stderr to
`~/.vouch/logs/<key>.log`, which catches panics and anything written outside slog.
The `failed/<key>` marker points at the log.

**Config:** `log_level` (default `info`), overridable with `VOUCH_LOG_LEVEL`. No
rotation: one review is tens of lines; revisit if the file becomes a problem.

## 6. README

Rewrite `README.md` for vouch: what it does, install (`make install`,
`vouch install-hook`, `vouch install-hook --git`), opting a repo in (`rules.md`), the
commands, the commit-review-ack-push flow, where the archive and logs live, and two
`jq` one-liners for reading a review's logs. Remove the prcheck content.

## Error handling

| Failure | Behaviour |
|---|---|
| Background review fails | `failed/<key>` plus log; gate refuses with the log path |
| Detached run dies | the kernel releases its flock; the next launch proceeds |
| Global `core.hooksPath` already set elsewhere | install refuses, names the current value |
| Hook stdin not valid JSON | `vouch hook` allows (exit 0), as today |

## Testing

Extend the end-to-end suite (`cmd/vouch/e2e_test.go`, throwaway repos, fake CLIs):

- amend with a message change only: second `vouch review` is a cache hit; changing a
  line is a miss;
- gate rows: not opted in, running, failed, no review, blocking, unacked, acked;
- `ack` then amend with the same tree: gate still allows;
- with `core.hooksPath` pointed at the installed directory (set through
  `GIT_CONFIG_GLOBAL` to a temp file): a commit creates a lock and then a review;
  an existing `.git/hooks/pre-commit` still runs; `pre-push` refuses with no review;
- `vouch hook`: `PostToolUse` on `git commit` starts a background review only when
  the git hook does not cover the repo; `PreToolUse` denies `vouch ack`.

- logs: a background review's lines all carry its `key` and `review_id`; a forced
  reviewer failure logs a step ERROR with `class`; a failing fake command logs the
  stderr tail.

## Decisions not taken

- **A Claude `SessionStart` hook that installs per-repo git hooks**: it covers only
  repos Claude has opened, and it rewrites repos without asking.
- **Blocking `pre-commit` review**: it would review uncommitted code, cannot be reused
  by tree, and would stall every commit for minutes.
- **Claude `async` hooks for the background review**: a detached process outlives the
  session and has no hook timeout.
- **Searching pnpm/npm global bin directories for `gitnexus`**: `gitnexus_bin` already
  exists; guessing paths hides misconfiguration.
- **Logger in ports or step structs**: every signature would grow a logger, and the
  review attributes are only known mid-run; context attributes keep them out.
- **Per-review log files only**: interleaved runs (gate during a background review)
  would need correlating by hand; one stream filtered by `key` does not.
- **`ack --force` over blockers**: `--refresh` and `gate_severity` already cover the
  false-positive case.
