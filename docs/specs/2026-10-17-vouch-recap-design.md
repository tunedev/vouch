# vouch: the system recap

A line diff tells a reviewer which text moved, not what the change means. For every
review, vouch now also derives a system recap from the code: which primitives the change
composes, extends or adds, which new edges it draws between them, which contracts and
external dependencies it changes, and how big it is. A reviewer model then checks the
derived effects against the author's stated intent, and a mismatch heads the report.
vouch derives; the author only states. The recap is archived beside the review, printed by
`vouch review`, and in repos that opt in it is posted to the PR as one comment that vouch
updates in place.

The gate is untouched. The recap adds no finding lines, writes nothing new to the gate's
stderr, and changes no exit code.

## Inputs

| Input | Source | Required |
|---|---|---|
| Changed paths, line counts | `git diff --name-status` and `--numstat`, merge-base to head, in the mirror | yes |
| Symbols and edges at head | the mirror's GitNexus index (built today by `EnsureIndex`) | yes |
| Symbols and edges at merge-base | a second index of the merge-base (below) | yes |
| Primitives map | `docs/architecture/primitives.yaml` at head and at merge-base | no |
| Dependency manifests | `go.mod`, `package.json` at both ends | no |
| Stated intent | the PR body's "What and why" section; with no PR, the commit messages | no |

### The merge-base index

New edges, removed symbols and changed signatures need the graph before the change as
well as after it. vouch keeps a detached worktree of the mirror at
`~/.vouch/repos/<host>/<owner>/<repo>/mirror-base`, checks out the merge-base there, and
indexes it as `<owner>__<repo>__base` with the same `analyze --force --index-only` call
`EnsureIndex` uses. A stamp file `mirror-base/.vouch-tree` holds the tree it was built
at; when the merge-base tree matches the stamp, the index is reused. Successive reviews
against one default-branch commit therefore index the base once. The repo's review lock
already serialises reviews, so the two indexes are never built concurrently for one repo.

### Primitives map

The file shape is fixed:

```yaml
version: 1
groups: [{id, name}]
primitives: [{id, group, name, summary, code: [prefixes], docs: [paths]}]
invariants: [{id, summary, docs: [paths]}]
```

vouch validates it before use: `version` is 1, ids are unique within primitives, groups
and invariants, every `group` names a group, `summary` is at most 120 characters, and
`code` is non-empty. An invalid map at head is reported in the recap ("primitives map
invalid: <reason>") and the recap continues in no-map mode. vouch never edits the file.

Mapping a path:

1. Prefixes match on whole path segments: `internal/core` matches `internal/core/x.go`,
   not `internal/corex/y.go`. A trailing `/` is optional.
2. The longest matching prefix wins. Two primitives with the same prefix make the map
   invalid.
3. Paths present at head map against the head map. Deleted paths map against the
   merge-base map.
4. A path no prefix matches is unmapped.

### Stated intent

1. When the target has a PR number (a PR target, or a local target whose branch has a
   PR), vouch reads the PR body with `gh pr view <n> --json body`. The intent is the
   trimmed text under the `## ` or `### ` heading whose name, lowercased with a trailing
   `:` removed, is `what and why`, up to the next `## ` or `### ` heading. This is the
   rule foundry's `markdown.Sections` applies when it writes and checks the body. A body
   without that heading is used whole.
2. With no PR, the intent is the subject and body of each commit from merge-base to head,
   oldest first.
3. The intent is capped at 4,000 characters; the recap says when it was cut.
4. `intent.source` is `pr` (the What and why section), `pr-body` (the whole body),
   `commits` or `none`, and `intent.sha256` is the hash of the intent text.

## Derivation

Every step below is deterministic. Only the intent check, at the end, uses a model.

### 1. Items

vouch turns the change set into items. Each item has a stable id (`c1`, `e1`, `d1`, `f1`
for contract, edge, dependency and file items, numbered in path order), a kind, a
location (`path:line` on the new side, or the old side for a deletion), a primitive (or
none), and a one-line summary vouch writes from a template.

Symbols come from one cypher query per index over the changed files:

```
MATCH (n) WHERE n.filePath IN $files AND n.startLine IS NOT NULL
RETURN n.id, n.name, n.filePath, n.startLine, n.isExported, n.content
```

A symbol's signature is its `content` up to the first `{` at nesting depth zero (the
whole first line when there is none), with whitespace collapsed. Symbols pair across the
two indexes by `id`.

| Item | Rule | Kind |
|---|---|---|
| Exported symbol removed | id at base with `isExported`, absent at head | breaking |
| Exported signature changed | id at both ends, exported at either, signatures differ | breaking |
| Exported symbol added | id at head with `isExported`, absent at base | additive |
| Contract file changed | path matches `recap_contract_globs`; breaking when the diff removes a non-blank, non-comment line, else additive | breaking or additive |
| Dependency changed | a `require` line in `go.mod`, or a key under `dependencies`, `devDependencies` or `peerDependencies` in `package.json`, added, removed, or changed in version | dependency |
| Config changed | path matches `recap_config_globs` | config |
| Test changed | path matches `recap_test_globs` | test |
| New edge | below | internal |
| Anything else | an unexported symbol added, changed or removed, or a changed file with no symbol | internal |

A path takes the first matching row of test, contract, config, then the symbol rows.
Within one file, symbol items are listed separately; a file with only internal changes
collapses to one `f` item.

An item whose path matches `recap_sensitive_globs` also carries `security-sensitive`. It
is a flag, not a replacement kind: a removed exported function in `internal/auth/` is
breaking and security-sensitive. The seven kinds of the report are therefore additive,
breaking, internal, dependency, config, test, plus the security-sensitive flag.

Dependency items name the module and both versions. A removed module is `- old`, an added
one is `+ new`, and a change to a different major version is marked `major`. Other
manifests (Cargo, pip, Maven) are out of scope.

### 2. Edges

One cypher query per index returns the `CALLS` and `IMPORTS` relations whose source sits
in a changed file:

```
MATCH (a)-[r:CodeRelation]->(b)
WHERE a.filePath IN $files AND r.type IN ['CALLS', 'IMPORTS']
RETURN a.id, a.filePath, b.id, b.filePath, r.type
```

A new edge is a `(a.id, b.id, type)` present at head and absent at base. vouch keeps
only new edges that cross a boundary: between two primitives, or, with no map, between
two directories. Edges to nodes without a `filePath` (external packages) are dropped;
dependencies cover those. Edges collapse to one item per `(from, to)` pair, listing up
to three call sites. At most `recap_max_edges` edge items are kept; the rest are counted.

GitNexus's cypher command returns a markdown table. The adapter parses that table; a
query that fails or returns an unparsable table makes the recap partial (below), never
the review.

### 3. Primitive impact

For each primitive with a changed path, or reached by a new edge:

| Impact | Rule |
|---|---|
| `adds` | its id is in the head map and not in the merge-base map |
| `extends` | it owns a breaking or additive item, or a contract or config item |
| `composes` | otherwise: its code changed only internally, or it is only the target of a new edge |

A primitive that is only the target of a new edge shows `composes` with "called, not
changed". A primitive id in the merge-base map and absent at head is listed under "Map
changes" as removed.

The rollup is the highest impact present (`adds` > `extends` > `composes`), with risk
`high`, `medium` or `low`. With no map, there is no rollup; the report says "no
primitives map" and the risk line is omitted.

An invariant whose `docs` paths changed is listed under "Invariants touched". vouch does
not judge invariants from code.

### 4. Size

Changed lines are added plus deleted lines from `--numstat`, binary files counted as
zero. A change over `recap_large_lines` (default 400) is large. The size is in the report
header; a large change also carries the verdict prompt (below).

### 5. Partial recaps

A failed step (base index, cypher, manifest parse) is recorded in `errors` and its
section shows "unavailable: <reason>". The rest of the recap is still built. A recap
failure is logged and never fails the review: `RunReview` saves the review either way.

## The intent check

One reviewer call, separate from the code review, with its own prompt (`intent.md`,
embedded) and schema (`intent.schema.json`). It runs after the recap is built, through
the same `ports.Reviewer` and retry policy as the review. Its input is the stated intent
and the checked items: every item except `internal` and `test` ones, plus each primitive
with impact `adds` or `extends`. Internal and test items are not checked. No diff is
sent.

Output schema (all fields required):

```json
{
  "effect": "string: up to three sentences on what the change does, citing item ids",
  "matches":  [{"id": "c1", "quote": "exact words from the intent that state it"}],
  "unstated": [{"id": "d1", "note": "why this is not covered"}],
  "missing":  [{"claim": "words from the intent", "note": "why no item does this"}]
}
```

vouch validates the answer instead of trusting it:

1. An id that names no checked item is dropped and logged.
2. A match whose `quote`, whitespace-collapsed, is not a substring of the intent moves to
   `unstated` with the note "quote not found in the intent".
3. A checked item the answer leaves out goes to `unstated` with "not addressed by the
   checker".
4. An item in both lists counts as unstated.

Status:

| Status | When |
|---|---|
| `match` | `unstated` and `missing` are empty |
| `mismatch` | either is non-empty |
| `no-intent` | the intent is empty; nothing is sent to the reviewer |
| `nothing-to-check` | there are no checked items; nothing is sent |
| `unavailable` | the reviewer call failed or its output failed the schema |

The intent check is cached by `intent.sha256` in `recap.json`. When `vouch review` hits
an archived review, or `vouch post` runs, and the current intent hashes differently (the
PR was opened, or its body edited), vouch reruns only the intent check and rewrites the
`intent` section of `recap.json`. The derived items, keyed by the review's trees, are
never recomputed for an intent change.

A mismatch is not a finding. It heads the recap, is in the JSON, and is in the posted
comment; it does not enter `review.json`, the gate, or the gate's output.

## The report

### Markdown

`recap.md`, also the posted comment body. Sections without content are omitted, except
"Intent vs effect", which always shows its status.

````markdown
<!-- vouch:recap -->
## vouch system recap: github.com/tunedev/atlas pr42

**Rollup:** extends (medium risk). Head `abc1234`, merge-base `def5678`. 612 changed lines across 14 files (large).

### Intent vs effect

**Mismatch:** 1 effect not in the stated intent, 1 claim with no matching change.

Stated (PR "What and why"):
> Adds a retry budget to the model gateway so a slow provider degrades one feature.

Effect: The gateway gains a per-provider retry budget (c1, c2) and the scheduler now calls the gateway directly (e1).

| | Item | Note |
|---|---|---|
| matched | `c1` `gateway.Budget` added | "adds a retry budget" |
| not stated | `d1` `github.com/sony/gobreaker` added | the intent names retries, not a breaker library |
| not found | "so a slow provider degrades one feature" | no item isolates providers |

### Primitives

| Primitive | Group | Impact | Why |
|---|---|---|---|
| `model-gateway` | runtime | extends | `c1` exported `Budget` added, `c2` `Route` signature changed |
| `scheduler` | runtime | composes | internal changes, new edge `e1` |
| `tool-registry` | assistant | composes | called, not changed |

### New edges

| Id | From | To | Via |
|---|---|---|---|
| `e1` | `scheduler` | `model-gateway` | CALLS `Route` from `internal/scheduler/run.go:88` |

### Contract changes

| Id | Kind | Where | Change |
|---|---|---|---|
| `c1` | additive | `internal/gateway/budget.go:12` | exported `Budget` added |
| `c2` | breaking | `internal/gateway/route.go:30` | `Route(ctx, req)` became `Route(ctx, req, budget)` |

### Dependencies

| Id | Manifest | Module | Change |
|---|---|---|---|
| `d1` | `go.mod` | `github.com/sony/gobreaker` | + v1.0.0 |

### Other changes

3 config, 5 test, 4 internal items. Security-sensitive: `internal/auth/session.go` (`f3`).

### Unmapped paths

- `scripts/` (2 files)

### Diagram

```mermaid
flowchart LR
  scheduler["scheduler"]:::composes
  model_gateway["model-gateway"]:::extends
  scheduler -->|"e1 CALLS Route"| model_gateway
  classDef adds fill:#fde2e1,stroke:#c0392b
  classDef extends fill:#fff3cd,stroke:#b7791f
  classDef composes fill:#e8f4ea,stroke:#2f855a
```

Large change. React to this comment with thumbs up if this recap served you better than the diff, thumbs down if not.

<sub>Derived by vouch from the code at `abc1234`; the stated intent is only compared, never trusted.</sub>
````

Rules for the shape:

- Paths are listed one per line up to 10 unmapped paths; past that they group by
  top-level directory with counts.
- Every table row names its item id, so the effect sentence and the JSON can be
  cross-checked.
- The diagram is a `flowchart LR`: nodes are the primitives in the table (directories in
  no-map mode), arrows are the new edges, node classes are the impacts. vouch builds it
  from a template: node ids are the primitive id with every non-alphanumeric character
  replaced by `_`, labels are quoted, and edge labels contain only the item id, the
  relation and a symbol name with `"`, `|` and `;` removed. It is omitted when there are
  no new edges or more than `recap_max_nodes` nodes. A flowchart, because vouch knows the
  edges, not the order calls happen in.

### JSON

`recap.json` in the review directory, beside `review.json`:

```json
{
  "version": 1,
  "review_id": "2026-10-17T101500.000-pr42-abc1234",
  "head_sha": "abc1234...", "merge_base": "def5678...",
  "map": {"present": true, "valid": true, "error": ""},
  "size": {"files": 14, "added": 420, "deleted": 192, "changed": 612, "large": true},
  "rollup": "extends",
  "risk": "medium",
  "primitives": [{"id": "model-gateway", "group": "runtime", "impact": "extends", "items": ["c1", "c2"], "called_only": false}],
  "map_changes": {"added": [], "removed": []},
  "items": [
    {"id": "c2", "kind": "breaking", "sensitive": false, "path": "internal/gateway/route.go", "line": 30,
     "primitive": "model-gateway", "symbol": "Route", "summary": "`Route(ctx, req)` became `Route(ctx, req, budget)`",
     "before": "func Route(ctx context.Context, req Request) (Response, error)",
     "after":  "func Route(ctx context.Context, req Request, b Budget) (Response, error)"}
  ],
  "edges": [{"id": "e1", "from": "scheduler", "to": "model-gateway", "type": "CALLS", "sites": ["internal/scheduler/run.go:88"]}],
  "edges_dropped": 0,
  "unmapped": ["scripts/seed.sh", "scripts/dump.sh"],
  "invariants_touched": [],
  "intent": {
    "source": "pr", "sha256": "…", "truncated": false, "text": "…",
    "status": "mismatch", "effect": "…",
    "matches": [{"id": "c1", "quote": "adds a retry budget"}],
    "unstated": [{"id": "d1", "note": "…"}],
    "missing": [{"claim": "…", "note": "…"}],
    "reviewer": "claude", "model": "…"
  },
  "comment": {"id": 0, "url": ""},
  "errors": []
}
```

`recap.json` is written by `Save` with the rest of the review and rewritten in place for
an intent recheck and after a post. It is not part of the signed ack statement, which
covers the review, not the recap.

## Where it runs

### `vouch review`

`RunReview` gains a `recap` step after `facts` and an `intent` step after the review
saves. With `recap = false` for the repo both are skipped and no `recap.json` is written.

1. `recap`: ensure the merge-base index, derive the recap, and append its contract,
   edge and dependency tables to the graph facts in the reviewer's prompt, so the code
   reviewer sees them too.
2. `intent`: run the intent check and write `recap.json` and `recap.md`.
3. `vouch review` prints the review markdown, then `recap.md`, on stdout. Its stderr
   lines and exit codes are unchanged.

`vouch review --background` does the same in the detached child; its output goes to the
key's log as today.

### `vouch recap`

```
vouch recap [id]          print recap.md of review id, or of the archived review for HEAD
  --json                  print recap.json instead
vouch recap verdicts      the stage-1 table for this repo (below)
  --last N                the N most recent PRs with a posted recap (default 20)
```

`vouch recap` reads the archive only. A review with no `recap.json` (archived before this
change, or with `recap = false`) prints "no recap: run vouch review --refresh".

### Posting

A repo opts in with `post_recap = true`, set by `vouch repo set` like `post_reviews`.

1. The pre-push gate starts the detached poster when the push is allowed and the repo has
   `post_reviews` with findings to post, or `post_recap` with a `recap.json`. The start
   condition in `startPoster` widens to that; the gate's decision and exit code do not
   depend on it.
2. `vouch post --await` waits for the PR as today. On a match it posts the review (when
   `post_reviews` holds and it has findings not yet posted), then upserts the recap.
3. Upsert: if the intent hash changed, rerun the intent check. Then, when
   `recap.json` holds a comment id, `PATCH repos/{o}/{r}/issues/comments/{id}`; when it
   does not, or the PATCH returns 404, list the PR's issue comments, take the first whose
   body starts with `<!-- vouch:recap -->` and was written by the `gh` user, and PATCH
   it; with none, POST a new issue comment. Record the id and URL in `recap.json`.
4. Each push to the PR gets a new review, and its poster updates the same comment, so a
   PR carries one recap that always describes its current head.
5. `vouch post <id>` without `--await` posts the review as today and upserts the recap
   when `post_recap` holds.

The recap is an issue comment, not part of the vouch review: a PR review cannot be edited
after it is submitted, and the recap must follow the head. vouch never edits the PR body;
foundry owns it.

## The stage-1 gate signal

The roadmap's gate needs, on every PR over 400 changed lines, the human's answer to "did
the recap serve better than the diff". The answer is a reaction on the recap comment:
`+1` is yes, `-1` is no.

`vouch recap verdicts` lists, for the repo's most recent PRs with a posted recap:

```
PR    CHANGED  LARGE  INTENT     VERDICT
#57   612      yes    mismatch   yes
#56   88       no     match      -
#55   1040     yes    match      unrecorded
recap posted on 5 of the last 5 PRs; large PRs: 2, yes 1, no 0, unrecorded 1
```

- Only reactions by `recap_judge` count (default: the login `gh api user` returns). The
  latest of that user's `+1` and `-1` wins; no such reaction is `unrecorded`.
- Reactions are read with `gh api repos/{o}/{r}/issues/comments/{id}/reactions` when the
  command runs. Each answer read is written to `recap.json` as `verdict: {value, at}`, so
  a deleted comment does not erase a recorded answer.
- "recap posted on N of the last M PRs" counts PRs merged or open in the window that have
  an archived review, so the five-consecutive-PRs part of the gate is read from the same
  table.

## Config

```toml
recap                 = true          # derive a recap during review (repo-overridable)
post_recap            = false         # upsert the recap comment after a push (repo-overridable)
recap_large_lines     = 400           # changed lines above which a change is large (repo-overridable)
recap_max_edges       = 30            # edge items kept; the rest are counted
recap_max_nodes       = 15            # diagram omitted above this many nodes
recap_judge           = ""            # GitHub login whose reaction is the verdict; "" is the gh user
recap_contract_globs  = ["**/*.proto", "**/openapi*.yaml", "**/openapi*.json", "**/*.graphql", "**/*.schema.json"]
recap_config_globs    = ["**/*.toml", "**/*.yaml", "**/*.yml", "**/.env.example", "**/Dockerfile"]
recap_test_globs      = ["**/*_test.go", "**/testdata/**", "**/*.test.*", "**/*.spec.*"]
recap_sensitive_globs = ["**/auth/**", "**/*secret*", "**/*token*", "**/crypto/**", "**/sandbox/**", ".github/workflows/**"]
```

- `docs/architecture/primitives.yaml` is never treated as config; it is the map.
- `recap`, `post_recap` and `recap_large_lines` join the keys a repo table and
  `vouch repo set|unset` accept. `config.Policy` gains `Recap`, `PostRecap` and
  `LargeLines`.
- Globs use `path.Match` semantics per segment plus `**` for any number of segments,
  matched against repo-relative paths. A malformed glob, a non-positive limit, or an
  unknown key fails at startup like the existing keys.
- `vouch config` and `vouch repo` print the resolved values.

## Architecture

- `internal/core/recap`: pure code, no I/O. `Map` (parse, validate, `Owner(path)`),
  `Classify` (changed paths, symbol pairs, manifest pairs to items), `Edges` (head and
  base relation sets to new crossing edges), `Impact` and `Rollup`, `Intent` (section
  extraction, validation of the checker's answer, status), and `RenderMarkdown`,
  `RenderMermaid`. Types `Recap`, `Item`, `Edge`, `IntentCheck` with JSON tags.
- `internal/core/app/recap.go`: `RecapSteps` (funcs, like `ReviewSteps`): `BaseIndex`,
  `Symbols(alias, files)`, `Relations(alias, files)`, `ChangedFiles`, `Numstat`,
  `FileAt(rev, path)`, `Intent(target)`, `Reviewer`, `Save`. `BuildRecap` and
  `CheckIntent` compose them.
- `internal/core/app/post.go` and `await.go`: `UpsertRecap`, called after the review post;
  `AwaitPost` proceeds when either the review or the recap has something to post.
- `internal/adapters/outbound/gitnexus`: `Symbols`, `Relations` (cypher, markdown-table
  parse), `AnalyzeBase` (worktree, stamp, alias).
- `internal/adapters/outbound/gitx`: `NameStatus`, `Numstat`, `Show(rev, path)`,
  `CommitMessages(base, head)`, `WorktreeAt(dir, rev)`.
- `internal/adapters/outbound/github`: `PRBody`, `IssueComments`, `CreateComment`,
  `UpdateComment`, `Reactions`, `User`.
- `internal/adapters/outbound/store`: `recap.json` and `recap.md` in `Save`,
  `LoadRecap`, `SaveRecap`.
- `cmd/vouch`: the `recap` command, wiring of `RecapSteps`, new config keys.

No new port: the intent check uses the existing `ports.Reviewer`, and every other step is
a concrete adapter with no second implementation in sight. `review.Result`, its schema
and `review.json` are unchanged.

## Error handling

| Failure | Behaviour |
|---|---|
| Base index fails or times out | edges, removed symbols and signature changes "unavailable"; contract files, dependencies, config, size still reported |
| Cypher query fails or its table does not parse | that section "unavailable"; logged with the query name |
| `primitives.yaml` invalid at head | reason shown; no-map mode |
| Manifest does not parse | dependency section "unavailable: <manifest>: <reason>" |
| PR body lookup fails | intent falls back to commit messages; source `commits` |
| Intent check fails or fails its schema | status `unavailable`; raw output saved as `intent.raw.txt` |
| Comment upsert fails | logged; review post unaffected; `vouch post <id>` retries |
| Reactions lookup fails | that row shows `error`; other rows print |

None of these fail `vouch review`, change the gate's decision, or change an exit code.

## The foundry contract

`foundry ship` (adapter `internal/adapters/outbound/vouch` in foundry) runs `vouch review`
in the checkout, treats any non-zero exit as an error to classify, then runs
`vouch gate`. Exit 2 from the gate means findings: foundry reads the gate's stderr and
counts lines of the form `- <severity> <location>: ...`, where severity is one of
`blocker`, `critical`, `major`, `minor`, `nit` (case-insensitive); header and indented
lines are ignored. It reads no stdout.

The recap keeps that contract:

- `vouch gate` prints exactly what it prints today; no recap text reaches its stderr.
- `vouch review` exits as today; the recap and intent check cannot make it fail.
- The recap goes to `vouch review`'s stdout, which foundry ignores, and it contains no
  line that starts with `- ` followed by a severity word: list items in `recap.md` start
  with `- \``, and the renderer escapes any summary that would begin with a severity word.
- A mismatch is not a finding, so foundry's finding loop and round limits are unaffected.

foundry writes the PR body with the headings What and why, Touched, Risk, Verified,
Links. vouch reads What and why as the intent and writes nothing into the body.

## Acceptance tests

A fixture repo built by the test (`t.TempDir()`, `git init`, real `gitnexus analyze`, the
fake reviewer from the existing end-to-end tests):

```
docs/architecture/primitives.yaml   groups: core; primitives: store (internal/store/), api (internal/api/), clock (internal/clock/)
internal/store/store.go             exported Put(k, v string), unexported encode
internal/api/api.go                 exported Handle, calls store.Put
internal/clock/clock.go             exported Now
go.mod
```

| Case | Change | Expected recap |
|---|---|---|
| composes | `api.Handle` starts calling `clock.Now`; nothing exported changes | `api` composes, `clock` composes "called, not changed", one edge `api` to `clock`, rollup composes, risk low |
| extends | `store.Put` gains a parameter; `api.Handle` updated | item `breaking` on `store.Put` with before and after signatures; `store` extends; `api` composes; rollup extends |
| adds | new `internal/cache/cache.go` with exported `Get`, `primitives.yaml` gains `cache`, `api` calls it, `go.mod` gains a module | `cache` adds; edge `api` to `cache`; dependency item `+`; rollup adds, risk high |
| no map | the extends change in a copy without `primitives.yaml` | contract and dependency items present; edges between directories; no rollup; "no primitives map" |
| unmapped | `scripts/x.sh` added | listed under unmapped |
| intent mismatch | adds case, fake intent checker returns `d1` as matched with a quote absent from the intent | `d1` moves to unstated "quote not found in the intent"; status mismatch |
| intent omitted | checker answer leaves out `c1` | `c1` unstated "not addressed by the checker" |
| intent recheck | review cached, PR body changes | only the intent check reruns; `items` byte-identical |
| large | 401 changed lines | `large: true`; verdict prompt in markdown; 400 lines has neither |
| gate unchanged | any case, fake reviewer with one minor finding | `vouch gate` stderr and exit code identical with `recap = true` and `recap = false` |
| foundry parse | render every fixture's `recap.md` | foundry's `severityCounts` over it returns an empty map |
| upsert | fake `gh`: first post creates, second post with the stored id PATCHes, a 404 on PATCH finds the marker comment | exactly one recap comment per PR |
| verdicts | fake reactions: judge `+1` then `-1`, another user `+1` | verdict `no`; the other user ignored |
| partial | base index fails | recap written with `errors`, edges "unavailable"; review saved; exit 0 |

Unit tables in `internal/core/recap`: segment-wise longest-prefix mapping and the
duplicate-prefix error; signature extraction for Go and TypeScript `content`; the
classification precedence; mermaid id sanitising; intent-section extraction with `##`
and `###` headings, trailing colons and CRLF.

## Out of scope

- Data flows (taint, PDG). The recap reports call and import edges only.
- Manifests other than `go.mod` and `package.json`.
- Judging invariants from code; the recap lists invariants whose docs changed.
- Writing or proposing edits to `primitives.yaml`.
- Making a mismatch a gate finding.
- Before/after rendering of schema or API shapes beyond signature lines.
- Recaps for forges other than GitHub.
- Editing the PR body.

## Decisions for the reviewer

1. **A mismatch is report-only, not a finding.** Rejected: a `minor` finding anchored at
   the unstated item. Reviews are keyed by tree, so fixing a commit message or PR body
   reuses the archived review and the finding would stick; acks and signatures belong to
   the review, so rewriting its findings for an intent change breaks them; and foundry
   would loop on it. Revisit once the verdicts show the check's false-positive rate.
2. **Only unstated effects and unmatched claims count; internal and test items are not
   checked.** Rejected: checking every item, which makes every helper rename a mismatch.
3. **The intent check is its own reviewer call, with no diff.** Rejected: extending the
   review schema, which would change `review.json`, tie the check to the tree-keyed cache,
   and give the checker the diff to rationalise from.
4. **The model's answer is validated: quotes must appear in the intent, omitted items
   default to unstated.** Rejected: taking its lists as given.
5. **Index the merge-base for a real graph diff.** Rejected: inferring new edges from text
   in the old file, which is cheaper but guesses. The cost is a second index, reused while
   the merge-base tree is unchanged.
6. **`extends` is detected from exported symbols, signatures, contract files and config
   inside the primitive; no model decides impact.** Rejected: asking the reviewer to
   classify, which is the authoring-agent recap this design replaces.
7. **security-sensitive is a flag on an item, not a seventh exclusive kind.** Rejected: an
   exclusive kind, which would hide that a sensitive change is also breaking.
8. **Posted as one issue comment with a marker, updated per push.** Rejected: a section in
   the vouch review (reviews cannot be edited), and editing the PR body (foundry owns it).
9. **`post_recap` is its own opt-in, default off; deriving defaults on.** Rejected: tying
   the recap to `post_reviews`, which posts only when there are findings.
10. **The verdict is a thumbs-up or thumbs-down reaction by one judge on the recap
    comment.** Rejected: PR labels (need creating per repo, crowd the label list) and a
    local `vouch recap verdict` command (the judge reads the recap on GitHub).
11. **A flowchart built from a template, omitted past 15 nodes.** Rejected: a sequence
    diagram (vouch does not know call order) and a model-drawn diagram (unverifiable).
12. **No-map repos group by directory.** Rejected: skipping edges without a map.
13. **Globs are global config, not repo keys.** Rejected: repo-level globs, which can be
    added when a second repo needs different ones.
14. **The recap goes to `vouch review`'s stdout after the review.** Rejected: stderr, which
    would sit beside the lines foundry parses.

## Review focus

- The foundry contract section: confirm nothing the recap adds can reach `vouch gate`'s
  stderr or change an exit code, and that the `- <severity>` escape is enough.
- Decision 1: whether a report-only mismatch is strong enough for stage 1, given the gate
  measures usefulness and not enforcement.
- The `extends` rule: whether exported-symbol and signature changes plus contract and
  config files catch behaviour changes well enough, and what it misses (a changed default
  inside an unexported function reads as `composes`).
- The merge-base index cost on the largest repo vouch reviews, and whether the stamp reuse
  holds when the default branch moves often.
- Whether `recap_config_globs` defaults are too broad (every YAML file is config).
