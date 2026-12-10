# vouch observations

## Intent

Sometimes a reviewer raises a point that needs watching, not a code change. Examples: "the
10-minute check after the startup job finishes", or "a failed Run now goes back to its normal
time instead of retrying". vouch reports these points but never gates on them. Today they
arrive as `minor` findings. With `ack_below` on, each one needs `vouch ack`. Because they are
never fixed in code, every later review carries them forward again, so the user ends up acking
the same points over and over.

## Goals

- The reviewer reports points that need no code change as **observations**, separate from findings.
- Observations never block a commit or push, and never need an ack.
- Observations appear in the review output and in the PR post.
- A later review of the same branch does not repeat an observation already reported.
- Each repo keeps a running list of observations that outlives any single PR.

## Non-goals

- No triage workflow for the running list: no status, no closing, no dedup across branches.
- No change to severities, `gate_severity`, `ack_below`, or how acks are signed.

## Anti-goals

- A real defect filed as an observation to get past the gate. The reviewer prompt draws the line:
  if code should change, it is a finding.
- An observation that leaks into gate logic. The gate reads `findings` only.

## Approaches

1. **A separate `observations` list beside `findings` (chosen).** Gate, ack, and rules code stay
   untouched. The only new code is one schema field, one render section, and one append to the store.
2. A new `observation` severity below `nit`. Rejected: an observation is a different kind of
   thing, not a lower rank. Every severity comparison would have to exclude it, and
   `gate_severity = "observation"` would become a config value to reject.
3. A `kind` field on each finding. Rejected: every consumer of findings would have to filter on it.

## Design

- **Schema** (`review/schema.json`): a required `observations` array whose items have `path`,
  `line`, `body` and `evidence`, with no severity.
- **Result** (`review/finding.go`): `Observations []Observation` with `json:"observations"`.
  Archived reviews without the field still decode, with nil observations. `ParseResult`
  validates `path` and `line` the same way it does for findings.
- **Prompt** (`app/discipline.md`): "A point that needs no code change but is worth watching
  goes in `observations`, not `findings`. If code should change, it is a finding. Do not repeat
  an observation the previous review already reported."
- **Render** (`review/render.go`): an `### Observations` section after the findings. The
  "No findings." line stays tied to findings only.
- **Gate**: no change. The gate is the only place that blocks (push and PR creation; a commit
  only starts a review), and it reads `findings` alone, so an observation never blocks and never
  needs an ack.
- **Posting**: stays opted in per repo (`post_reviews`). `BuildPublication` (`app/post.go`)
  posts each observation the same way it posts a finding: inline when its line is in the diff,
  in the body otherwise, labeled **observation**. The checks that skip a review with nothing to
  post (`startPoster` in `app/gate.go`, `AwaitPost` in `app/await.go`) count findings and
  observations together.
- **Running list** (`store.Save`): when a review has observations, append them to
  `~/.vouch/repos/<repo>/observations.md` under a heading that gives the review id, the slug and
  the short head sha.

## Left to the builder

- The exact wording of the heading in `observations.md` and of the render section.
- Tests: a review with only observations passes the gate without an ack when `ack_below` is on;
  `Save` appends to `observations.md` and creates it on first use; a result without
  `observations` still decodes.
