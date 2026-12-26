# vouch: ack from a phone or tablet with a passkey

## Intent

The person wants to ack a review without being at the laptop, and still have the ack prove that they made
it. Today a signed ack needs the person's sudo password, typed on the laptop. This adds a second proof that
works from an iPad or an Android phone: a passkey, unlocked by Face ID or a fingerprint, whose private key
never leaves the device. A Discord message says when a review is waiting.

## Goals

- In a `signed` repo, a review can be acked from a device on the person's tailnet with a passkey.
- An agent running as the person's Unix user cannot make that ack: it cannot produce the passkey signature.
- The person approves one specific review: the passkey signs a challenge derived from that review's ack
  statement.
- A Discord message, with a link to the review, when the gate refuses a push for a missing ack.
- The gate, the statement, the SSH signature, publishing and the forge check stay as they are.

## Non-goals

- `standard` repos. Their ack is `ack.json`, which the agent can write, so a passkey would prove nothing;
  the page does not list them. `vouch secure` moves a repo to `signed`.
- Acking a review with findings at or above `gate_severity`: refused today, refused here.
- More than one person. Every enrolled passkey belongs to the one person.
- A public relay. The page is reachable only over the person's tailnet.

## Anti-goals

- A network-facing process that holds the signing key or the passkey registry.
- Any path where something on the laptop, without the person's device, produces an ack.

## Approaches

- **The signer verifies the passkey (chosen).** A plain `vouch ack-server`, running as the person, serves
  the page. The one-shot signer, running as `vouchack`, verifies the passkey assertion and then signs the
  statement as today. A compromised page server can withhold an ack, not forge one. Nothing long-running
  holds a secret.
- **A daemon running as `vouchack`** that serves the page, verifies and signs. Simpler to follow, but a
  network service holding the signing key puts far more inside the trust boundary.
- **Approve on GitHub from the phone.** Proves nothing: `gh` on the laptop is logged in as the person, and
  the agent can post as them.
- **A TOTP code.** Its secret would live on the laptop, and a code does not bind to one review.

## Threat model

As in the signed-ack spec: the agent can do anything the person's Unix user can. It cannot type the
person's password, read files only `vouchack` or root can read, or use the person's device.

Added assumptions:

- Each enrolled passkey's private key is held only by the person's device and needs user verification
  (Face ID, fingerprint or device PIN) for every use.
- Tailscale is the transport; it provides HTTPS with a real certificate for the laptop's `*.ts.net` name,
  which passkeys require. It is not a trust boundary: anything that reaches the page still needs the
  passkey.

Residual:

- **The page is served by the person's user, so the agent can change what it shows.** It could show
  review A while the device signs the statement for review B. The same holds today: `vouch ack` in the
  terminal is also code the person's user can replace. The signer limits the damage: it signs only a
  statement that passes `Validate` and is fresh, and every ack is published on its PR, where the person can
  see it.
- **Enrollment passes through the page server.** An agent running as the person during the enrollment
  window can read the token, enroll a key of its own and drop the device's response; the terminal then
  reports success. Platform passkeys offer no attestation, so the signer cannot tell the two apart. This is
  accepted, like the person's browser session in the signed-ack spec, and narrowed: enrollment is rare,
  needs the person's sudo password at the laptop, lasts at most 10 minutes, and accepts one credential, which
  stays inactive until the person activates it in that terminal. Every enrollment and every passkey ack is
  announced on Discord by root or by the signer, never by code running as the person, so an agent cannot
  suppress or relabel those messages (see Enrollment). Refusing to start while an agent runs guards against
  mistakes; it is not a control.

## Design

### Passkey registry

Under `/var/lib/vouch/passkeys/`, owned by `vouchack`, 0755, files 0644: public keys, credential ids and the
relying party are not secret, only their integrity matters, so anyone can read them and only `vouchack` can
write them. `pending/` is 0700.

- `rp.json`: `{"rp_id": "<laptop>.<tailnet>.ts.net", "origin": "https://<laptop>.<tailnet>.ts.net"}`.
- `<credential-id>.json`: the go-webauthn `Credential` (public key, sign count, flags, AAGUID), plus
  `label` and `added_at`.
- `pending/<sha256(token)>`: an enrollment in progress, holding its expiry and label. Using it moves it to
  `pending/<sha256(token)>.used`, which names the credential it created, so a second arrival for the same
  token is refused and the enrollment marked raced.

### Enrollment

`sudo /usr/local/bin/vouch passkey add --label <name>`, run at the laptop (root, through the root-owned
binary, like `setup-signer`):

1. Requires the signer to be set up, and refuses while any process of the person's user is Claude Code
   (`claude`), `foundry work` or `vouch review`, naming them: stop them and rerun. This catches an agent
   left running by mistake; a renamed or detached process passes it. With no
   `/var/lib/vouch/discord_webhook` it refuses, pointing at `sudo /usr/local/bin/vouch passkey webhook`. On first use it writes `rp.json` from `tailscale status --json`
   (`Self.DNSName`, trailing dot removed) and prints it; `--rp-id` overrides.
2. Creates 32 random bytes as the token, writes `pending/<sha256(token)>` with an expiry 10 minutes out,
   and prints `https://<rp_id>/enroll#<token>` and the same URL as a terminal QR code.
3. Waits until the person presses Enter, after the device says the passkey was saved, or until the token
   expires. A new credential is written inactive, and `sign-passkey` refuses inactive credentials, so
   nothing can ack during the window. On Enter, if exactly one credential arrived for the token, it prints
   the credential's id, label and AAGUID, posts `passkey <label> added to vouch` to the signer's
   webhook with a 10-second timeout, and only when that post succeeds activates the credential and exits
   0. A failed post leaves it inactive and exits 1, saying to rerun once Discord is reachable, so no
   passkey becomes able to ack unannounced. If none arrived it exits 1. Ending any other way (the token expires,
   Ctrl-C, a crash) leaves the credential inactive; the next `passkey add` removes inactive credentials
   older than 10 minutes before it starts. If more than one arrived, the
   enrollment was raced: it removes every credential for the token and exits 1 saying so. No ack exists
   to clean up, since none was active.

The device opens the URL. The page runs `navigator.credentials.create` with challenge = the token, the
`rp_id`, `userVerification: "required"`, `residentKey: "preferred"` and attestation `none`, and posts the
response. `vouch ack-server` passes it with the token to
`sudo -n -u vouchack /usr/local/lib/vouch/vouch-sign passkey-enroll` on stdin. The signer:

- refuses unless `pending/<sha256(token)>` exists and has not expired; on a `.used` record it marks the
  token raced, which `passkey add` reads, and refuses;
- verifies the response with go-webauthn's `CreateCredential` against `rp.json`, the token as the
  session challenge, and user verification required;
- writes `<credential-id>.json` with the label from the pending file and `active: false`, and moves the
  pending file to `.used`.

`sudo /usr/local/bin/vouch passkey webhook` asks for the Discord webhook URL at the terminal (never from a
file the person's user can write), posts a test message, and writes the URL to
`/var/lib/vouch/discord_webhook` (`vouchack`, 0600) only after the person confirms the message arrived in
their own channel. It refuses the URL in the invoking person's `~/.vouch/discord_webhook`, read as root before
dropping to `vouchack`. Root and the signer post only to this copy.

`vouch passkey list` reads the registry directly (labels, ids, `added_at`, whether each is active, and the acks each credential
made, from `acks/*.passkey.json`). `sudo /usr/local/bin/vouch passkey remove <id>` deletes a credential and
prints the acks it made. Removing a credential does not revoke those acks: the gate and the remote check
are unchanged, so an ack made before the removal still counts. Ack that work again if it is in doubt. The iPad and the Android phone are
enrolled separately: Apple and Google passkeys do not sync with each other.

### Signing with a passkey

`sudo -n -u vouchack /usr/local/lib/vouch/vouch-sign sign-passkey` reads
`{"statement": <AckStatement JSON>, "assertion": <PublicKeyCredential JSON>}` on stdin. It:

1. Decodes the statement into `review.AckStatement` with unknown fields refused, runs `Validate` as `sign`
   does, and re-encodes it with `json.Marshal`. Those re-encoded bytes are the statement from here on:
   hashed for the challenge, signed and written.
2. Requires `signed_at` within the last 10 minutes and at most 1 minute in the future.
3. Sets the challenge to SHA-256 over the re-encoded statement bytes.
4. Verifies with go-webauthn's `ValidateLogin`: a `SessionData` with that challenge, `rp_id` from
   `rp.json`, `UserVerification: required`, and every active credential allowed; a credential with `active: false` is
   refused. The origin must equal
   `rp.json`'s `origin`, and the UP and UV flags must be set.
5. Saves the credential's updated sign count. A count that goes backwards is refused unless both counts are
   0, since synced passkeys report 0.
6. Signs those bytes and writes the ack exactly as `sign` does, and also writes
   `acks/<review_id>.passkey.json` with the credential id, its label and the time. The published ack is
   unchanged and does not name the passkey.
7. Posts `<repo> review <id> acked with passkey <label>` to `/var/lib/vouch/discord_webhook` with a
   10-second timeout. A failed post is reported on stderr and does not undo the ack.

Replay is harmless: an assertion re-signs only the identical statement, and only within the 10-minute
window.

`setup-signer` adds one line to `/etc/sudoers.d/vouch`. Both `vouch-sign` commands it allows are useless
without a fresh enrollment token or an enrolled passkey's signature:

```
<user> ALL=(vouchack) NOPASSWD: /usr/local/lib/vouch/vouch-sign sign-passkey, /usr/local/lib/vouch/vouch-sign passkey-enroll
```

The `sign` rule keeps its password. The signed-ack spec's assumption "the sudoers rule requires a password
on every use" becomes: every sudoers rule requires the person's password, an active passkey's signature
verified by the signer, or an unexpired enrollment token created by root.

### `vouch ack-server`

A user-level process (`vouch ack-server`, with a systemd user unit installed by
`vouch install-ack-server`) listening on `ack_listen`, a global `config.toml` key (default `127.0.0.1:8475`), checked at startup as a
loopback `host:port`. The person runs
`tailscale serve --bg 8475` once to publish it on the laptop's tailnet name over HTTPS.

- `GET /`: reviews waiting for an ack, newest first. A review waits when its repo is `signed`, it is the
  current review for an open branch's key, it has no verified ack, and it has no findings at or above
  `gate_severity`. Reviews with blocking findings are listed separately, as "fix before acking", without an
  ack button.
- `GET /review/<id>`: the review as `vouch ack` shows it (findings, observations), plus the statement's
  repo, branch key and trees.
- `POST /review/<id>/challenge`: builds the statement with `NewAckStatement(meta, now)`, encodes it with
  `json.Marshal` (the same encoding the signer re-creates), and returns those bytes with their SHA-256 as
  the challenge and the active credential ids, read from the registry.
- The page runs `navigator.credentials.get` with that challenge, `userVerification: "required"`, and posts
  the assertion with the statement to `POST /review/<id>/ack`.
- `POST /review/<id>/ack` runs `app.Ack` for that review with the posted statement. `app.Ack` gains an
  optional statement: when given, `sign` checks it equals `NewAckStatement(rv.Meta, st.SignedAt)` and passes
  it to `Sign` unchanged, instead of building one with `Now`. `Sign` calls `vouch-sign sign-passkey` in
  place of the sudo prompt. Then the ack is published to the PR as `vouch ack` does. The page shows the result, or the signer's error.
- `GET /enroll` and `POST /enroll`: the enrollment page above.

The page is plain HTML and a small script, with no third-party assets. Anyone on the tailnet can read
pending reviews; only an enrolled passkey can ack one.

### Discord message

When the gate refuses a push in a `signed` repo for a missing ack, and the review has no findings at or
above `gate_severity`, vouch posts once per review id to the webhook in `~/.vouch/discord_webhook` (a
secret file, 0600, not in `config.toml`):

```
<owner>/<repo> <branch>: review <id> needs your ack. <n> finding(s) below <gate_severity>.
https://<rp_id>/review/<id>
```

`rp_id` comes from the world-readable `rp.json`; with no `rp.json` the message has no link.

It records the review id under `~/.vouch/notified/` so later refusals of the same review stay quiet. With
no webhook file, nothing is posted. The post has a 5-second timeout; a failed post is logged and never changes the gate's answer.

### What the person sets up

1. Install Tailscale on the laptop, the iPad and the Android phone, signed in to one tailnet; enable HTTPS
   certificates for the tailnet.
2. `tailscale serve --bg 8475` and `vouch install-ack-server`.
3. `sudo /usr/local/bin/vouch setup-signer` to add the sudoers line.
4. `sudo /usr/local/bin/vouch passkey webhook` with a webhook for the signer's announcements. Create a
   second webhook, in a different channel, for the gate's "needs your ack" messages and write it to
   `~/.vouch/discord_webhook`. That file is readable by agents running as the person, and a webhook URL
   lets its holder post as, rename or delete the webhook, so the signer's webhook is never reused there.
5. `sudo /usr/local/bin/vouch passkey add --label ipad`, open the link on the iPad; the same with
   `--label android`.
6. `vouch secure` in each repo that should require signed acks.

The README gets these steps, and lists `vouch ack-server`, `vouch install-ack-server`,
`vouch passkey webhook/add/list/remove`, `ack_listen`, and the new paths (`/var/lib/vouch/passkeys/`,
`/var/lib/vouch/discord_webhook`, `~/.vouch/discord_webhook`, `~/.vouch/notified/`). `vouch doctor` reports
enrolled passkeys with no signer webhook.

## Not built

| Left out | Revisit when |
|---|---|
| Passkey acks for `standard` repos | Never: use `vouch secure` |
| A relay reachable without Tailscale | Tailscale is unavailable on a device the person uses |
| Showing the statement on the device's own prompt | Platforms let a site show signed text in the passkey prompt |
| Verifying the device model through attestation | A platform passkey offers attestation the signer can check |

## Left to the builder

- The page's layout and wording, the QR code library, and the port default.
- How `ack-server` finds a review's branch and PR, reusing what `vouch post` and `vouch ack` already do.
- A flock on the registry while `sign-passkey` updates a sign count, so two acks at once never see a false
  "count went backwards".
- `setup-signer` and `vouch doctor` check for the passkey sudoers line, not just the file, so an install
  from before this change is updated or reported.
- Test seams: the signer's passkey checks take a clock and a registry directory; end-to-end tests use a
  software authenticator (for example `descope/virtualwebauthn`) to make real assertions.
