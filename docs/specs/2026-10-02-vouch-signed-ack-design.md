# vouch: signed acks and a remote merge gate

In a repo that opts in, an ack is a signature only a person can produce, and the gate
that cannot be switched off from the laptop lives on the forge. Every other repo keeps
today's behaviour. Claude runs as the same Unix user as the person,
so nothing that user can write is trusted: not `~/.vouch`, not the vouch binary, not the
local hooks. Local hooks remain early warnings.

## Scope

| # | Change |
|---|---|
| 1 | Signer: a `vouchack` system user signs acks; `vouch ack` reaches it through `sudo` with the person's password |
| 2 | Publishing acks as PR comments; a remote check verifies them before merge |
| 3 | Credential separation and `vouch doctor` |
| 4 | Gitea as a second forge behind a `Forge` port |
| 5 | Signer key rotation |
| 6 | Per-repo mode: `standard` (default, today's behaviour) or `signed` (opt-in, sections 1-5) |

Out of scope: multiple signers; `vouch post` and PR-target reviews on Gitea; the Gitea
instance and its Actions runner (provided by `infra/`).

## Threat model

The agent can do anything the person's Unix user can, including run any command,
write any file in `$HOME`, unset environment variables and read the `gh` keyring
token. It cannot type the person's password, read files only another user can read,
or act on the forge beyond what its forge credential allows.

The design holds when: the signing key is readable only by `vouchack`; the sudoers
rule requires a password on every use; no forge credential on the machine can change
branch protection, rulesets or CODEOWNERS-protected files without review.

Residual: the person's browser session lives under the same user. An agent reading
browser cookies is not defended against.

## Per-repo mode

| | `standard` (default) | `signed` (opt-in) |
|---|---|---|
| Ack | `vouch ack` writes `ack.json` beside the review | `vouchack` signer behind the person's password |
| Agent acking | Claude `PreToolUse` denial (guardrail) | the signer; the denial stays as a courtesy |
| Local gate trusts | `ack.json` | verified signatures only |
| Remote merge check | none | required `vouch` check |
| Commit review, push gate, opt-in by `rules.md` | unchanged | unchanged |

- A repo with no mode setting is `standard`; nothing changes for it.
- `vouch secure`, run in a repo, opts it in: it requires the signer to be set up,
  writes `mode = "signed"` to the repo's `repo.toml`, and performs `init-remote`
  (section 2). It prints the forge settings the person must apply.
- The mode lives in `~/.vouch/repos/<host>/<owner>/<repo>/repo.toml`, which the agent
  can edit. Flipping it back weakens only the local early warning: the remote check is
  configured on the forge. `vouch doctor` reports a repo whose default branch carries
  the vouch workflow while its local mode is `standard`.
- Machine setup (`sudo vouch setup-signer`) is needed once, before the first repo goes
  `signed`.
- The global git hooks are unchanged: installed machine-wide, inert until a repo has
  `rules.md`.

Sections 1-5 apply to `signed` repos only.

## 1. Signer

### Setup

`sudo vouch setup-signer`:

- creates system user `vouchack` (no login shell, no home);
- creates `/var/lib/vouch/` owned by `vouchack`, mode 0755, containing
  `signing_key` (0600), `signing_key.pub` (0644) and `acks/` (0755);
- copies the running binary to `/usr/local/lib/vouch/vouch-sign`, owned by root, 0755;
- writes `/etc/sudoers.d/vouch` (validated with `visudo -cf` before install):

  ```
  Defaults!/usr/local/lib/vouch/vouch-sign timestamp_timeout=0
  <user> ALL=(vouchack) /usr/local/lib/vouch/vouch-sign sign
  ```

- is idempotent: rerunning changes nothing that is already in place, except refreshing
  the signer binary copy.

### Statement

```json
{"v":1,"repo":"github.com/acme/widget","key":"<12>-<12>","head_tree":"<40>",
 "base_tree":"<40>","review_id":"...","signed_at":"RFC3339"}
```

Signed with `ssh-keygen -Y sign -f signing_key -n vouch-ack`. The namespace binds the
signature to this use.

### `vouch ack`

1. Loads the review for the current key (or the given id) and prints its findings.
2. Refuses if any finding is at or above `gate_severity`.
3. Runs `sudo -u vouchack /usr/local/lib/vouch/vouch-sign sign` with the statement on
   stdin. `sudo` prompts on the terminal; without a terminal the call fails.
4. `vouch-sign sign` (running as `vouchack`) validates the statement's shape and
   field formats, signs it, writes `acks/<review_id>.json` and `.sig`, and prints the
   signature on stdout.
5. Publishes the ack (section 2).

Clean reviews are signed too: a merge always carries one human ack.

### Local gate (signed repos)

The gate reads `/var/lib/vouch/acks/`, finds statements whose `key` and `repo` match,
and verifies each with `ssh-keygen -Y verify` against `signing_key.pub`. `ack.json`
under `~/.vouch` is no longer read. A refusal for a missing ack says: run `vouch ack`
in your terminal. The Claude `PreToolUse` denial of `vouch ack` stays as a courtesy;
an attempt would fail at the password prompt regardless.

## 2. Publishing and the remote check

### Publishing

After signing, `vouch ack` finds the PR for the current branch through the forge and
posts a comment:

```
<!-- vouch-ack -->
<statement JSON>
<armored SSH signature>
```

With no open PR, the ack stays in `/var/lib/vouch/acks/`; `vouch ack --publish`
posts it once the PR exists. Copies or extra comments by anyone are harmless: only a
valid signature counts.

### The check

`vouch init-remote` (also run by `vouch secure`) writes, in the repo:

- `.github/workflows/vouch.yml` (also read by Gitea Actions);
- `.github/vouch/allowed_signers` with the line
  `vouch namespaces="vouch-ack" <signing_key.pub>`;
- a CODEOWNERS entry assigning `.github/vouch/**` and `.github/workflows/vouch.yml` to
  the person.

The workflow:

- triggers on `pull_request_target` (opened, synchronize, reopened) and `issue_comment`
  (created, on PRs);
- checks out the base branch for the script and `allowed_signers`, and fetches the PR
  head as data only; it never runs PR code;
- computes the key: `mb=$(git merge-base base head)`, then `head^{tree}` and
  `mb^{tree}`, 12 characters each;
- lists the PR's comments through the forge API with the job token, keeps those
  starting with `<!-- vouch-ack -->`, and for each: parses the statement, requires
  matching `repo` and `key`, and runs
  `ssh-keygen -Y verify -f allowed_signers -I vouch -n vouch-ack -s <sig>`;
- reports the status check `vouch`: success if any statement verifies, failure
  otherwise, naming the key it looked for.

The script is plain shell plus `git`, `ssh-keygen` and `jq`; no third-party actions,
no vouch binary in CI.

### Enforcement

On the default branch, the person configures (README gives exact steps):

- GitHub: a ruleset requiring the `vouch` check and CODEOWNERS review, with no bypass
  actors.
- Gitea: branch protection requiring the `vouch` status check and approval from the
  person for protected files.

A same-tree amend keeps the key, so the existing ack still satisfies the check. A code
change or a rebase onto a newer base needs a new ack.

## 3. Credentials and `vouch doctor`

No admin-capable forge credential is stored on the machine.

- GitHub: `gh` is logged in with a fine-grained token (Contents read/write, Pull
  requests read/write, Workflows read; no Administration). Admin actions happen in the
  web UI.
- Gitea: the agent uses its own Gitea user, a write collaborator without admin. The
  person's admin account is used only in the browser.

`vouch doctor`, run in a repo, prints one line per check with PASS, WARN or FAIL and
the fix:

- signer: `vouchack` exists; `signing_key.pub` readable; `/var/lib/vouch/acks` not
  writable by the current user; sudoers rule present;
- repo: `allowed_signers` on the default branch matches the local `signing_key.pub`;
- repo: the workflow exists on the default branch;
- repo: a ruleset or branch protection requires `vouch` with no bypass;
- credential: the active forge token cannot administer the repo (FAIL otherwise);
- local: global `core.hooksPath` is vouch's; the repo has opted in;
- acks: local acks signed by a key other than the current one (after rotation);
- mode: the repo's local mode, and a WARN when the default branch carries the vouch
  workflow but the local mode is `standard`.

## 4. Gitea as a second forge

`ports.Publisher` grows into `ports.Forge`, the core's view of a code host:

- find the open PR for a branch;
- post a PR comment;
- read repo permissions for the active credential;
- read branch protection / rulesets for the default branch;
- read a file from the default branch.

Adapters: GitHub (existing `gh` adapter, extended) and Gitea (`net/http` against the
Gitea API, timeout from config). The adapter is chosen by the remote's host:
`github.com` is GitHub; a host under `[forges."<host>"]` in `config.toml` with
`kind = "gitea"` and `api_url` is Gitea. The Gitea token comes from `VOUCH_GITEA_TOKEN`
or `token_file` in that table; it is never logged.

## 5. Key rotation

`sudo vouch setup-signer --rotate`:

- renames `signing_key.pub` to `signing_key.pub.<YYYYMMDD>` and generates a new pair;
- prints the new `allowed_signers` line.

The person commits the new line in each repo through a PR they approve. From then on,
acks signed with the old key verify neither locally nor remotely; open PRs need a new
`vouch ack`. The same procedure handles a suspected key compromise. `vouch doctor`
flags repos whose `allowed_signers` does not match the current key.

## Error handling

| Failure | Behaviour |
|---|---|
| Signer not set up | `vouch ack` fails with: run `sudo vouch setup-signer` |
| `sudo` fails (no terminal, wrong password) | `vouch ack` fails; nothing written or posted |
| `vouch-sign` rejects the statement | fails with the field that was wrong |
| Publish fails | ack is kept locally; error says to run `vouch ack --publish` |
| `ssh-keygen` missing | `doctor` FAIL; gate refuses with the install hint |
| Forge API error in `doctor` | that line is WARN with the error; other checks still run |

Every forge call carries a timeout from config.

## Testing

- Signer: unit tests of statement validation; an e2e test of sign and verify using a
  temporary key and running `vouch-sign` without `sudo` (the `sudo` hop is covered by
  `doctor` and the manual acceptance run).
- Modes: a repo with no setting behaves exactly as today (existing e2e suite passes
  unchanged); `vouch secure` without the signer fails with the setup hint; a `signed`
  repo ignores `ack.json`.
- Local gate: a signed ack for the key allows; a statement with a tampered key, a
  signature by another key, or an `ack.json` written directly all refuse.
- Workflow script: run against a throwaway repo with a fake comments file standing in
  for the API (the script reads comments through one function that tests replace):
  valid ack passes; wrong key, wrong repo, forged signature and no comment fail.
- Gitea adapter: `httptest` server for each port operation.
- `doctor`: fake forge returning admin and non-admin permissions.
- Manual acceptance (person): `setup-signer`, `init-remote` on a test repo, ruleset,
  ack, merge blocked before the ack and allowed after; repeat on Gitea.

## Decisions not taken

- **Ack secured by a TTY prompt**: `script` fakes a terminal; same-user input is
  indistinguishable.
- **Claude Code sandbox as the boundary**: enforces writes only while enabled and only
  for Bash; it does not protect the binary, config or hooks.
- **Root-owned local policy (gate config, binary, hooks)**: still bypassed by
  `git push --no-verify`; the remote check is the boundary instead.
- **Acks as git refs or notes**: pushes to non-branch refs trigger no workflow, so the
  check could not re-run when an ack lands; PR comments do.
- **Commit status set by vouch**: anyone with the person's token can set a status;
  the check must verify the signature itself.
- **Multiple signers**: one person signs today.
- **Signed mode as the default**: it needs root setup and forge configuration per repo;
  repos opt in when they need the guarantee.
- **Per-repo git hook installs**: the global hooks are already inert until a repo has
  `rules.md`.
