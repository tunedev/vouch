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
- Consider trimming the diff fed to the reviewer for very large PRs (this
  tool's only cap right now is on graph analysis, not on diff size) - PR 19's
  diff was manageable at ~1000 lines, but nothing stops a much larger PR from
  producing an oversized brief.

## Defect: a cache hit took 24-45s instead of being near-instant

`main()` ran `ensure_mirror` (git fetch), `ensure_index` (`gitnexus status`,
plus a re-index if stale), and `build_brief` (full diff plus
`detect-changes` and up to 5 `impact` calls) unconditionally, before ever
checking whether a cached review already existed for the resolved head SHA.
All of that work was thrown away the moment the cache-hit branch printed the
cached file instead. Measured on `tunedev/atlas` PR 19, each step in
isolation (mirror already fetched, index already up to date):

| Step | Time |
|---|---|
| `gh auth status` (in `check_deps`) | ~2.0s |
| `gh pr view` (`resolve_pr`) | ~1.2s |
| `git fetch` on the mirror (`ensure_mirror`) | ~1.1s |
| `gitnexus status` (`ensure_index`) | ~0.3s |
| `gitnexus detect-changes` | ~4.8s |
| `gitnexus impact` x5 (named-risk drill-down) | ~5s each, ~25s total |

The graph analysis in `build_brief` (`detect-changes` + up to 5 `impact`
calls) is the dominant cost, at roughly 30s of the ~45s a full cache-hit run
was measured at end to end - each `gitnexus` invocation pays its own Node
process startup plus a graph query, regardless of whether the symbol is real
code or a Markdown heading (see the other defect below). The fix moves the
cache check to immediately after `resolve_pr`, before `ensure_mirror`,
`ensure_index`, or `build_brief` run at all: a cache hit now only pays for
`check_deps` + `resolve_pr` (the `gh` calls needed to learn the head SHA) plus
a filesystem check.

Measured before/after on PR 19, same head SHA, `time` wall clock:
- Before (unmodified script): **45.0s** (`16.26s user 2.93s system 42% cpu
  45.026 total`).
- After: **2.27s** (`0.30s user 0.06s system 15% cpu 2.270 total`), byte-identical
  stdout to the full run that produced the cache.

The honest floor for a cache hit while online is the `gh` round trip needed
to resolve the head SHA (`gh auth status` + `gh pr view`), measured at ~2-3s
here - a cache hit cannot be faster than that and still be looking at the
real current head. `--offline` removes even that floor for when no network
call is acceptable at all: it skips `gh` entirely, reads `owner/repo` from the
local `origin` remote (no network - same convention as running the tool from
inside a checkout of the target repo), and prints the most recently modified
cached review for that PR number, naming the head SHA it used. Measured:
**0.039s** (`0.01s user 0.01s system 44% cpu 0.039 total`). The tradeoff
being made explicit: `--offline` can print a review for a SHA that is no
longer the PR's actual head, since it never checks.

## Defect: Markdown headings ate the named-risk drill-down budget

Confirmed with `gitnexus impact` output, not guessed. Requesting `impact` on
a real code symbol vs. a Markdown heading from the same PR:

```
// code symbol (cmd/atlas/main.go, buildRegistry)
"target": {
  "id": "Function:cmd/atlas/main.go:buildRegistry",
  "name": "buildRegistry",
  "type": "Function",
  "filePath": "cmd/atlas/main.go"
}

// Markdown heading (docs/notes/2026-09-24-epic-6.md)
"target": {
  "id": "Section:docs/notes/2026-09-24-epic-6.md:L3:What the pattern was",
  "name": "What the pattern was",
  "type": "",
  "filePath": "docs/notes/2026-09-24-epic-6.md"
}
```

A heading's node `id` is prefixed `Section:` (vs. `Function:`/etc. for code)
and its `type` field is empty (vs. a real kind for code). That is the ground
truth, but it only appears in the output of the exact `impact` call the
drill-down is trying to avoid wasting on headings - so it can't be used to
decide whether to make the call. The cheap proxy used instead is the file
extension already present in `detect-changes`' own text output (a heading's
`filePath` always ends in `.md` in this codebase, since that is the only
prose format GitNexus parses this way): `is_prose_file()` matches
`.md`/`.mdx`/`.markdown`/`.txt`/`.rst`/`.adoc` and needs no extra call.

`graph_facts()` now partitions `detect-changes`' changed-symbol lines into
code vs. prose by that extension check, drills into code symbols first (up
to the existing cap of 5), and reports the exclusion count explicitly (e.g.
"5 Markdown heading symbol(s) deprioritized ... and not drilled into"),
matching how the tool already reports its other caps. If every changed
symbol is prose (a documentation-only PR), the drill-down is skipped
entirely with an explicit "documentation-only" message instead of drilling
into headings (which are always graph-clean, `impactedCount: 0`, and add no
information) or silently printing nothing - the diff and PR description
still carry the review in that case.

Verified on real PRs:
- PR 19 (mixed code+docs): before the fix, the 5-symbol budget held 3 code
  symbols and 2 headings; after, all 5 slots that exist go to the 3 real code
  symbols (`buildRegistry`, `run`, `TestBuildRegistryRegistersTheJudgeTool`)
  and the brief states "5 Markdown heading symbol(s) deprioritized... and not
  drilled into".
- PR 10 (`docs/notes/2026-09-24-epic-3-closing.md` only, doc-only): all 8
  changed symbols `detect-changes` resolved were headings; the brief prints
  "No changed code symbols found in the graph... documentation-only... 8
  heading symbol(s) excluded" and spends zero `impact` calls on it.

## Increment: review key, commit trigger, ack (2026-10-02)

### Pattern

- Reviews are keyed by `<head tree>-<merge-base tree>`, not by commit SHA. A message-only amend or a rebase that leaves the trees alone reuses the archived review; the e2e cache-hit and amend tests make no reviewer call.
- A commit starts the review in a detached re-exec of `vouch review`. The child holds a `flock` on `running/<key>.lock` (fd passed via `ExtraFiles`); the kernel drops the lock when the child dies, so a crashed review cannot stay "running". Failures leave `failed/<key>` for `vouch gate` to report.
- `install-hook --git` sets a global `core.hooksPath` to `~/.vouch/githooks`. Every hook is a passthrough to the repo's own `.git/hooks/<name>` (args and stdin preserved, linked worktrees resolved); `post-commit` and `post-merge` also start a review, and `pre-push` first gates each pushed sha. `reference-transaction` and `post-index-change` are not installed: they fire per ref and per index write.
- One review per repo runs at a time: every run holds a blocking flock on `running/<host>__<owner>__<name>.repo.lock`, because the mirror is per repo.
- `logx.With` carries slog attributes (repo, slug, head, id) in the context, so every step of a review logs under the review it belongs to. Logs never carry prompts, diffs or review bodies.
- `vouch ack` is a user-only act; the Claude hook denies it. Pushing a review with findings requires it.

### What surprised me

- The first lock was a PID file. It had a remove/create race between a stale-lock sweep and a new launcher, and a gap between the launcher writing its own PID and the child taking over. Both disappear with a flock owned by the child; lock files are never deleted.
- The flock fd then leaked: fd 3 was inherited by the reviewer's own children, so an orphaned grandchild kept the key "running" forever. Marking it close-on-exec in the child fixed it (`TestOrphanedGrandchildDoesNotHoldTheLock`).
- The planned hook-name list for the global path missed server-side hooks (`pre-receive`, `update`, `post-receive`, and the p4 hooks). Under a global `core.hooksPath` a repo's own copies silently stop firing, so they are now passthroughs too.
- The ack guardrail cannot be a regex over the command text: a commit message mentioning "vouch ack" would be denied. It strips wrapper and keyword tokens and quotes per segment instead. It is a guardrail for a cooperative agent; `bash -c` and writing `ack.json` directly still get past it.
- Detached runs are cheap to verify end to end with fake reviewer binaries and real git.
- Git exports `GIT_DIR`, `GIT_INDEX_FILE` and other repo-local variables to hooks. In a linked worktree the detached review inherited them, and its mirror `fetch` and `checkout --detach` acted on the user's repo. Every child vouch runs now drops what `git rev-parse --local-env-vars` lists.

### What I would do differently

- Write the lock as a flock from the start. The controller replaced the PID file with a flock before Task 4's first fix round; the flock then needed two fix rounds, the fd 3 leak among them.
- Enumerate git's hook names from `githooks(5)` before writing the passthrough list, not from memory.
- Record a red phase for every task; Tasks 3 and 6 shipped without one.

### What I still do not understand

- flock semantics on network filesystems. `~/.vouch` is local here, so this is unverified.
- Whether `fsmonitor-watchman` needs a passthrough; it is excluded because git reads it via `core.fsmonitor`.
- Known gaps left open: `env FOO=1 vouch ack`, `sudo -u x vouch ack` and `if/while vouch ack` evade the ack guardrail; `pre-push` fails closed everywhere if the vouch binary disappears; a vouch path containing `'` breaks the generated scripts.

### Manual acceptance (pending)

Run in an opted-in repo, on a branch with changes against its default branch, after `make install` in `~/forge/vouch`, and paste the output here:

```
vouch install-hook --git
vouch install-hook
git commit --allow-empty -m "probe"   # starts a background review
vouch gate; echo "exit $?"            # expect: running
jq -c 'select(.cmd=="review" and .detached==true) | {msg, step, duration_ms}' ~/.vouch/logs/vouch.jsonl | tail
git commit --amend -m "probe reworded" && vouch review   # expect: archived review, no reviewer call
git reset --hard HEAD~1
```

## Defect: a GitNexus FTS hang blocked pushes for 40-70 minutes (2026-12-06)

Symptom: `vouch gate` refused blueprints pushes for 40-70 minutes at a time. From Dec 3 to Dec 6
the log holds 7 index steps that hit the 30 min `index_timeout`, and every one is followed by 1-4
more that fail after exactly 10 min with "Another gitnexus analyze ... is already refreshing this
index".

Two causes, each proven on a scratch copy of the blueprints mirror at 77cdc0c:

- The FTS build in GitNexus 1.6.12 / LadybugDB is unreliable on this repo. With FTS: 2 of 8 runs
  passed, 4 died silently or with `free(): invalid size`, and 2 spun at ~190% CPU after the graph
  load until killed. With `--skip-fts`: 18 of 18 passed in about 8s. Even the passing FTS runs record
  `capabilities.fts.status = build-failed`, and `detect-changes` and `impact` give identical output
  either way, so the reviewer never had FTS to lose.
- The timeout orphaned the analyzer. GitNexus respawns analyze as a child with a bigger heap and
  forwards only SIGINT/SIGTERM to it. `exec.CommandContext` cancels with SIGKILL to the parent pid
  alone, so the child was reparented to `systemd --user` and kept the kernel socket lock. Each later
  analyze waited 10 min for that lock and then failed.

Fix: `analyze --skip-fts`. `run.Cmd` starts every tool in its own process group and kills the
group at the deadline. `run.KillOnSignal` kills the live groups on SIGINT/SIGTERM/SIGHUP, because
a terminal's Ctrl-C no longer reaches them directly.

Surprises: a negative control looked like a pass because `syscall.Kill(getpid, sig)` is async, so
the handler went on to kill the groups before the signal landed. `ptrace_scope=1` blocks gdb on a
process the shell did not start, so phase evidence came from open files and CPU instead of stacks.

Still not understood: what LadybugDB is doing while it spins in the FTS build.

## Increment: remote acks with a passkey (2026-12-21)

### Pattern

- The signer, not the ack server, decides. The phone signs the exact statement bytes with a passkey (challenge = SHA-256 of the statement); `vouch-sign sign-passkey` runs as `vouchack`, checks the assertion against the enrolled active passkeys, then signs the statement with the existing key. `vouch ack-server` is a user-level page and holds no authority.
- Enrollment is a short-lived token: root's `passkey add` writes `pending/<sha256(token)>`, the device registers a credential against it, and the credential stays inactive until root's terminal activates it after Discord announces it. Discord posts come from root or the signer, never from code running as the person.
- The gate posts the review link once per review (`notified/<id>` written after a successful post); a failed post never changes the gate's answer.
- One core, two inbound surfaces: `app.Ack` takes an optional posted statement, so the terminal and the page share the same checks.

### What surprised me

- `webauthn.Credential` has its own `UnmarshalJSON`; embedded in `Passkey` it was promoted and silently dropped `label`, `added_at` and `active`. `Passkey` needs its own decoder.
- Root commands had to drop to `vouchack` before touching the signer dir, and read the webhook and confirmations from `/dev/tty`. Under sudo a pipe on stdin is not the person.
- Serving on a tailnet name made DNS rebinding a real question: the server refuses any Host that is not loopback or the `rp_id`.
- `http.ServeMux` unescapes `%2F` in wildcards, so `/review/..%2F..%2Fx` reached the handler as a path. The review id is checked as an id before any lookup.
- Two simultaneous acks cannot both pass: the sign-count rule refuses a count that does not rise, so the earlier assertion must win the lock. The registry flock prevents a lost update, not that refusal; a real device sends assertions one at a time.
- `CreateCredential` without `BeginRegistration` fails with "Invalid attestation format" until `CredParams` is set; the page must request the same algorithm list.

### What I would do differently

- Write the test for concurrent acks from the rule (the higher count signs, the lower may be refused) instead of "both succeed".
- Decide the root-command terminal handling up front instead of finding it in review.

### What I still do not understand

- How platform passkeys behave across devices that sync them: whether an iCloud or Google synced credential keeps a monotonic counter (many report 0), which makes the sign-count check inert for them.
- Whether `tailscale serve` keeps the same HTTPS name across a tailnet rename, which would invalidate every enrolled `rp_id`.
- Manual acceptance on a real iPad and Android phone has not been done; every test uses a software authenticator.
