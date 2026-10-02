# vouch

Reviews a change set before it is pushed. GitNexus supplies graph evidence about what
the change touches, an LLM reviewer (Codex or Claude) reads the diff against the repo's
own rules, and every review is archived. A gate refuses pushes until the code being
pushed has a review that passes.

## Install

```
make install          # builds ~/.local/bin/vouch
vouch install-hook    # Claude Code hooks: gate pushes, review commits
```

To review on every commit and gate pushes from any terminal:

```
vouch install-hook --git   # sets the global core.hooksPath to ~/.vouch/githooks
```

`post-commit` starts a background review; `pre-push` runs the gate. Every hook then
runs the repo's own `.git/hooks/<name>`, so existing per-repo hooks keep working.
Repos that set their own `core.hooksPath` (husky, lefthook) are not reached.

The Claude Code hooks gate `git push` and `gh pr create` before they run, and start a
background review after Claude commits in a repo the git hooks do not reach.

Requires `git`, `gh` (logged in), `gitnexus`, and `codex` (logged in) or `claude`.
A tool outside `PATH` is set in `~/.vouch/config.toml` (for example `gitnexus_bin`).

## Opt a repo in

Write its review rules to `~/.vouch/repos/<host>/<owner>/<repo>/rules.md`.
A repo without `rules.md` is never gated and never reviewed in the background.

## Commands

```
vouch review [target]   review and archive; target: PR number or URL, branch, base...head, local
vouch review --background   review HEAD in a detached process; returns at once
vouch post <id>         publish an archived review to its PR
vouch ack [id]          acknowledge a review's findings; only you, never Claude
vouch gate              exit 0 if the code at HEAD has a review that passes
vouch list              archived reviews for this repo
vouch config            resolved config
```

## How a review is identified

By `<head tree>-<merge-base tree>`, not by commit hash. An amend, squash or message
edit that leaves the code alone reuses the review; a rebase onto a newer default branch
does not.

## Commit, review, ack, push

A commit starts a background review. The gate refuses a push while the review is
running, if it failed, or if it has findings at or above `gate_severity` (fix those).
Any other findings need `vouch ack` (`! vouch ack` inside Claude Code) after you have
read them; Claude's hook refuses to run `vouch ack` itself, a guardrail for a cooperative agent rather than a security boundary. An ack belongs to the
review, so it survives an amend that leaves the code unchanged.

## Where things live

```
~/.vouch/config.toml
~/.vouch/repos/<host>/<owner>/<repo>/rules.md
~/.vouch/repos/<host>/<owner>/<repo>/reviews/<id>/   review.md, review.json, prompt.md, meta.json
~/.vouch/logs/vouch.jsonl                            structured logs, one JSON object per line
~/.vouch/running/<key>.lock                          flock held while a background review runs; holds pid and start
~/.vouch/failed/<key>                                a failed background review; holds its log path
~/.vouch/logs/<key>.log                              raw output of a background review
```

Everything one review did, and every warning:

```
jq -c 'select(.key=="<key>")' ~/.vouch/logs/vouch.jsonl
jq -c 'select(.level=="WARN" or .level=="ERROR")' ~/.vouch/logs/vouch.jsonl
```

Set `log_level = "debug"` (or `VOUCH_LOG_LEVEL=debug`) to log every external command.
