# vouch: per-repo gate policy and auto-posted reviews

Today every finding blocks a push until the person acks it, and only the person can ack,
so no push and no PR goes through without them. `gate_severity` decides only which
findings cannot be acked away, and it is global. This change lets each repo set the
severity that blocks, lets findings below it pass without an ack, and lets a repo opt in
to having those findings posted to its PR as a vouch review. Policy is set from the CLI
by the person, and the Claude hook keeps agents from changing it.

## Config

```toml
gate_severity = "blocker"          # global default, unchanged

[repos."github.com/tunedev/atlas"]
gate_severity = "major"            # findings at or above this block the push
ack_below     = false              # findings below gate_severity pass without an ack
post_reviews  = true               # post below-threshold findings to the PR after a push
post_wait     = "3m"               # how long the poster waits for the PR to reach the pushed sha
```

- Keys in a repo table override the global value of the same name. `ack_below`,
  `post_reviews` and `post_wait` also exist globally, with defaults `true`, `false`
  and `3m`, so a repo with no table behaves exactly as today.
- Table names are repo ids as `review.RepoID.String()` prints them.
- Validation at startup covers repo tables: an unknown key, a bad severity, a
  malformed repo id or a non-positive `post_wait` fails loudly, like an unknown global
  key does today.
- `config.Config` gains `Repos map[string]RepoPolicy` and a method
  `For(repo review.RepoID) Policy` returning the merged `GateSeverity`, `AckBelow`,
  `PostReviews` and `PostWait`. Gate, ack and post take a `Policy` value. They never read
  the global keys or the map.
- `vouch config`, run inside a repo, prints the effective policy for that repo after
  the global config.

## CLI

```
vouch repo                         print this repo's effective policy and where each value comes from
vouch repo set <key> <value>       set a key in this repo's table
vouch repo unset <key>             remove a key from this repo's table, falling back to the global value
```

- The repo comes from the current checkout's origin, as for a review. Outside a repo,
  or with no origin, the command fails with the reason.
- `<key>` is one of `gate_severity`, `ack_below`, `post_reviews`, `post_wait`. The value
  is validated with the same rules as startup before anything is written.
- The write decodes `~/.vouch/config.toml` (or `$VOUCH_HOME/config.toml`), changes the
  one key, encodes it, and renames a temp file over the original. Comments and layout are
  not preserved; values are. A missing file is created.
- `unset` of the last key removes the table.
- `vouch repo set` and `vouch repo unset` are the person's decision, like `vouch ack`.
  The Claude hook denies them. `vouch repo` with no subcommand is read-only and allowed.

## Gate

`judge` takes the repo's `Policy` in place of the bare severity:

1. Findings at or above `GateSeverity` refuse with rule `blocking`. Unchanged.
2. No findings allow with rule `clean`. Unchanged.
3. When `AckBelow` is false, the remaining findings allow with rule `below-threshold`.
4. Otherwise an ack allows with rule `acked`, and no ack refuses with rule `unacked`.
   Unchanged.

Failed, missing and running reviews refuse as today. `vouch ack` still works in every
repo; with `ack_below = false` it has no effect on the gate.

The decision log line names the rule, so a `below-threshold` pass is visible in
`~/.vouch/vouch.log`.

## Auto-post

A post needs the PR head to equal the reviewed sha, and the gate allows a push only after
the review finished, so the post must happen after the push lands. Git has no post-push
hook, so the pre-push gate starts a detached poster.

1. When `vouch gate --pre-push` allows a sha in a repo with `post_reviews = true`, and
   the sha's review has at least one finding and no `PostedURL`, it starts
   `vouch post --await <review-id>` detached. It uses the same detach mechanism as
   `vouch review --background`. Starting the poster never changes the gate's exit code;
   a failure to start is logged.
2. `vouch post --await <id>` loads the review and polls every 10s until `PostWait`
   expires. Each poll asks GitHub for open PRs whose head is the reviewed sha
   (`gh api repos/{owner}/{repo}/commits/{sha}/pulls`, filtered to open PRs with
   `head.sha` equal to the sha). The review's own `Meta.PR` is used when it is set and
   that PR's head matches.
3. On a match it posts through the existing `Post` path: one COMMENT review, findings on
   diff lines inline, the rest in the body, the body-only fallback on a 422. It records
   `PostedURL`.
4. If no PR matches before `PostWait`, or `gh` fails, it logs one line naming the review
   and the reason, and exits 0.

The polling waits for a `gh pr create` that follows a first push, as well as for GitHub
to register a push to an existing PR. A gate that allows a push has refused every
blocking finding, so every posted finding is below the threshold.

`vouch post <id>` without `--await` is unchanged.

## Guarding vouch's state from Claude

`vouch install-hook` registers the PreToolUse hook for
`Bash|Edit|Write|MultiEdit|NotebookEdit`. PostToolUse stays `Bash`. Running it again on
a settings file holding the old `Bash`-only entry replaces the matcher rather than
adding a second entry.

The hook denies:

- `Edit`, `Write`, `MultiEdit` and `NotebookEdit` whose target path, after resolving
  symlinks and `~`, is inside the vouch home: `config.toml`, `rules.md`, acks, reviews,
  everything under it;
- a Bash command that names the vouch home and writes to it: redirection (`>`, `>>`) or
  one of `tee`, `sed -i`, `mv`, `cp`, `rm`, `ln`, `truncate`, `install`, `chmod` with an
  operand inside it. Commands that only read it, such as `cat ~/.vouch/config.toml`, are
  allowed;
- `vouch repo set` and `vouch repo unset`.

The deny reason names the command the person can run instead (`vouch repo set ...`,
`vouch rules edit`). Like the existing refusals this is a guardrail for a cooperative
agent, not a boundary: an interpreter one-liner can still write the file. The README
says so beside the existing note.

## Architecture

- `internal/config`: `RepoPolicy` (pointer fields so an absent key is distinguishable
  from a false one), `Policy`, `For`, validation of repo tables, and `SetRepoKey` /
  `UnsetRepoKey` that rewrite the file.
- `internal/core/app/gate.go`: `judge` and `Gate` take a `Policy`. The pre-push path
  gets a `StartPoster func(ctx, reviewID string) error` step, called only when the policy
  says so.
- `internal/core/app/post.go`: `AwaitPost` that polls a `PRsForHead` step and then calls
  `Post`. Poll interval and wait come in as values, so tests run without sleeping.
- `internal/adapters/outbound/github`: `PRsForHead(ctx, repo, sha) ([]int, error)`.
- `internal/adapters/inbound/hook`: classification of `vouch repo set|unset`, file-tool
  targets, and write-shaped Bash commands against the vouch home; `Install` with the
  wider matcher and in-place upgrade.
- `cmd/vouch`: the `repo` command, `post --await`, wiring of `StartPoster` to the
  detached-process starter, and the effective policy in `vouch config`.

## Error handling

| Failure | Behaviour |
|---|---|
| Bad key or value in a repo table | fail at startup naming the table and key |
| `vouch repo set` with a bad key or value | fail before writing; file unchanged |
| `vouch repo` outside a repo or without origin | fail with the reason |
| Poster fails to start | log it; gate result unchanged |
| No PR reaches the sha within `post_wait` | log one line; exit 0 |
| `gh` missing or failing during the poll | log one line; exit 0 |
| Publish fails after a match | log the error; exit 1; review stays unposted, so `vouch post <id>` can retry |

## Testing

- `judge` table: blocking, clean, below-threshold with `ack_below = false`, acked and
  unacked with `ack_below = true`.
- Config: a repo table overrides only its keys; unknown key, bad severity and bad
  `post_wait` fail; `SetRepoKey` then load returns the new policy; `UnsetRepoKey` of the
  last key removes the table.
- `AwaitPost` with a fake `PRsForHead` that matches on the third poll posts once; one
  that never matches returns after the wait without posting; an already posted review is
  skipped.
- Hook: denies `Edit` of `~/.vouch/config.toml` and of a symlink into the vouch home,
  `echo x > ~/.vouch/config.toml`, `sed -i ... ~/.vouch/config.toml`, `vouch repo set`;
  allows `cat ~/.vouch/config.toml`, `vouch repo`, and `Edit` outside the vouch home.
  `Install` on a `Bash`-only settings file leaves one PreToolUse entry with the wider
  matcher.
- End to end, with the fake reviewer emitting a minor finding: in a repo with
  `gate_severity = "major"` and `ack_below = false`, `vouch gate --pre-push` exits 0 and
  starts the poster; with no repo table the same review is refused as `unacked`.

## Decisions not taken

- **Separate `repos.toml` written only by the CLI**: keeps hand edits to `config.toml`
  intact, but adds a file to read, guard and explain. One file until the rewrite proves
  annoying.
- **Policy in `rules.md` front matter**: would reuse `rules accept`, but mixes config
  into the reviewer's prompt.
- **Posting from the review's completion**: the PR head does not have the commit yet at
  that point, because the gate holds the push until the review finishes.
- **Posting only from Claude's PostToolUse**: pushes from a terminal would never post.
- **REQUEST_CHANGES reviews**: posts stay COMMENT; blocking findings never reach a PR.
- **Signed protection for config**: signed mode stays scoped to acks.
