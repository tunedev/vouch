# vouch signed acks, local half (Plan A) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A repo can opt in to `signed` mode, where `vouch ack` produces a signature only the person can make (a `vouchack` signer behind their sudo password) and the local gate trusts only verified signatures; every other repo keeps today's behaviour.

**Architecture:** The core learns a per-repo `review.Mode` and an `AckStatement` value; `Ack` and `Gate` take mode-dependent steps (`Sign`, `Verified`) injected from `cmd/vouch/wire.go`. A new outbound adapter `internal/adapters/outbound/signer` signs through a configurable command (`sudo -u vouchack /usr/local/lib/vouch/vouch-sign sign` in production) and verifies with `ssh-keygen -Y verify`. The same vouch binary serves the signer side as a hidden `sign` command and the root-run `setup-signer` command.

**Tech Stack:** Go 1.27 stdlib, `github.com/BurntSushi/toml`, OpenSSH `ssh-keygen` (`-Y sign`/`-Y verify`), `sudo`, `visudo`, `useradd`.

**Spec:** `docs/specs/2026-10-02-vouch-signed-ack-design.md` (this plan covers "Per-repo mode", section 1 and section 5; Plan B covers sections 2-4).

## Global Constraints

- Go 1.27; module `github.com/tunedev/vouch`; one binary `cmd/vouch`.
- A repo with no mode setting is `standard`; nothing changes for it. The existing e2e suite must pass unchanged in behaviour.
- Mode lives in `~/.vouch/repos/<host>/<owner>/<repo>/repo.toml` as `mode = "signed"`.
- Signer paths (production): `/var/lib/vouch/` (owned by `vouchack`, 0755) with `signing_key` (0600), `signing_key.pub` (0644), `allowed_signers`, `acks/` (0755); signer binary `/usr/local/lib/vouch/vouch-sign` (root, 0755); sudoers `/etc/sudoers.d/vouch`.
- Sudoers content:
  ```
  Defaults!/usr/local/lib/vouch/vouch-sign timestamp_timeout=0
  <user> ALL=(vouchack) /usr/local/lib/vouch/vouch-sign sign
  ```
- Statement JSON: `{"v":1,"repo":"<host>/<owner>/<name>","key":"<12>-<12>","head_tree":"<hex>","base_tree":"<hex>","review_id":"...","signed_at":"RFC3339"}`.
- Signature: `ssh-keygen -Y sign -f signing_key -n vouch-ack`; verify: `ssh-keygen -Y verify -f allowed_signers -I vouch -n vouch-ack -s <sig>` with statement on stdin. `allowed_signers` line: `vouch namespaces="vouch-ack" <signing_key.pub contents>`.
- In `signed` repos `vouch ack` refuses when any finding is at or above `gate_severity`; clean reviews are signed too.
- The local gate's rules are unchanged except where an ack comes from: `standard` reads `ack.json`, `signed` accepts only a verified signature.
- Test seams: env `VOUCH_SIGNER_DIR` (default `/var/lib/vouch`) and `VOUCH_SIGNER_CMD` (default `sudo -u vouchack /usr/local/lib/vouch/vouch-sign`, split on spaces). `sudo` resets the environment, so these never reach the production signer.
- internal/core imports no adapter, `os`, or `os/exec` (enforced by `internal/arch_test.go`).
- No emojis. Comments describe current behaviour only. `go test ./...` green before every commit.

## Review Focus

1. **Existing `repo.toml` rewritten by indexing**: `EnsureIndex` rewrites `repo.toml` wholesale; a `signed` repo must stay `signed` after a review. Pinned in Task 1 (`TestWriteIndexKeepsMode`).
2. **`ack.json` written directly in a `signed` repo** (what an agent would do): the gate must still refuse. Pinned in Task 3 (`TestSignedRepoIgnoresAckJSON`).
3. **A signature made by a different key** (e.g. an agent's own keypair) or for a different key: refused. Pinned in Task 2 (`TestVerifiedRejectsOtherKeyAndOtherReview`).
4. **Signer not set up when a repo is secured or acked**: fails with the `sudo vouch setup-signer` hint, writes nothing. Pinned in Task 3 (`TestSecureWithoutSignerFails`).
5. **Reviews archived before tree keys existed** (no `key`/`head_tree`): signing must fail with "run vouch review --refresh", not sign an empty statement. Pinned in Task 1 (`TestStatementValidate`).

---

## File Structure

```
internal/core/review/mode.go             NEW  Mode, ParseMode
internal/core/review/ack.go              NEW  AckStatement, NewAckStatement, Validate
internal/core/review/ack_test.go         NEW
internal/core/app/ack.go                 MOD  mode-aware: Record (standard) or Sign (signed)
internal/core/app/gate.go                MOD  acked() picks ack.json or Verified by mode
internal/adapters/outbound/store/store.go MOD RepoState.Mode, SetMode, WriteIndex (keeps Mode)
internal/adapters/outbound/signer/signer.go NEW Signer: Sign (via command), Verified (ssh-keygen)
internal/adapters/outbound/signer/sign.go   NEW SignStatement: the signer side (validate, sign, write)
internal/adapters/outbound/signer/setup.go  NEW setup/rotate rendering and root executor
cmd/vouch/main.go                        MOD  sign (pre-config), setup-signer, secure
cmd/vouch/wire.go                        MOD  mode/sign/verified steps; EnsureIndex uses WriteIndex
cmd/vouch/e2e_test.go                    MOD  signed-mode tests
README.md                                MOD  signed mode section
```

---

### Task 1: Domain types and repo mode in the store

**Files:**
- Create: `internal/core/review/mode.go`, `internal/core/review/ack.go`, `internal/core/review/ack_test.go`
- Modify: `internal/adapters/outbound/store/store.go`, `internal/adapters/outbound/store/store_test.go`, `cmd/vouch/wire.go` (EnsureIndex)

**Interfaces:**
- Produces:
  - `review.Mode` (`review.Standard = "standard"`, `review.Signed = "signed"`), `review.ParseMode(s string) Mode` (empty or unknown -> `Standard`)
  - `review.AckStatement{V int; Repo, Key, HeadTree, BaseTree, ReviewID string; SignedAt time.Time}` with JSON tags `v, repo, key, head_tree, base_tree, review_id, signed_at`
  - `review.NewAckStatement(m review.Meta, at time.Time) AckStatement`
  - `(review.AckStatement).Validate() error`
  - `store.RepoState.Mode string` (`toml:"mode,omitempty"`)
  - `(store.Store).Mode(r review.RepoID) review.Mode`
  - `(store.Store).SetMode(r review.RepoID, m review.Mode) error`
  - `(store.Store).WriteIndex(r review.RepoID, checkout, defaultBranch, indexPath, commit string) error` (keeps `Mode`)

- [ ] **Step 1: Write the failing domain tests**

`internal/core/review/ack_test.go`:

```go
package review

import (
	"strings"
	"testing"
	"time"
)

func meta() Meta {
	return Meta{ID: "2026-10-05T101500.000-local-feat-0cab559", Repo: RepoID{Host: "github.com", Owner: "acme", Name: "widget"},
		Key: "aaaaaaaaaaaa-bbbbbbbbbbbb", HeadTree: strings.Repeat("a", 40), BaseTree: strings.Repeat("b", 40)}
}

func TestStatementValidate(t *testing.T) {
	at := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	if err := NewAckStatement(meta(), at).Validate(); err != nil {
		t.Fatalf("valid statement rejected: %v", err)
	}
	legacy := meta()
	legacy.Key, legacy.HeadTree, legacy.BaseTree = "", "", ""
	if err := NewAckStatement(legacy, at).Validate(); err == nil || !strings.Contains(err.Error(), "vouch review --refresh") {
		t.Fatalf("a review without a tree key must ask for a refresh, got %v", err)
	}
	for name, mutate := range map[string]func(*AckStatement){
		"version":   func(s *AckStatement) { s.V = 2 },
		"repo":      func(s *AckStatement) { s.Repo = "" },
		"key":       func(s *AckStatement) { s.Key = "aaaa-bbbb" },
		"head tree": func(s *AckStatement) { s.HeadTree = "xyz" },
		"review id": func(s *AckStatement) { s.ReviewID = "../../etc/passwd" },
		"time":      func(s *AckStatement) { s.SignedAt = time.Time{} },
	} {
		s := NewAckStatement(meta(), at)
		mutate(&s)
		if s.Validate() == nil {
			t.Errorf("%s: invalid statement accepted", name)
		}
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{"": Standard, "standard": Standard, "signed": Signed, "bogus": Standard} {
		if got := ParseMode(in); got != want {
			t.Errorf("ParseMode(%q) = %q, want %q", in, got, want)
		}
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/core/review/`
Expected: FAIL to compile, `undefined: NewAckStatement`, `undefined: ParseMode`.

- [ ] **Step 3: Implement**

`internal/core/review/mode.go`:

```go
package review

// Mode is a repo's ack policy: Standard trusts ack.json beside the review; Signed trusts only a verified signature.
type Mode string

const (
	Standard Mode = "standard"
	Signed   Mode = "signed"
)

// ParseMode reads a stored mode; anything but "signed" is Standard.
func ParseMode(s string) Mode {
	if Mode(s) == Signed {
		return Signed
	}
	return Standard
}
```

`internal/core/review/ack.go`:

```go
package review

import (
	"errors"
	"fmt"
	"regexp"
	"time"
)

// AckStatement is what a signer signs: a person vouches for the code identified by Key in Repo.
type AckStatement struct {
	V        int       `json:"v"`
	Repo     string    `json:"repo"`
	Key      string    `json:"key"`
	HeadTree string    `json:"head_tree"`
	BaseTree string    `json:"base_tree"`
	ReviewID string    `json:"review_id"`
	SignedAt time.Time `json:"signed_at"`
}

var (
	keyShape  = regexp.MustCompile(`^[0-9a-f]{12}-[0-9a-f]{12}$`)
	treeShape = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	idShape   = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.-]*$`)
)

func NewAckStatement(m Meta, at time.Time) AckStatement {
	return AckStatement{V: 1, Repo: m.Repo.String(), Key: m.Key, HeadTree: m.HeadTree, BaseTree: m.BaseTree,
		ReviewID: m.ID, SignedAt: at.UTC()}
}

// Validate rejects a statement whose fields are not the shapes a review produces.
func (s AckStatement) Validate() error {
	if s.Key == "" || s.HeadTree == "" || s.BaseTree == "" {
		return errors.New("review has no tree key: run vouch review --refresh, then ack again")
	}
	switch {
	case s.V != 1:
		return fmt.Errorf("statement version %d, want 1", s.V)
	case s.Repo == "":
		return errors.New("statement has no repo")
	case !keyShape.MatchString(s.Key):
		return fmt.Errorf("statement key %q is not <12 hex>-<12 hex>", s.Key)
	case !treeShape.MatchString(s.HeadTree) || !treeShape.MatchString(s.BaseTree):
		return errors.New("statement trees are not object ids")
	case !idShape.MatchString(s.ReviewID):
		return fmt.Errorf("statement review id %q has unexpected characters", s.ReviewID)
	case s.SignedAt.IsZero():
		return errors.New("statement has no signed_at")
	}
	return nil
}
```

Run: `go test ./internal/core/review/` - Expected: PASS.

- [ ] **Step 4: Write the failing store tests**

Append to `internal/adapters/outbound/store/store_test.go`:

```go
func TestModeDefaultsToStandardAndPersists(t *testing.T) {
	s := Store{Home: t.TempDir()}
	if got := s.Mode(repo); got != review.Standard {
		t.Fatalf("default mode %q", got)
	}
	if err := s.SetMode(repo, review.Signed); err != nil {
		t.Fatal(err)
	}
	if got := s.Mode(repo); got != review.Signed {
		t.Fatalf("mode after SetMode %q", got)
	}
}

func TestWriteIndexKeepsMode(t *testing.T) {
	s := Store{Home: t.TempDir()}
	s.SetMode(repo, review.Signed)
	if err := s.WriteIndex(repo, "/c", "main", "/m/.gitnexus", "abc"); err != nil {
		t.Fatal(err)
	}
	st, _ := s.ReadState(repo)
	if st.Mode != "signed" || st.IndexedCommit != "abc" || st.Checkout != "/c" {
		t.Fatalf("state %+v", st)
	}
}
```

Run: `go test ./internal/adapters/outbound/store/ -run 'TestMode|TestWriteIndex'` - Expected: FAIL to compile, `s.Mode undefined`.

- [ ] **Step 5: Implement the store side**

In `store.go`, add to `RepoState`: `Mode string \`toml:"mode,omitempty"\``. Add:

```go
// Mode is the repo's ack policy; a repo with no state, or no mode, is Standard.
func (s Store) Mode(r review.RepoID) review.Mode {
	st, _ := s.ReadState(r)
	return review.ParseMode(st.Mode)
}

func (s Store) SetMode(r review.RepoID, m review.Mode) error {
	st, err := s.ReadState(r)
	if err != nil {
		return err
	}
	st.Mode = string(m)
	return s.WriteState(r, st)
}

// WriteIndex records the commit the GitNexus index was built from, keeping the rest of the state.
func (s Store) WriteIndex(r review.RepoID, checkout, defaultBranch, indexPath, commit string) error {
	st, err := s.ReadState(r)
	if err != nil {
		return err
	}
	st.Checkout, st.DefaultBranch, st.IndexPath, st.IndexedCommit = checkout, defaultBranch, indexPath, commit
	return s.WriteState(r, st)
}
```

In `cmd/vouch/wire.go` `EnsureIndex`, replace the `st.WriteState(t.Repo, store.RepoState{...})` return with:

```go
			return st.WriteIndex(t.Repo, t.Checkout, t.DefaultBranch, filepath.Join(mirror, ".gitnexus"), t.HeadSHA)
```

- [ ] **Step 6: Run the whole suite and commit**

Run: `go test ./...` - Expected: PASS.

```bash
git add internal/core/review internal/adapters/outbound/store cmd/vouch/wire.go
git commit -m "Add repo ack mode and the ack statement a signer signs"
```

---

### Task 2: Signer adapter and the `sign` command

**Files:**
- Create: `internal/adapters/outbound/signer/signer.go`, `internal/adapters/outbound/signer/sign.go`, `internal/adapters/outbound/signer/signer_test.go`
- Modify: `cmd/vouch/main.go`

**Interfaces:**
- Consumes: `review.AckStatement`, `Validate` (Task 1); `run.Cmd` (existing: `Cmd(ctx, timeout, dir string, stdin io.Reader, name string, args ...string) ([]byte, error)`).
- Produces:
  - `signer.DefaultDir = "/var/lib/vouch"`, `signer.DefaultCmd = "sudo -u vouchack /usr/local/lib/vouch/vouch-sign"`
  - `signer.Signer{Dir string; Cmd []string; Timeout time.Duration}`
  - `signer.FromEnv(getenv func(string) string, timeout time.Duration) Signer`
  - `(Signer).Ready() error` (nil when `Dir/signing_key.pub` exists; else error naming `sudo vouch setup-signer`)
  - `(Signer).Sign(ctx context.Context, st review.AckStatement) error` (runs `Cmd... sign` with the statement JSON on stdin)
  - `(Signer).Verified(ctx context.Context, m review.Meta) bool`
  - `signer.SignStatement(ctx context.Context, dir string, in io.Reader, timeout time.Duration) ([]byte, error)` (signer side: validate, sign, write `acks/<id>.json` and `.sig`, return signature)
  - hidden CLI command `vouch sign`, dispatched before config and logs load

- [ ] **Step 1: Write the failing tests**

`internal/adapters/outbound/signer/signer_test.go`:

```go
package signer

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
)

// keyDir creates a signer dir with a fresh key pair and allowed_signers, as setup-signer does.
func keyDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "vouch-ack",
		"-f", filepath.Join(dir, "signing_key")).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	pub, _ := os.ReadFile(filepath.Join(dir, "signing_key.pub"))
	os.WriteFile(filepath.Join(dir, "allowed_signers"), []byte(AllowedSignersLine(string(pub))), 0o644)
	os.MkdirAll(filepath.Join(dir, "acks"), 0o755)
	return dir
}

func meta() review.Meta {
	return review.Meta{ID: "2026-10-05T101500.000-local-feat-0cab559", Repo: review.RepoID{Host: "github.com", Owner: "acme", Name: "widget"},
		Key: "aaaaaaaaaaaa-bbbbbbbbbbbb", HeadTree: strings.Repeat("a", 40), BaseTree: strings.Repeat("b", 40)}
}

func signDirect(t *testing.T, dir string, m review.Meta) {
	t.Helper()
	b, _ := json.Marshal(review.NewAckStatement(m, time.Now()))
	if _, err := SignStatement(context.Background(), dir, bytes.NewReader(b), time.Minute); err != nil {
		t.Fatal(err)
	}
}

func TestSignedStatementVerifies(t *testing.T) {
	dir := keyDir(t)
	s := Signer{Dir: dir, Timeout: time.Minute}
	if s.Verified(context.Background(), meta()) {
		t.Fatal("verified before signing")
	}
	signDirect(t, dir, meta())
	if !s.Verified(context.Background(), meta()) {
		t.Fatal("signed statement does not verify")
	}
}

func TestVerifiedRejectsOtherKeyAndOtherReview(t *testing.T) {
	dir, rogue := keyDir(t), keyDir(t)
	signDirect(t, rogue, meta())
	for _, ext := range []string{".json", ".sig"} {
		b, _ := os.ReadFile(filepath.Join(rogue, "acks", meta().ID+ext))
		os.WriteFile(filepath.Join(dir, "acks", meta().ID+ext), b, 0o644)
	}
	s := Signer{Dir: dir, Timeout: time.Minute}
	if s.Verified(context.Background(), meta()) {
		t.Fatal("a signature by another key verified")
	}
	other := meta()
	other.Key = "cccccccccccc-dddddddddddd"
	signDirect(t, dir, meta())
	if s.Verified(context.Background(), other) {
		t.Fatal("an ack for another key verified")
	}
}

func TestSignStatementRejectsInvalidInput(t *testing.T) {
	dir := keyDir(t)
	if _, err := SignStatement(context.Background(), dir, strings.NewReader(`{"v":1,"repo":"x","key":"bad"}`), time.Minute); err == nil {
		t.Fatal("invalid statement signed")
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "acks")); len(entries) != 0 {
		t.Fatalf("rejected statement wrote %d files", len(entries))
	}
}

func TestSignRunsTheConfiguredCommand(t *testing.T) {
	dir := keyDir(t)
	bin := filepath.Join(t.TempDir(), "fake-sign")
	os.WriteFile(bin, []byte("#!/bin/sh\n[ \"$1\" = sign ] || exit 9\ncat > \""+dir+"/received\"\n"), 0o755)
	s := Signer{Dir: dir, Cmd: []string{bin}, Timeout: time.Minute}
	if err := s.Sign(context.Background(), review.NewAckStatement(meta(), time.Now())); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "received"))
	if !strings.Contains(string(b), meta().Key) {
		t.Fatalf("command did not receive the statement: %s", b)
	}
}

func TestReadyNamesSetup(t *testing.T) {
	if err := (Signer{Dir: t.TempDir()}).Ready(); err == nil || !strings.Contains(err.Error(), "sudo vouch setup-signer") {
		t.Fatalf("got %v", err)
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/adapters/outbound/signer/`
Expected: FAIL to compile (package has no non-test files).

- [ ] **Step 3: Implement the signer side**

`internal/adapters/outbound/signer/sign.go`:

```go
package signer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/run"
)

// SignStatement validates the statement read from in, signs it with dir's key, and writes it and its
// signature to dir/acks. It returns the armored signature.
func SignStatement(ctx context.Context, dir string, in io.Reader, timeout time.Duration) ([]byte, error) {
	var st review.AckStatement
	dec := json.NewDecoder(io.LimitReader(in, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return nil, fmt.Errorf("statement: %w", err)
	}
	if err := st.Validate(); err != nil {
		return nil, err
	}
	body, _ := json.Marshal(st)
	base := filepath.Join(dir, "acks", st.ReviewID)
	if err := os.WriteFile(base+".json", body, 0o644); err != nil {
		return nil, err
	}
	if _, err := run.Cmd(ctx, timeout, "", nil, "ssh-keygen", "-q", "-Y", "sign", "-f", filepath.Join(dir, "signing_key"),
		"-n", Namespace, base+".json"); err != nil {
		os.Remove(base + ".json")
		return nil, err
	}
	return os.ReadFile(base + ".json.sig")
}
```

(`ssh-keygen -Y sign` writes `<file>.sig`; the verifier reads `acks/<id>.json.sig`.)

- [ ] **Step 4: Implement the caller side**

`internal/adapters/outbound/signer/signer.go`:

```go
// Package signer signs ack statements through a separate signer identity and verifies them with ssh-keygen.
package signer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/run"
)

const (
	DefaultDir = "/var/lib/vouch"
	DefaultCmd = "sudo -u vouchack /usr/local/lib/vouch/vouch-sign"
	Namespace  = "vouch-ack"
	Identity   = "vouch"
)

type Signer struct {
	Dir     string
	Cmd     []string
	Timeout time.Duration
}

// FromEnv is the production signer, with VOUCH_SIGNER_DIR and VOUCH_SIGNER_CMD as test seams.
func FromEnv(getenv func(string) string, timeout time.Duration) Signer {
	dir, cmd := getenv("VOUCH_SIGNER_DIR"), getenv("VOUCH_SIGNER_CMD")
	if dir == "" {
		dir = DefaultDir
	}
	if cmd == "" {
		cmd = DefaultCmd
	}
	return Signer{Dir: dir, Cmd: strings.Fields(cmd), Timeout: timeout}
}

// AllowedSignersLine is the allowed_signers entry trusting pub for vouch acks.
func AllowedSignersLine(pub string) string {
	return Identity + ` namespaces="` + Namespace + `" ` + strings.TrimSpace(pub) + "\n"
}

// Ready reports whether the signer has been set up on this machine.
func (s Signer) Ready() error {
	if _, err := os.Stat(filepath.Join(s.Dir, "signing_key.pub")); err != nil {
		return fmt.Errorf("the ack signer is not set up (%s): run: sudo vouch setup-signer", s.Dir)
	}
	return nil
}

// Sign passes the statement to the signer command, which prompts for the person's password.
func (s Signer) Sign(ctx context.Context, st review.AckStatement) error {
	if err := st.Validate(); err != nil {
		return err
	}
	b, _ := json.Marshal(st)
	_, err := run.Cmd(ctx, s.Timeout, "", bytes.NewReader(b), s.Cmd[0], append(s.Cmd[1:], "sign")...)
	return err
}

// Verified reports whether dir/acks holds a statement for m's review and key, signed by the signer's key.
func (s Signer) Verified(ctx context.Context, m review.Meta) bool {
	base := filepath.Join(s.Dir, "acks", m.ID)
	body, err := os.ReadFile(base + ".json")
	if err != nil {
		return false
	}
	var st review.AckStatement
	if json.Unmarshal(body, &st) != nil || st.ReviewID != m.ID || st.Key != m.Key || st.Repo != m.Repo.String() {
		return false
	}
	_, err = run.Cmd(ctx, s.Timeout, "", bytes.NewReader(body), "ssh-keygen", "-Y", "verify",
		"-f", filepath.Join(s.Dir, "allowed_signers"), "-I", Identity, "-n", Namespace, "-s", base+".json.sig")
	return err == nil
}
```

- [ ] **Step 5: Run signer tests**

Run: `go test ./internal/adapters/outbound/signer/`
Expected: PASS (requires `ssh-keygen`; it ships with OpenSSH).

- [ ] **Step 6: Add the hidden `sign` command**

In `cmd/vouch/main.go` `run()`, before `cfg, err := loadConfig()`:

```go
	if args[0] == "sign" {
		return cmdSign()
	}
```

Add (import `github.com/tunedev/vouch/internal/adapters/outbound/signer`):

```go
// cmdSign is the signer side: it runs as the signer identity, outside the person's config and logs.
func cmdSign() int {
	sig, err := signer.SignStatement(context.Background(), signer.FromEnv(os.Getenv, 0).Dir, os.Stdin, time.Minute)
	if err != nil {
		fmt.Fprintln(os.Stderr, "vouch sign:", err)
		return 1
	}
	os.Stdout.Write(sig)
	return 0
}
```

(add import `time` to main.go if missing). Do not list `sign` in the usage text.

- [ ] **Step 7: Run the whole suite and commit**

Run: `go test ./...` - Expected: PASS.

```bash
git add internal/adapters/outbound/signer cmd/vouch/main.go
git commit -m "Add the ack signer: sign through a separate identity, verify with ssh-keygen"
```

---

### Task 3: Mode-aware ack and gate, and `vouch secure`

**Files:**
- Modify: `internal/core/app/ack.go`, `internal/core/app/gate.go`, `internal/core/app/gate_test.go`, `cmd/vouch/wire.go`, `cmd/vouch/main.go`, `cmd/vouch/e2e_test.go`, `README.md`

**Interfaces:**
- Consumes: `review.Mode`, `review.NewAckStatement` (Task 1); `store.Mode`, `store.SetMode` (Task 1); `signer.FromEnv`, `Ready`, `Sign`, `Verified` (Task 2).
- Produces:
  - `app.AckSteps` gains `Mode func(repo review.RepoID) review.Mode`, `Sign func(ctx context.Context, st review.AckStatement) error`, `Min review.Severity`; keeps `Ack func(id string, at time.Time) error` for standard repos.
  - `app.GateSteps` gains `Mode func(repo review.RepoID) review.Mode`, `Verified func(ctx context.Context, m review.Meta) bool`.
  - `app.Secure(ctx context.Context, s app.SecureSteps, dir string) (review.RepoID, error)` with `SecureSteps{Repo, OptedIn, Ready func() error, SetMode func(review.RepoID, review.Mode) error}`.
  - CLI: `vouch secure`.
  - e2e helper `(*world).signer() string` (creates a key dir and sets `VOUCH_SIGNER_DIR`/`VOUCH_SIGNER_CMD` on the world).

- [ ] **Step 1: Write the failing gate unit tests**

In `internal/core/app/gate_test.go`, add to `gateWith`'s returned struct:

```go
		Mode:     func(review.RepoID) review.Mode { return review.Standard },
		Verified: func(context.Context, review.Meta) bool { return false },
```

Append:

```go
func TestSignedRepoTrustsOnlyVerifiedAcks(t *testing.T) {
	rv := review.Review{Meta: review.Meta{ID: "r1"}, Result: review.Result{Findings: []review.Finding{
		{Path: "a.go", Line: 3, Severity: review.Minor, Body: "meh"}}}, AckedAt: time.Now()}
	s := gateWith(rv, true)
	s.Mode = func(review.RepoID) review.Mode { return review.Signed }
	if d := Gate(context.Background(), s, "", []string{"HEAD"}); d.Allow {
		t.Fatalf("ack.json must not count in a signed repo: %+v", d)
	}
	s.Verified = func(context.Context, review.Meta) bool { return true }
	if d := Gate(context.Background(), s, "", []string{"HEAD"}); !d.Allow || d.Rule != "acked" {
		t.Fatalf("verified ack must allow: %+v", d)
	}
}
```

Run: `go test ./internal/core/app/` - Expected: FAIL to compile, unknown fields `Mode`, `Verified`.

- [ ] **Step 2: Make the gate mode-aware**

In `gate.go`, add the two fields to `GateSteps`:

```go
	Mode     func(repo review.RepoID) review.Mode
	Verified func(ctx context.Context, m review.Meta) bool
```

Change `gateRev`'s final line to `return logged(logx.With(ctx, "key", key), decide(ctx, s, repo, key))`, change `decide`'s signature to `func decide(ctx context.Context, s GateSteps, repo review.RepoID, key string) Decision`, and in it replace `return judge(rv, s.Min)` with `return judge(rv, s.Min, acked(ctx, s, repo, rv))`. Add:

```go
// acked reports whether a person acknowledged rv: ack.json in a standard repo, a verified signature in a signed one.
func acked(ctx context.Context, s GateSteps, repo review.RepoID, rv review.Review) bool {
	if s.Mode(repo) == review.Signed {
		return s.Verified(ctx, rv.Meta)
	}
	return !rv.AckedAt.IsZero()
}
```

Change `judge` to take the bool:

```go
func judge(rv review.Review, min review.Severity, acked bool) Decision {
```

and inside it replace `if !rv.AckedAt.IsZero() {` with `if acked {`. Change the unacked reason's last sentence to: `"Show these findings to the user. Only the user can acknowledge them, by running in their terminal: vouch ack"`.

Run: `go test ./internal/core/app/` - Expected: PASS (fix any `judge` caller in tests the same way).

- [ ] **Step 3: Make ack mode-aware, and add Secure**

Replace `Ack` in `internal/core/app/ack.go` and add fields:

```go
type AckSteps struct {
	Repo     func(ctx context.Context, dir string) (review.RepoID, error)
	Snapshot func(ctx context.Context, dir, rev string) (review.Snapshot, error)
	OptedIn  func(repo review.RepoID) bool
	ForKey   func(repo review.RepoID, key string) (review.Review, bool, error)
	Load     func(id string) (review.Review, error)
	Mode     func(repo review.RepoID) review.Mode
	Ack      func(id string, at time.Time) error
	Sign     func(ctx context.Context, st review.AckStatement) error
	Min      review.Severity
	Now      func() time.Time
}

// Ack records that a person has seen the findings of review id, or of the review for dir's HEAD when id is empty.
// A standard repo records ack.json; a signed repo refuses findings at or above Min and has the signer sign.
func Ack(ctx context.Context, s AckSteps, dir, id string) (review.Review, error) {
	rv, err := ackTarget(ctx, s, dir, id)
	if err != nil {
		return rv, err
	}
	mode := s.Mode(rv.Meta.Repo)
	if mode == review.Signed {
		err = sign(ctx, s, rv)
	} else {
		err = s.Ack(rv.Meta.ID, s.Now())
	}
	if err != nil {
		return rv, err
	}
	slog.InfoContext(ctx, "ack", "review_id", rv.Meta.ID, "key", rv.Meta.Key, "mode", string(mode), "findings", len(rv.Result.Findings))
	return rv, nil
}

func sign(ctx context.Context, s AckSteps, rv review.Review) error {
	if blocking := rv.Result.AtOrAbove(s.Min); len(blocking) > 0 {
		return fmt.Errorf("review %s has %d finding(s) at %s or above: fix them before acking", rv.Meta.ID, len(blocking), s.Min)
	}
	return s.Sign(ctx, review.NewAckStatement(rv.Meta, s.Now()))
}
```

Create `internal/core/app/secure.go`:

```go
package app

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/tunedev/vouch/internal/core/review"
)

type SecureSteps struct {
	Repo    func(ctx context.Context, dir string) (review.RepoID, error)
	OptedIn func(repo review.RepoID) bool
	Ready   func() error
	SetMode func(repo review.RepoID, m review.Mode) error
}

// Secure switches dir's repo to signed acks. The repo must have opted in and the signer must be set up.
func Secure(ctx context.Context, s SecureSteps, dir string) (review.RepoID, error) {
	repo, err := s.Repo(ctx, dir)
	if err != nil {
		return repo, err
	}
	if !s.OptedIn(repo) {
		return repo, fmt.Errorf("%s has not opted in: it has no rules.md", repo)
	}
	if err := s.Ready(); err != nil {
		return repo, err
	}
	if err := s.SetMode(repo, review.Signed); err != nil {
		return repo, err
	}
	slog.InfoContext(ctx, "secure", "repo", repo.String(), "mode", string(review.Signed))
	return repo, nil
}
```

- [ ] **Step 4: Wire it**

In `cmd/vouch/wire.go` (import `signer`), add `Mode: st.Mode`, `Sign: sg.Sign`, `Min: min` to `ackSteps` and `Mode: st.Mode`, `Verified: sg.Verified` to `gateSteps`, where in each function:

```go
	sg := signer.FromEnv(os.Getenv, cfg.CallTimeout.Duration)
	min, _ := review.ParseSeverity(cfg.GateSeverity)
```

(`gateSteps` already computes `min`). Add:

```go
func secureSteps(cfg config.Config) app.SecureSteps {
	st := store.Store{Home: cfg.Home}
	return app.SecureSteps{
		Repo:    checkoutRepo(gitx.Git{Timeout: cfg.CallTimeout.Duration}),
		OptedIn: optedIn(st),
		Ready:   signer.FromEnv(os.Getenv, cfg.CallTimeout.Duration).Ready,
		SetMode: st.SetMode,
	}
}
```

In `cmd/vouch/main.go`: add the usage line `  secure              switch this repo to signed acks (needs: sudo vouch setup-signer)`, the dispatch `case "secure": return cmdSecure(ctx, cfg)`, and:

```go
func cmdSecure(ctx context.Context, cfg config.Config) int {
	cwd, _ := os.Getwd()
	repo, err := app.Secure(ctx, secureSteps(cfg), cwd)
	if err != nil {
		return fail(err)
	}
	fmt.Printf("vouch: %s now uses signed acks; ack from your terminal with: vouch ack\n", repo)
	return 0
}
```

In `cmdAck`, after a successful ack in a signed repo the existing "acknowledged" output stays; the "findings at or above ... still need fixing" line stays for standard repos (signed repos refused earlier).

- [ ] **Step 5: Write the failing e2e tests**

In `cmd/vouch/e2e_test.go`, add:

```go
// signer sets up a signer dir with a fresh key and points the world's vouch at it, signing without sudo.
func (w *world) signer() string {
	w.t.Helper()
	dir := filepath.Join(filepath.Dir(w.home), "signer")
	os.MkdirAll(filepath.Join(dir, "acks"), 0o755)
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(dir, "signing_key")).CombinedOutput(); err != nil {
		w.t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	pub, _ := os.ReadFile(filepath.Join(dir, "signing_key.pub"))
	os.WriteFile(filepath.Join(dir, "allowed_signers"), []byte(`vouch namespaces="vouch-ack" `+strings.TrimSpace(string(pub))+"\n"), 0o644)
	w.env = append(w.env, "VOUCH_SIGNER_DIR="+dir, "VOUCH_SIGNER_CMD="+bin)
	return dir
}

const minorFinding = `{"verdict":"ok","findings":[{"path":"calc.go","line":4,"severity":"minor","body":"meh","evidence":"e"}]}`

func TestSecureWithoutSignerFails(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.env = append(w.env, "VOUCH_SIGNER_DIR="+filepath.Join(t.TempDir(), "absent"))
	if _, errOut, code := w.vouch("", "secure"); code != 1 || !strings.Contains(errOut, "sudo vouch setup-signer") {
		t.Fatalf("%d %s", code, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(w.home, "repos", "github.com", "acme", "widget", "repo.toml")); strings.Contains(string(b), "signed") {
		t.Fatal("mode written without a signer")
	}
}

func TestSignedAckAllowsPush(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	dir := w.signer()
	if _, errOut, code := w.vouch("", "secure"); code != 0 {
		t.Fatalf("secure: %d %s", code, errOut)
	}
	w.setCodexOutput(minorFinding)
	w.vouch("", "review")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "vouch ack") {
		t.Fatalf("unacked: %d %s", code, errOut)
	}
	if _, errOut, code := w.vouch("", "ack"); code != 0 {
		t.Fatalf("ack: %d %s", code, errOut)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "acks", "*.json.sig")); len(m) != 1 {
		t.Fatalf("want one signature, got %v", m)
	}
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("signed ack must allow: %d %s", code, errOut)
	}
	w.vouch("", "review", "--refresh")
	if _, _, code := w.vouch("", "gate"); code != 2 {
		t.Fatal("a refreshed review is a new review and needs a new signature")
	}
}

func TestSignedRepoIgnoresAckJSON(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.signer()
	w.vouch("", "secure")
	w.setCodexOutput(minorFinding)
	w.vouch("", "review")
	dirs := w.reviewDirs()
	os.WriteFile(filepath.Join(dirs[0], "ack.json"), []byte(`{"acked_at":"2026-10-05T10:00:00Z"}`), 0o644)
	if _, errOut, code := w.vouch("", "gate"); code != 2 {
		t.Fatalf("ack.json must not count in a signed repo: %d %s", code, errOut)
	}
}

func TestSignedAckRefusesBlockers(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	dir := w.signer()
	w.vouch("", "secure")
	w.setCodexOutput(`{"verdict":"no","findings":[{"path":"calc.go","line":4,"severity":"blocker","body":"drops data","evidence":"e"}]}`)
	w.vouch("", "review")
	if _, errOut, code := w.vouch("", "ack"); code != 1 || !strings.Contains(errOut, "fix them before acking") {
		t.Fatalf("%d %s", code, errOut)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "acks", "*")); len(m) != 0 {
		t.Fatalf("nothing may be signed: %v", m)
	}
}

func TestStandardRepoUnchanged(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.signer()
	w.setCodexOutput(minorFinding)
	w.vouch("", "review")
	w.vouch("", "ack")
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("standard repo keeps ack.json acks: %d %s", code, errOut)
	}
}
```

Update the existing `TestGateDecisions` / ack tests only where their expected text contained `! vouch ack` (now `vouch ack`).

- [ ] **Step 6: Run to verify the new e2e tests fail before wiring, then pass**

Run (before Step 4 if executing strictly in order, else confirm against a stash): `go test ./cmd/vouch/ -run 'TestSecure|TestSigned|TestStandardRepo'`
Expected after Step 4: PASS. Then `go test ./...` - Expected: PASS.

- [ ] **Step 7: README**

Add a section after "Commit, review, ack, push":

````markdown
## Signed acks (opt-in per repo)

By default an ack is `ack.json` beside the review, and Claude's hook refusing `vouch ack`
is a guardrail. A repo can opt in to signed acks, where an ack is a signature only you
can make:

```
sudo vouch setup-signer   # once per machine: vouchack user, key, sudoers rule
vouch secure              # in the repo: switch it to signed acks
```

In a signed repo `vouch ack` asks for your sudo password and signs with a key only the
`vouchack` user can read; the gate accepts only verified signatures and ignores
`ack.json`. Acks are refused while findings at or above `gate_severity` remain, and
clean reviews are signed too. Run `vouch ack` in your own terminal: it needs a password
prompt. The local gate is still an early warning; the merge gate on the forge is the
boundary.
````

- [ ] **Step 8: Commit**

```bash
git add internal/core/app cmd/vouch README.md
git commit -m "Signed acks in repos that opt in with vouch secure; standard repos unchanged"
```

---

### Task 4: `setup-signer` and key rotation

**Files:**
- Create: `internal/adapters/outbound/signer/setup.go`, `internal/adapters/outbound/signer/setup_test.go`
- Modify: `cmd/vouch/main.go`, `README.md`

**Interfaces:**
- Consumes: `signer.DefaultDir`, `AllowedSignersLine`, `Namespace` (Task 2).
- Produces:
  - `signer.SignerBin = "/usr/local/lib/vouch/vouch-sign"`, `signer.SudoersPath = "/etc/sudoers.d/vouch"`, `signer.User = "vouchack"`
  - `signer.Sudoers(user string) string`
  - `signer.Setup(ctx context.Context, user, self string, rotate bool, now time.Time) (string, error)` (root only; returns the allowed_signers line)
  - CLI: `vouch setup-signer [--rotate]` (dispatched before config/log loading, like `sign`)

- [ ] **Step 1: Write the failing unit test for the rendered sudoers**

`internal/adapters/outbound/signer/setup_test.go`:

```go
package signer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSudoersRequiresPasswordEveryTime(t *testing.T) {
	got := Sudoers("tunedev")
	want := "Defaults!/usr/local/lib/vouch/vouch-sign timestamp_timeout=0\n" +
		"tunedev ALL=(vouchack) /usr/local/lib/vouch/vouch-sign sign\n"
	if got != want {
		t.Fatalf("sudoers:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(got, "NOPASSWD") {
		t.Fatal("the signer must always ask for the password")
	}
	if _, err := exec.LookPath("visudo"); err == nil {
		f := filepath.Join(t.TempDir(), "vouch")
		os.WriteFile(f, []byte(got), 0o440)
		if out, err := exec.Command("visudo", "-cf", f).CombinedOutput(); err != nil {
			t.Fatalf("visudo rejects the rule: %v\n%s", err, out)
		}
	}
}

func TestSetupRefusesWithoutRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	if _, err := Setup(context.Background(), "nobody", "/bin/true", false, time.Now()); err == nil || !strings.Contains(err.Error(), "sudo") {
		t.Fatalf("got %v", err)
	}
}
```

Run: `go test ./internal/adapters/outbound/signer/ -run 'TestSudoers|TestSetup'` - Expected: FAIL to compile, `undefined: Sudoers`.

- [ ] **Step 2: Implement setup**

`internal/adapters/outbound/signer/setup.go`:

```go
package signer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"time"

	"github.com/tunedev/vouch/internal/run"
)

const (
	SignerBin   = "/usr/local/lib/vouch/vouch-sign"
	SudoersPath = "/etc/sudoers.d/vouch"
	User        = "vouchack"
)

// Sudoers lets user run the signer as the signer identity, asking for the password on every use.
func Sudoers(user string) string {
	return "Defaults!" + SignerBin + " timestamp_timeout=0\n" +
		user + " ALL=(" + User + ") " + SignerBin + " sign\n"
}

// Setup creates the signer identity, key, ack directory, signer binary copy and sudoers rule, and returns
// the allowed_signers line. It is idempotent; with rotate it keeps the old public key and makes a new pair.
func Setup(ctx context.Context, person, self string, rotate bool, now time.Time) (string, error) {
	if os.Geteuid() != 0 {
		return "", errors.New("setup-signer must run as root: sudo vouch setup-signer")
	}
	steps := []func() error{
		func() error { return ensureUser(ctx) },
		func() error { return ensureDirs() },
		func() error { return ensureKey(ctx, rotate, now) },
		func() error { return installBin(self) },
		func() error { return installSudoers(ctx, person) },
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return "", err
		}
	}
	pub, err := os.ReadFile(filepath.Join(DefaultDir, "signing_key.pub"))
	if err != nil {
		return "", err
	}
	line := AllowedSignersLine(string(pub))
	return line, os.WriteFile(filepath.Join(DefaultDir, "allowed_signers"), []byte(line), 0o644)
}

func ensureUser(ctx context.Context) error {
	if _, err := user.Lookup(User); err == nil {
		return nil
	}
	_, err := run.Cmd(ctx, time.Minute, "", nil, "useradd", "--system", "--no-create-home", "--shell", "/usr/sbin/nologin", User)
	return err
}

func ensureDirs() error {
	u, err := user.Lookup(User)
	if err != nil {
		return err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	for _, d := range []string{DefaultDir, filepath.Join(DefaultDir, "acks")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
		if err := os.Chown(d, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

func ensureKey(ctx context.Context, rotate bool, now time.Time) error {
	key := filepath.Join(DefaultDir, "signing_key")
	if _, err := os.Stat(key); err == nil {
		if !rotate {
			return nil
		}
		if err := os.Rename(key+".pub", key+".pub."+now.Format("20060102")); err != nil {
			return err
		}
		os.Remove(key)
	}
	if _, err := run.Cmd(ctx, time.Minute, "", nil, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "vouch-ack", "-f", key); err != nil {
		return err
	}
	u, _ := user.Lookup(User)
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	if err := os.Chown(key, uid, gid); err != nil {
		return err
	}
	return os.Chmod(key, 0o600)
}

func installBin(self string) error {
	if err := os.MkdirAll(filepath.Dir(SignerBin), 0o755); err != nil {
		return err
	}
	src, err := os.Open(self)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp := SignerBin + ".new"
	dst, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, SignerBin)
}

func installSudoers(ctx context.Context, person string) error {
	tmp := SudoersPath + ".new"
	if err := os.WriteFile(tmp, []byte(Sudoers(person)), 0o440); err != nil {
		return err
	}
	if _, err := run.Cmd(ctx, time.Minute, "", nil, "visudo", "-cf", tmp); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("sudoers rule rejected: %w", err)
	}
	return os.Rename(tmp, SudoersPath)
}
```

- [ ] **Step 3: Add the command**

In `cmd/vouch/main.go` `run()`, next to the `sign` early dispatch:

```go
	if args[0] == "setup-signer" {
		return cmdSetupSigner(args[1:])
	}
```

```go
// cmdSetupSigner runs as root (via sudo) and sets up the signer for the person who invoked sudo.
func cmdSetupSigner(args []string) int {
	fs := flag.NewFlagSet("setup-signer", flag.ContinueOnError)
	rotate := fs.Bool("rotate", false, "replace the signing key; acks signed with the old key stop verifying")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	person := os.Getenv("SUDO_USER")
	if person == "" {
		fmt.Fprintln(os.Stderr, "vouch: run it through sudo: sudo vouch setup-signer")
		return 1
	}
	self, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	line, err := signer.Setup(context.Background(), person, self, *rotate, time.Now())
	if err != nil {
		return fail(err)
	}
	fmt.Print("vouch: signer ready. allowed_signers line for each signed repo:\n" + line)
	if *rotate {
		fmt.Println("vouch: acks signed with the old key no longer verify; ack open work again")
	}
	return 0
}
```

Add the usage line `  setup-signer [--rotate]   (root) create the ack signer, or replace its key`.

- [ ] **Step 4: Run tests and the suite**

Run: `go test ./internal/adapters/outbound/signer/ && go test ./...`
Expected: PASS.

- [ ] **Step 5: README**

In the "Signed acks" section add:

````markdown
Rotating the key (also the response to a suspected compromise):

```
sudo vouch setup-signer --rotate
```

The old public key is kept as `/var/lib/vouch/signing_key.pub.<date>`. Acks signed with
the old key stop verifying; ack open work again.
````

- [ ] **Step 6: Commit**

```bash
git add internal/adapters/outbound/signer cmd/vouch/main.go README.md
git commit -m "Add setup-signer: vouchack identity, key, sudoers rule; --rotate replaces the key"
```

- [ ] **Step 7: Manual acceptance (person runs it; the implementer does not)**

List these in the report for the person, do not execute them:

```
make install
sudo ~/.local/bin/vouch setup-signer
ls -l /var/lib/vouch /var/lib/vouch/acks /etc/sudoers.d/vouch
cd <an opted-in repo> && vouch secure && vouch review && vouch ack   # prompts for your password
vouch gate; echo $?
echo '{}' | sudo -n -u vouchack /usr/local/lib/vouch/vouch-sign sign; echo $?   # must fail: password required
```
