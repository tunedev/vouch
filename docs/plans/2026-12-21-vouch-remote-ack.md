# vouch remote ack with a passkey Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** In a `signed` repo the person can ack a review from an enrolled iPad or Android passkey over Tailscale, and the gate's "needs your ack" refusal sends a Discord link to it.

**Architecture:** The passkey registry and every WebAuthn check live in the signer adapter (`internal/adapters/outbound/signer`) and run only inside the `vouch-sign` process as `vouchack`; the person-side `vouch ack-server` (new inbound adapter `internal/adapters/inbound/ackserver`) serves the page and passes posted responses to `vouch-sign` on stdin. Root-run `vouch passkey webhook|add|remove` manage enrollment and the signer's webhook. The core changes in two places only: `app.Ack` accepts a posted statement, and `app.Gate` calls an injected `NeedsAck` step on an unacked refusal in a signed repo.

**Tech Stack:** Go 1.27, `github.com/go-webauthn/webauthn` (`webauthn.New`, `CreateCredential`, `ValidateLogin`, `protocol.ParseCredentialCreationResponseBody`, `protocol.ParseCredentialRequestResponseBody`), `github.com/descope/virtualwebauthn` (tests only), stdlib `net/http`, `embed`, `syscall.Flock`, OpenSSH `ssh-keygen`, `sudo`, Tailscale CLI.

**Spec:** `docs/specs/2026-12-21-vouch-remote-ack-design.md` (builds on `docs/specs/2026-10-02-vouch-signed-ack-design.md`).

## Global Constraints

- Registry: `/var/lib/vouch/passkeys/` owned by `vouchack`, 0755, files 0644; `pending/` 0700. Files: `rp.json` `{"rp_id","origin"}`; `<credential-id>.json` (go-webauthn `Credential` plus `label`, `added_at`, `active`); `pending/<sha256(token)>` (expiry, label) moved to `pending/<sha256(token)>.used` (names the credential).
- Enrollment token: 32 random bytes, base64url; valid 10 minutes. URL `https://<rp_id>/enroll#<token>`.
- `sign-passkey` input `{"statement": <AckStatement JSON>, "assertion": <PublicKeyCredential JSON>}`. Decode with unknown fields refused, `Validate`, re-encode with `json.Marshal`; challenge = SHA-256 of the re-encoded bytes; `signed_at` within the last 10 minutes and at most 1 minute ahead; UP and UV required; only `active` credentials; sign count may not go backwards unless both are 0; registry flocked while the count updates.
- `passkey-enroll` input `{"token": "<base64url>", "response": <PublicKeyCredential JSON>}`. New credential written with `active: false`.
- Signer webhook `/var/lib/vouch/discord_webhook` (`vouchack`, 0600), written only by `sudo vouch passkey webhook` after the person confirms a test message. Person webhook `~/.vouch/discord_webhook` (0600) is used only by the gate.
- Discord message texts, exact: `passkey <label> added to vouch`; `<repo> review <id> acked with passkey <label>`; `<owner>/<repo> <branch>: review <id> needs your ack. <n> finding(s) below <gate_severity>.` followed by a newline and `https://<rp_id>/review/<id>` (no link line without `rp.json`).
- Timeouts: signer and root posts 10s; the gate's post 5s. A failed post never undoes an ack or changes the gate's answer, except at activation: a failed `passkey added` post leaves the credential inactive and `passkey add` exits 1.
- Sudoers gains: `<user> ALL=(vouchack) NOPASSWD: /usr/local/lib/vouch/vouch-sign sign-passkey, /usr/local/lib/vouch/vouch-sign passkey-enroll`. The `sign` rule and its `timestamp_timeout=0` stay.
- Passkey signer command: `sudo -n -u vouchack /usr/local/lib/vouch/vouch-sign`; `VOUCH_SIGNER_CMD` overrides it as it does the password one.
- Root-only commands (`passkey webhook|add|remove`) require euid 0 and run the agent-process check only when the signer dir is `/var/lib/vouch`; with `VOUCH_SIGNER_DIR` set they run unprivileged against that dir (tests).
- `ack_listen`: global `config.toml` key, default `127.0.0.1:8475`, must be a loopback `host:port`, checked at load.
- internal/core imports no adapter, `os` or `os/exec` (`internal/arch_test.go`). No emojis. Comments describe current behaviour only. `go vet ./... && go test -race ./...` green before every commit.

## Not in this plan

- **Publishing acks to the PR.** The spec says the ack is "published to the PR as `vouch ack` does"; `vouch ack` publishes nothing today (section 2 of the signed-ack spec was never built). The ack-server does exactly what `vouch ack` does.
- **`vouch doctor`.** It does not exist. Instead: `setup-signer` already rewrites the whole sudoers file on every run, so rerunning it adds the passkey line; `ack-server` turns a `sudo -n` refusal into "run: sudo /usr/local/bin/vouch setup-signer".

## Review Focus

1. Clock skew between the laptop and `signed_at`: the ack-server and signer share one clock, so a statement built at `/challenge` and acked 9 minutes later must pass, at 11 minutes must fail with a message saying to reload the page.
2. Time precision in re-encoding: `NewAckStatement` uses `at.UTC()` with nanoseconds; the bytes the ack-server hashes and the bytes the signer re-encodes must match exactly. Test with a time that has nanoseconds.
3. `Self.DNSName` from `tailscale status --json` ends with a dot; `rp.json` must not.
4. Two acks at once with a counter-bearing credential serialize on the registry flock: the higher count always signs, and the lower one signs only if it takes the lock first; taking it second, it is refused as "count went backwards".
5. A missing sudoers line makes `sudo -n` print "a password is required"; the page must show the setup-signer hint, not the raw sudo text.

---

### Task 1: Passkey registry and enrollment in the signer

**Files:**
- Create: `internal/adapters/outbound/signer/passkey.go` (registry, relying party, credential files, flock)
- Create: `internal/adapters/outbound/signer/enroll.go`
- Test: `internal/adapters/outbound/signer/passkey_test.go`
- Modify: `go.mod`, `go.sum`

**Interfaces:**
- Produces:
  - `type RP struct{ ID, Origin string }`; `func WriteRP(dir string, rp RP) error`; `func ReadRP(dir string) (RP, error)`.
  - `type Passkey struct{ webauthn.Credential; Label string; AddedAt time.Time; Active bool }` with `ID()` returning the base64url credential id.
  - `func NewEnrollment(dir, label string, now time.Time) (token string, err error)` (writes `pending/<sha256(token)>`).
  - `func Enroll(dir string, in io.Reader, now time.Time) (Passkey, error)` (the `passkey-enroll` body).
  - `type EnrollState struct{ Credentials []string; Raced bool }`; `func Enrollment(dir, token string) (EnrollState, error)`.
  - `func Activate(dir, id string) error`; `func Passkeys(dir string) ([]Passkey, error)`; `func RemovePasskey(dir, id string) error`; `func RemoveStaleInactive(dir string, now time.Time) error` (inactive and older than 10 minutes).
  - `func lockRegistry(dir string) (unlock func(), err error)` (exclusive flock on `passkeys/.lock`).

- [ ] **Step 1: Add dependencies.** `go get github.com/go-webauthn/webauthn@latest github.com/descope/virtualwebauthn@latest`.
- [ ] **Step 2: Write failing tests** with a virtualwebauthn relying party `{ID: "pc.tail.ts.net", Origin: "https://pc.tail.ts.net"}` and a test helper `attest(t, rp, token) []byte` that builds creation options with challenge = token and returns the `passkey-enroll` body:
  - `TestEnrollStoresAnInactivePasskey`: after `NewEnrollment(dir,"ipad",now)` and `Enroll`, `Passkeys` has one entry, `Label=="ipad"`, `Active==false`; `Enrollment(dir, token).Credentials` has its id.
  - `TestEnrollRefusesAnExpiredToken`: `Enroll` at `now+11m` fails; no passkey written.
  - `TestEnrollRefusesAnUnknownToken`.
  - `TestASecondEnrollMarksTheTokenRaced`: a second `Enroll` with the same token fails and `Enrollment(...).Raced` is true.
  - `TestEnrollRefusesWithoutUserVerification`: authenticator with `UserNotVerified: true` is refused.
  - `TestEnrollRefusesTheWrongOrigin`: an RP whose Origin is `https://evil.ts.net` is refused.
  - `TestRemoveStaleInactiveKeepsActiveAndFresh`.
- [ ] **Step 3: Run** `go test ./internal/adapters/outbound/signer/ -run 'Enroll|Stale'` - expect FAIL (undefined).
- [ ] **Step 4: Implement.** `webauthn.New(&webauthn.Config{RPID: rp.ID, RPDisplayName: "vouch", RPOrigins: []string{rp.Origin}})`; the WebAuthn user is a fixed single user (id `vouch`, name `vouch`); `CreateCredential` with `SessionData{Challenge: token, UserID: []byte("vouch"), UserVerification: protocol.VerificationRequired}`. Write files with `writeMode` (0644; `pending/` entries 0600 in a 0700 dir).
- [ ] **Step 5: Run** the same tests - expect PASS; then `go vet ./... && go test -race ./...`.
- [ ] **Step 6: Commit** `Passkey registry and enrollment in the signer`.

### Task 2: `sign-passkey` and the signer's Discord post

**Files:**
- Create: `internal/adapters/outbound/discord/discord.go`, `discord_test.go`
- Create: `internal/adapters/outbound/signer/assert.go`
- Test: `internal/adapters/outbound/signer/assert_test.go`
- Modify: `internal/adapters/outbound/signer/sign.go` (share the sign-and-write step)

**Interfaces:**
- Consumes: Task 1's registry functions, `ReadRP`, `lockRegistry`.
- Produces:
  - `func discord.Post(ctx context.Context, url, text string, timeout time.Duration) error` (POST `{"content": text}`; non-2xx is an error).
  - `func SignWithPasskey(ctx context.Context, dir string, in io.Reader, now time.Time, timeout time.Duration) (sig []byte, label string, err error)`.
  - `func signAndWrite(ctx context.Context, dir string, body []byte, st review.AckStatement, timeout time.Duration) ([]byte, error)`, used by `SignStatement` and `SignWithPasskey`.
  - `func PostSigner(ctx context.Context, dir, text string) error` (reads `discord_webhook` in dir; no file is an error `no signer webhook`).

- [ ] **Step 1: Write failing tests** with an enrolled and `Activate`d virtual credential and a helper `assertBody(t, st review.AckStatement, opts) []byte` that hashes `json.Marshal(st)` as the challenge:
  - `TestPasskeyAckVerifies`: `SignWithPasskey` returns a signature; `Signer{Dir: dir}.Verified(ctx, meta)` is true; `acks/<id>.passkey.json` names the credential and `ipad`. Use `signed_at` with nanoseconds (Review Focus 2).
  - `TestPasskeyAckRefusesAnotherStatement`: assertion made for statement A, body carries statement B: refused, no ack file.
  - `TestPasskeyAckRefusesAnInactivePasskey`.
  - `TestPasskeyAckRefusesAStaleStatement`: `signed_at` = now-11m refused; now-9m passes; now+2m refused (Review Focus 1).
  - `TestPasskeyAckRefusesWithoutUserVerification`.
  - `TestPasskeyAckRefusesACounterThatGoesBack`: credential counter 5 then 3 refused; 0 then 0 passes.
  - `TestTwoPasskeyAcksAtOnceKeepTheHigherCount`: two goroutines, counters 6 and 7 from the same credential; 7 always signs, 6 signs only if it takes the lock first, and the stored count ends at 7 (Review Focus 4).
  - `discord_test.go`: `TestPostSendsContent` against `httptest.Server`; `TestPostTimesOut` with a handler that sleeps past a 50ms timeout.
- [ ] **Step 2: Run** `go test ./internal/adapters/outbound/... -run 'PasskeyAck|Post'` - expect FAIL.
- [ ] **Step 3: Implement** per Global Constraints. `ValidateLogin` with `SessionData{Challenge: base64url(sha256), UserID: []byte("vouch"), AllowedCredentialIDs: <active ids>, UserVerification: protocol.VerificationRequired}`; check `UserPresent` and `UserVerified` flags on the result. Update the count under `lockRegistry`.
- [ ] **Step 4: Run** - expect PASS; then the whole suite.
- [ ] **Step 5: Commit** `Sign an ack with a passkey assertion`.

### Task 3: Commands: `vouch-sign` entries, `vouch passkey`, setup-signer

**Files:**
- Create: `cmd/vouch/passkey.go`
- Modify: `cmd/vouch/main.go` (dispatch before config load, like `sign` and `setup-signer`; usage text)
- Modify: `internal/adapters/outbound/signer/setup.go` (`Sudoers`, `ensureDirs`)
- Modify: `internal/adapters/outbound/signer/signer.go` (`PasskeyCmd`, `FromEnv`)
- Test: `cmd/vouch/e2e_test.go`, `internal/adapters/outbound/signer/setup_test.go`

**Interfaces:**
- Consumes: Tasks 1-2.
- Produces:
  - `vouch sign-passkey` (stdin as above; on success prints the signature, then calls `PostSigner` with `<repo> review <id> acked with passkey <label>`, reporting a failed post on stderr and still exiting 0).
  - `vouch passkey-enroll` (stdin `{token, response}`; prints the new credential id).
  - `vouch passkey webhook`, `vouch passkey add --label <name> [--rp-id <host>]`, `vouch passkey list`, `vouch passkey remove <id>`.
  - `Signer.PasskeyCmd []string` (default `sudo -n -u vouchack /usr/local/lib/vouch/vouch-sign`; `VOUCH_SIGNER_CMD` sets both).
  - `func agentProcesses(uid int) []string` reading `/proc/*/comm` and `cmdline` for `claude`, `foundry work`, `vouch review`.

- [ ] **Step 1: Write failing tests.**
  - `TestSudoersAllowsPasskeyCommandsWithoutPassword`: `Sudoers("tunedev")` contains the exact NOPASSWD line from Global Constraints and still the password `sign` line.
  - e2e with `w.signer()` and a fake Discord `httptest.Server`:
    - `TestPasskeyWebhookNeedsConfirmation`: stdin `<url>\nn\n` writes no `discord_webhook`; `<url>\ny\n` writes it 0600 and the server got one test message.
    - `TestPasskeyAddWithoutSignerWebhookRefuses`: exit 1, stderr names `sudo /usr/local/bin/vouch passkey webhook`.
    - `TestPasskeyAddActivatesAfterEnter`: start `vouch passkey add --label ipad --rp-id localhost` with a stdin pipe, read the URL from stdout, run `vouch passkey-enroll` with a virtual attestation for that token, write `\n`: exit 0, `passkey list` shows `ipad active`, the server got `passkey ipad added to vouch`.
    - `TestPasskeyAddRacedRemovesBoth`: two `passkey-enroll` runs for one token, then `\n`: exit 1 with `raced`, `passkey list` empty.
    - `TestPasskeyAddLeavesItInactiveWhenTheAnnouncementFails`: Discord server returns 500: exit 1, `passkey list` shows `ipad inactive`.
    - `TestPasskeyAddOnTailscaleStripsTheTrailingDot`: a fake `tailscale` on PATH prints `{"Self":{"DNSName":"pc.tail.ts.net."}}`; `rp.json` has `pc.tail.ts.net` (Review Focus 3).
    - `TestPasskeyRemovePrintsItsAcks`.
- [ ] **Step 2: Run** `go test ./cmd/vouch/ -run Passkey ./internal/adapters/outbound/signer/ -run Sudoers` - expect FAIL.
- [ ] **Step 3: Implement.** `passkey add`: refuse without signer webhook; when dir is the default, require euid 0 and refuse if `agentProcesses` is non-empty, naming them; `RemoveStaleInactive`; `WriteRP` on first use from `--rp-id` or `tailscale status --json`; `NewEnrollment`; print the URL and a QR (builder picks the library); read one line from stdin or stop at expiry; then `Enrollment`: one credential, post `passkey <label> added to vouch`, `Activate` only on success. `ensureDirs` adds `passkeys/` (0755) and `passkeys/pending/` (0700), owned by `vouchack`.
- [ ] **Step 4: Run** - expect PASS; whole suite.
- [ ] **Step 5: Commit** `Enroll, list and remove passkeys; the signer's webhook`.

### Task 4: `app.Ack` takes a posted statement; the passkey sign step

**Files:**
- Modify: `internal/core/app/ack.go`
- Modify: `internal/adapters/outbound/signer/signer.go` (`SignPasskey`)
- Modify: `cmd/vouch/main.go` (`cmdAck` passes nil), `cmd/vouch/wire.go`
- Test: `internal/core/app/ack_test.go` (create), `internal/adapters/outbound/signer/signer_test.go`

**Interfaces:**
- Produces:
  - `func Ack(ctx context.Context, s AckSteps, dir, id string, posted *review.AckStatement) (review.Review, error)`: when `posted` is non-nil and the repo is signed, refuse unless `*posted == review.NewAckStatement(rv.Meta, posted.SignedAt)`, and pass `*posted` to `Sign`; a standard repo with a posted statement is refused (`passkey acks are for signed repos`).
  - `func (s Signer) SignPasskey(assertion json.RawMessage) func(ctx context.Context, st review.AckStatement) error`: returns a `Sign` step that runs `PasskeyCmd sign-passkey` with `{statement, assertion}`; a stderr containing `a password is required` becomes `the passkey signer is not set up: run: sudo /usr/local/bin/vouch setup-signer` (Review Focus 5).

- [ ] **Step 1: Write failing tests:** `TestAckSignsThePostedStatementUnchanged` (fake `Sign` records its argument; equals posted, not `Now`); `TestAckRefusesAPostedStatementForAnotherReview`; `TestAckRefusesAPostedStatementInAStandardRepo`; `TestSignPasskeyExplainsAMissingSudoersLine` (fake cmd script prints `sudo: a password is required` and exits 1).
- [ ] **Step 2: Run** - expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** - expect PASS; whole suite (the `vouch ack` e2e tests must pass unchanged).
- [ ] **Step 5: Commit** `Ack a posted statement through the passkey signer`.

### Task 5: `vouch ack-server`

**Files:**
- Create: `internal/adapters/inbound/ackserver/server.go`, `page.html`, `page.js` (embedded)
- Create: `cmd/vouch/ackserver.go` (`cmdAckServer`, `cmdInstallAckServer`, the systemd user unit text)
- Modify: `internal/config/config.go` (`AckListen string \`toml:"ack_listen"\``, default, validation), `cmd/vouch/main.go`
- Test: `internal/adapters/inbound/ackserver/server_test.go`, `cmd/vouch/e2e_test.go`, `internal/config/config_test.go`

**Interfaces:**
- Consumes: `app.Ack` with posted statement (Task 4), `Signer.SignPasskey`, `signer.Passkeys`, `signer.ReadRP`, store listing.
- Produces: `func ackserver.New(d Deps) http.Handler`, with `Deps` holding `Pending func(ctx) ([]Item, error)`, `Load func(id string) (review.Review, error)`, `Challenge func(id string) (statement []byte, challenge []byte, creds []string, err error)`, `Ack func(ctx, id string, statement review.AckStatement, assertion json.RawMessage) error`, `Enroll func(ctx, body io.Reader) error`, `Now func() time.Time`. Routes as in the spec: `GET /`, `GET /review/{id}`, `POST /review/{id}/challenge`, `POST /review/{id}/ack`, `GET /enroll`, `POST /enroll`.

- [ ] **Step 1: Write failing tests.**
  - config: `TestAckListenDefaultsToLoopback`; `TestAckListenRefusesANonLoopbackAddress` (`0.0.0.0:8475` and `pc:8475` fail at load).
  - server (fake Deps): `TestPendingListsAckableAndBlockedSeparately` (a blocked review has no ack button); `TestChallengeIsTheHashOfTheStatementBytes`; `TestAckShowsTheSignerError`.
  - e2e `TestRemoteAckLetsThePushThrough`: signed repo, minor finding, enrolled active virtual passkey; start `vouch ack-server` on a free loopback port; POST challenge, build the assertion with virtualwebauthn from the returned challenge, POST ack: 200; then `vouch gate` exits 0; the fake Discord server got `acked with passkey ipad`.
  - e2e `TestRemoteAckIsRefusedForAStandardRepo`.
- [ ] **Step 2: Run** - expect FAIL.
- [ ] **Step 3: Implement.** Pending (ruling for the spec's "current review for an open branch's key"): for each repo under `~/.vouch/repos` in signed mode, the newest review per key from `store.List`, not `Verified`, newest first, at most 50. Clean reviews are ackable. The page calls `navigator.credentials.get({publicKey: {challenge, rpId, allowCredentials, userVerification: "required"}})` and `navigator.credentials.create` for `/enroll` with the token from `location.hash`. `install-ack-server` writes `~/.config/systemd/user/vouch-ack-server.service` (`ExecStart=%h/.local/bin/vouch ack-server`, `Restart=on-failure`) and runs `systemctl --user enable --now`.
- [ ] **Step 4: Run** - expect PASS; whole suite.
- [ ] **Step 5: Commit** `Serve the ack page for passkey acks over Tailscale`.

### Task 6: Gate's Discord message

**Files:**
- Modify: `internal/core/app/gate.go` (`GateSteps.NeedsAck`)
- Create: `cmd/vouch/notify.go` (the adapter: person webhook, `~/.vouch/notified/<id>`, link from `rp.json`)
- Modify: `cmd/vouch/wire.go`
- Test: `internal/core/app/gate_test.go`, `cmd/vouch/e2e_test.go`

**Interfaces:**
- Produces: `GateSteps.NeedsAck func(ctx context.Context, repo review.RepoID, rv review.Review, p review.Policy)`, called only for the `unacked` rule in a signed repo; nil never notifies.

- [ ] **Step 1: Write failing tests:** `TestGateAsksForAnAckOnceInASignedRepo` (core: called on unacked/signed; not on blocking, clean or standard); e2e `TestGateSendsTheAckLinkOnce` (two refused pushes, one Discord message with the exact text and link); `TestGateWithoutWebhookStaysQuiet`; `TestGatePostFailureKeepsTheRefusal` (server 500: exit 2 as before).
- [ ] **Step 2: Run** - expect FAIL.
- [ ] **Step 3: Implement.** The branch comes from the pushed ref in pre-push mode, else `git branch --show-current`.
- [ ] **Step 4: Run** - expect PASS; whole suite.
- [ ] **Step 5: Commit** `Send a Discord link when a signed push needs an ack`.

### Task 7: README and note

**Files:**
- Modify: `README.md` (a "Remote acks with a passkey" section after "Signed acks": the six setup steps from the spec; the command list; `ack_listen`; the new paths in "Where things live"; the accepted enrollment risk in one sentence)
- Modify: `NOTES.md` (what the pattern was, what surprised, what to do differently, what is still not understood)

- [ ] **Step 1: Write the README and NOTES.md sections.**
- [ ] **Step 2: Run** `go vet ./... && go test -race ./...` - expect PASS.
- [ ] **Step 3: Commit** `README and notes: remote acks with a passkey`.
