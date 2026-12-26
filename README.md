# vouch

Reviews a change set before it is pushed. GitNexus supplies graph evidence about what
the change touches, an LLM reviewer (Codex or Claude) reads the diff against the repo's
own rules, and every review is archived. A gate refuses pushes until the code being
pushed has a review that passes.

## Install

```
make install          # ~/.local/bin/vouch, plus root-owned /usr/local/bin/vouch (sudo)
vouch install-hook    # Claude Code hooks: gate pushes, review commits
```

To review on every commit and gate pushes from any terminal:

```
vouch install-hook --git   # sets the global core.hooksPath to ~/.vouch/githooks
```

`post-commit` and `post-merge` start a background review; `pre-push` gates every branch
being pushed (tags and deletions pass). Every hook then runs the repo's own
`.git/hooks/<name>` with the same arguments and stdin, so existing per-repo hooks keep
working. `reference-transaction` and `post-index-change` are the exception: they fire
once per ref and per index write, so they are not passed through, and a repo's own copies
of them do not run under the global hooks path. Repos that set their own
`core.hooksPath` (husky, lefthook) are not reached.

The Claude Code hooks gate `git push` and `gh pr create` on HEAD before they run, deny a
push that follows a commit in the same command, and start a background review after
Claude commits in a repo the git hooks do not reach.

Requires `git`, `gh` (logged in), `gitnexus`, and `codex` (logged in) or `claude`.
A tool outside `PATH` is set in `~/.vouch/config.toml` (for example `gitnexus_bin`).
With `reviewer = "claude"`, `claude_token_file` (or `VOUCH_CLAUDE_TOKEN_FILE`) names a file holding a
`claude setup-token` token for the reviewer to log in with. Use it where `CLAUDE_CODE_OAUTH_TOKEN` cannot
reach vouch, such as a vouch run from inside Claude Code's Bash tool, which removes that variable.
Unset, the reviewer uses vouch's environment and login.

## Uninstall

```
git config --global --unset core.hooksPath
```

and remove the two `vouch hook` entries (PreToolUse, PostToolUse) from
`~/.claude/settings.json`. While the git hooks are installed, `pre-push` fails closed:
a missing vouch binary or a broken config refuses every push.

## Opt a repo in

Draft the repo's review rules with the reviewer, read them, and activate them:

```
vouch init            # drafts from CLAUDE.md, AGENTS.md, README, lint and CI config; opens $EDITOR
vouch rules accept    # when init ran without a terminal: review the draft, then activate it here
```

Nothing gates until you activate the draft. The rules live at
`~/.vouch/repos/<host>/<owner>/<repo>/rules.md`; `vouch rules edit` opens them.
A repo without `rules.md` is never gated and never reviewed in the background.
A saved review is reused only while `rules.md` is unchanged: after a rules change the
next `vouch review` or commit reviews HEAD again under the new rules.

To change a rule, say what you want and review the proposed diff:

```
vouch rules amend "accept a base rollout commit that cites a merged qa1 canary with observed results"
```

Claude may run `vouch init` and `vouch rules amend`, which only produce drafts; its hook
refuses `vouch rules accept`, which is yours to run. That refusal is a guardrail for a
cooperative agent, not a boundary: `rules.md` is writable by your user.

## Commands

```
vouch review [target]   review and archive; target: PR number or URL, branch, base...head, local
  --background          review HEAD in a detached process; returns at once
  --refresh             review again even when the code has an archived review
  --reviewer codex|claude, --model <name>   override the config for this run
vouch post <id>         publish an archived review to its PR
  --await               wait up to post_wait for an open PR whose head is the reviewed commit
vouch ack [id]          acknowledge a review's findings; only you, never Claude
vouch gate              exit 0 if the code at HEAD has a review that passes (acked counts)
vouch gate --pre-push   the same for each sha in git's pre-push stdin
vouch init              draft rules.md for this repo with the reviewer
vouch rules accept      activate the pending draft (in your terminal)
vouch rules edit        open rules.md in $EDITOR
vouch rules amend "<intent>"   have the reviewer draft a change to rules.md
vouch list              archived reviews for this repo
vouch config            resolved config, and this repo's policy
vouch repo              this repo's gate policy and where each value comes from
vouch repo set <key> <value>   set gate_severity, ack_below, post_reviews or post_wait (only you)
vouch repo unset <key>  fall back to the global value
vouch install-hook [--git]   add the Claude Code hooks, or with --git the global git hooks
```

One review per repo runs at a time; a second waits for the first.

## How a review is identified

By `<head tree>-<merge-base tree>`, not by commit hash. An amend, squash or message
edit that leaves the code alone reuses the review; a rebase onto a newer default branch
does not. A review also records the hash of the `rules.md` it ran under, and `vouch review`
reuses it only while that hash matches. The gate judges the newest review for the key.
The merge-base is taken against the checkout's `origin/<default>`. When an opted-in repo
cannot compute it (no `origin/HEAD` and a default branch other than `main`), the gate
refuses and suggests `git remote set-head origin --auto`.

## Commit, review, ack, push

A commit or merge starts a background review. The gate allows code identical to the
default branch, and refuses a push while the review is
running, if it failed, or if it has findings at or above `gate_severity` (fix those).
Any other findings need `vouch ack` (`! vouch ack` inside Claude Code) after you have
read them; Claude's hook refuses to run `vouch ack` itself, a guardrail for a cooperative agent rather than a security boundary. An ack belongs to the
review, so it survives an amend that leaves the code unchanged.

A point that needs no code change but is worth watching is an observation, not a finding.
Observations never block and never need an ack. They show in the review, are posted with
it in repos with `post_reviews`, and are appended to the repo's `observations.md`. A later
review of the same branch does not repeat them.

### Per-repo policy

Each repo can override the global keys:

    vouch repo                              # show this repo's policy and where each value comes from
    vouch repo set gate_severity major      # findings at or above major block the push
    vouch repo set ack_below false          # findings below it pass without an ack
    vouch repo set post_reviews true        # after a push, post those findings to the PR as a vouch review
    vouch repo unset gate_severity          # back to the global value

The values live in `[repos."<host>/<owner>/<repo>"]` tables in `~/.vouch/config.toml`;
`vouch repo set` rewrites that file, keeping values but not comments. With `post_reviews`,
the git pre-push hook (`vouch install-hook --git`; Claude's hook never posts) starts `vouch post --await`, which waits up to `post_wait` (default 3m)
for an open PR whose head is the pushed commit, then posts one COMMENT review. Its output
goes to `~/.vouch/logs/post.log`.

Claude's hook refuses `vouch repo set` and `unset`, and any edit or shell write to files
under `~/.vouch`. Like the `vouch ack` refusal, this is a guardrail: rerun
`vouch install-hook` once so the hook also sees Claude's file tools.

## Signed acks (opt-in per repo)

By default an ack is `ack.json` beside the review, and Claude's hook refusing `vouch ack`
is a guardrail. A repo can opt in to signed acks, where an ack is a signature only you
can make. Setup runs as root, so it only runs from the root-owned `/usr/local/bin/vouch`
that `make install` writes.

```
sudo /usr/local/bin/vouch setup-signer   # once per machine: vouchack user, key, sudoers rule
vouch secure              # in the repo: switch it to signed acks
```

Once the signer is set up, `make install` reruns `setup-signer` to refresh the signer's
copy of the binary.

In a signed repo `vouch ack` shows the findings, then asks for your sudo password and
signs with a key only the `vouchack` user can read. Acks are refused while findings at
or above `gate_severity` remain. Run `vouch ack` in your own terminal: it needs a
password prompt. The local gate needs a verified signature for a review with findings,
and ignores `ack.json`; a clean review still passes locally without one. Sign clean
reviews too: the forge check needs a signature for every review.

The local gate is an early warning, not a boundary. You can bypass it by flipping `mode`
in `repo.toml`, setting `VOUCH_SIGNER_DIR` or `VOUCH_SIGNER_CMD`, running
`git push --no-verify`, editing or activating `rules.md`, or through your own `NOPASSWD`
or cached sudo. The forge check (Plan B) is the boundary. Rules sit outside the signed
boundary: a signature vouches for a review under whatever rules were active.

Rotating the key (also the response to a suspected compromise):

```
sudo /usr/local/bin/vouch setup-signer --rotate
```

Every old public key is kept as `/var/lib/vouch/signing_key.pub.<YYYYMMDDTHHMMSS>`. Acks signed with
the old key stop verifying; ack open work again.

## Remote acks with a passkey

In a signed repo you can ack from a phone or tablet. `vouch ack-server` serves a page over
Tailscale; the device signs the ack statement with a passkey, and the signer verifies the
passkey and signs. Needs Tailscale (HTTPS certificates on) on the laptop and each device.

```
tailscale serve --bg 8475                           # publish ack_listen on the tailnet
vouch install-ack-server                            # systemd user service
sudo /usr/local/bin/vouch setup-signer              # adds the passkey sudoers line and directories
sudo /usr/local/bin/vouch passkey webhook           # Discord webhook for the signer's announcements
sudo /usr/local/bin/vouch passkey add --label ipad  # open the printed link on the device
vouch secure                                        # in each repo that should require signed acks
```

For the gate, create a second webhook in a different channel and put it in
`~/.vouch/discord_webhook` (mode 600); a refused signed push posts
`https://<tailnet-name>/review/<id>` there once per review. Never reuse the signer's webhook:
agents can read `~/.vouch`, and a webhook URL lets them post as, rename or delete it.
`passkey webhook` refuses the gate's URL. Rerun
`sudo /usr/local/bin/vouch setup-signer` after upgrading: it adds the new sudoers line and
directories. The webhook is tested before it is saved, and `passkey add` activates a passkey
only after Discord announces it.

```
vouch passkey list                                       enrolled passkeys and the acks each made
sudo /usr/local/bin/vouch passkey add --label <name> [--rp-id <host>]
                                                         enroll a device (refuses while Claude runs as you)
sudo /usr/local/bin/vouch passkey remove <id>            delete a passkey; its acks still count
sudo /usr/local/bin/vouch passkey webhook                set the signer's Discord webhook
vouch ack-server                                         serve the ack page on ack_listen
vouch install-ack-server                                 run it as a systemd user service
```

`ack_listen` (global `config.toml`, default `127.0.0.1:8475`) must be a loopback `host:port`.

Accepted risk: code running as you during the 10-minute enrollment window can read the link
and enroll its own key, and the terminal still reports success. Enrollment needs your sudo
password at the laptop and is announced on Discord by root, so it is visible, not prevented.

## Where things live

```
~/.vouch/config.toml
~/.vouch/repos/<host>/<owner>/<repo>/rules.md
~/.vouch/repos/<host>/<owner>/<repo>/rules.md.draft  a drafted change awaiting vouch rules accept
~/.vouch/repos/<host>/<owner>/<repo>/rules.raw.txt   reviewer output that failed the rules schema
~/.vouch/repos/<host>/<owner>/<repo>/reviews/<id>/   review.md, review.json, prompt.md, meta.json
~/.vouch/repos/<host>/<owner>/<repo>/observations.md  running list of every review's observations
~/.vouch/logs/vouch.jsonl                            structured logs, one JSON object per line
~/.vouch/running/<key>.lock                          flock held while a background review runs; holds pid and start
~/.vouch/running/<host>__<owner>__<repo>.repo.lock   flock held while any review of the repo runs
~/.vouch/discord_webhook                             webhook for "needs your ack" links (mode 600)
~/.vouch/notified/<id>                               marker: that review's link was sent
~/.config/systemd/user/vouch-ack-server.service      the ack server's unit, written by vouch install-ack-server
/var/lib/vouch/passkeys/                             enrolled passkeys; pending/ holds enrollment tokens
/var/lib/vouch/discord_webhook                       the signer's webhook (root-set)
/var/lib/vouch/passkeys/rp.json                      rp_id and origin for passkeys
~/.vouch/failed/<key>                                a failed background review; holds its log path
~/.vouch/logs/<key>.log                              raw output of a background review
```

Everything one review did (its launch, every step after target resolution, and every
gate decision about it), and every warning:

```
jq -c 'select(.key=="<key>")' ~/.vouch/logs/vouch.jsonl
jq -c 'select(.level=="WARN" or .level=="ERROR")' ~/.vouch/logs/vouch.jsonl
```

Set `log_level = "debug"` (or `VOUCH_LOG_LEVEL=debug`) to log every external command.
