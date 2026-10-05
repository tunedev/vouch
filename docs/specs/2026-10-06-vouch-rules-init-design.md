# vouch: drafting and amending review rules

A repo opts in to vouch by having `rules.md`. Writing it by hand is the barrier, and so
is changing it when a rule turns out wrong. vouch drafts both with the configured
reviewer, from what the repo already says about itself, and nothing gates until the
person has read and accepted the draft.

## Commands

```
vouch init                     draft rules.md for this repo
vouch rules amend "<intent>"   draft the smallest change to rules.md that expresses <intent>
vouch rules accept             activate the pending draft
vouch rules edit               open rules.md in $EDITOR
```

- `vouch init` refuses when the repo already has `rules.md`, naming `vouch rules amend`.
- `vouch rules amend` refuses when the repo has no `rules.md`, naming `vouch init`.
- `vouch rules accept` refuses when there is no pending draft.
- `vouch rules edit` refuses without `$EDITOR` or a terminal.

## Files

```
~/.vouch/repos/<host>/<owner>/<repo>/rules.md          active rules (opt-in marker)
~/.vouch/repos/<host>/<owner>/<repo>/rules.md.draft    pending draft
~/.vouch/repos/<host>/<owner>/<repo>/rules.raw.txt     reviewer output that failed the schema
```

A draft is never read by the gate or by reviews. Accepting renames it over `rules.md`
in one step.

## Flow

Init and amend share one use case, `app.DraftRules`, composed of steps injected from
`cmd/vouch/wire.go`:

```
resolve repo -> sync mirror -> build prompt -> reviewer (read-only, schema) -> write draft -> approve
```

1. **Resolve and sync.** The repo comes from the checkout's origin, as for a review.
   The mirror is synced to the checkout's HEAD with the existing `SyncMirror`, so the
   reviewer reads the code the person has.
2. **Prompt.**
   - Init: read `CLAUDE.md` and `AGENTS.md` files at any depth, the README, contributing
     docs, linter, formatter and CI configuration, and the test layout. The prompt names
     the repo's GitNexus alias so the reviewer can query module boundaries read-only. Write checkable rules,
     grouped by topic, each ending with `(source: <path>:<line>)`. Include nothing the
     repo does not state or clearly practise. At most 30 rules.
   - Amend: the current `rules.md` plus the person's intent. Return the whole new file,
     changing as little as possible, keeping every unrelated rule byte-identical.
3. **Reviewer.** The existing `Reviewer` port, run read-only in the mirror with the
   schema `{"markdown": string, "summary": string}`, both required, no other fields.
   Transient failures retry as reviews do.
4. **Draft.** `markdown` is written to `rules.md.draft`. An empty or whitespace-only
   `markdown` is refused. Output that fails the schema is written to `rules.raw.txt`
   and the command fails, naming that path.
5. **Approve**, supplied by the CLI adapter:
   - With a terminal and `$EDITOR`: print `summary`; for amend also print a unified
     diff of `rules.md` against the draft; open the draft in `$EDITOR`; then ask
     `Activate these rules? [y/N]`. `y` activates the draft. Any other answer keeps the
     draft and changes nothing else.
   - Without a terminal or `$EDITOR`: print `summary`, the draft path and
     `review it, then run in your terminal: vouch rules accept`, and exit 0 without
     activating.

`vouch rules accept` prints the draft, asks the same `[y/N]` question, and activates
on `y`. It requires a terminal; without one it fails with `run it in your terminal`.

Accepting rules is the person's decision, like acking: an amend can relax a rule. The
Claude `PreToolUse` hook denies `vouch rules accept` the same way it denies
`vouch ack`. Agents may run `vouch init` and `vouch rules amend`, which only ever
produce a draft. Like `ack.json`, `rules.md` is writable by the person's user, so this
is a guardrail for a cooperative agent, not a boundary.

Steps are logged under the repo with `cmd = init` or `cmd = rules` and the step names
above.

## Architecture

- `internal/core/app/rules.go`: `DraftRules(ctx, steps, dir, mode, intent)` where mode
  is init or amend, and `AcceptRules`. Core decides refusals (rules exist, no rules, no
  draft) and orchestration; it never touches the terminal.
- `internal/core/app/rulesprompt.go`: the two prompt builders, beside the review prompt.
- `internal/core/review`: the rules schema, embedded like the review schema.
- `internal/adapters/outbound/store`: `Draft`, `WriteDraft`, `AcceptDraft`,
  `WriteRaw` beside the existing `Rules`.
- `internal/adapters/inbound/hook`: `Classify` recognises `vouch rules accept` as an
  action the hook denies.
- `cmd/vouch`: the `init` and `rules` commands, and the approval step (editor, diff,
  prompt, or the no-terminal message). The diff comes from
  `git diff --no-index --no-color` between the two files.

## Error handling

| Failure | Behaviour |
|---|---|
| Not a git repo with an origin | fail with the reason |
| Rules exist (init) / no rules (amend) / no draft (accept) | fail naming the right command |
| Mirror sync fails | fail as a review does |
| Reviewer transient failure | retry per config, then fail |
| Output fails the schema | raw output to `rules.raw.txt`; fail naming it; no draft |
| Empty markdown | fail; no draft |
| Editor exits non-zero | keep the draft; fail with the editor's error |

## Testing

End-to-end with the fake reviewer, driven by a canned `{"markdown","summary"}` output:

- init without a terminal writes the draft, prints the accept hint, and the gate still
  treats the repo as not opted in;
- `rules accept` activates it after `y` on a terminal; the gate then gates; without a
  terminal it refuses;
- the Claude hook denies `vouch rules accept` and allows `vouch init` and
  `vouch rules amend`;
- init refuses when `rules.md` exists; amend refuses when it does not;
- amend with a scripted editor (`EDITOR` set to a script) and answer `n` keeps the draft
  and leaves `rules.md` unchanged; with `y` it activates and the printed diff shows the
  change;
- schema-violating output lands in `rules.raw.txt` and no draft is written;
- the init prompt sent to the reviewer contains the repo's `CLAUDE.md` content and asks
  for `(source: path:line)` citations.

## Decisions not taken

- **Activate immediately**: an AI-written policy would gate before anyone read it.
- **Re-review HEAD under a proposed rule**: useful, but a second reviewer run per
  amend; revisit when amend is in use.
- **Rules stored in the repo**: rules stay per machine, beside the archive, as today.
