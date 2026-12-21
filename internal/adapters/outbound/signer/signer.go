// Package signer signs ack statements through a separate signer identity and verifies them with ssh-keygen.
package signer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
	// DefaultPasskeyCmd runs the signer's passkey commands, which sudoers allows without a password.
	DefaultPasskeyCmd = "sudo -n -u vouchack /usr/local/lib/vouch/vouch-sign"
	Namespace         = "vouch-ack"
	Identity          = "vouch"
)

// Signer signs through Cmd, or PasskeyCmd for passkey acks and enrollment, and verifies against Dir;
// Sudoers, when set, is the sudoers rule both commands rely on.
type Signer struct {
	Dir        string
	Cmd        []string
	PasskeyCmd []string
	Sudoers    string
	Timeout    time.Duration
}

// FromEnv is the production signer, with VOUCH_SIGNER_DIR and VOUCH_SIGNER_CMD as test seams;
// VOUCH_SIGNER_CMD sets both commands.
func FromEnv(getenv func(string) string, timeout time.Duration) Signer {
	dir, cmd := getenv("VOUCH_SIGNER_DIR"), getenv("VOUCH_SIGNER_CMD")
	if dir == "" {
		dir = DefaultDir
	}
	passkeyCmd, sudoers := cmd, ""
	if cmd == "" {
		cmd, passkeyCmd, sudoers = DefaultCmd, DefaultPasskeyCmd, SudoersPath
	}
	return Signer{Dir: dir, Cmd: strings.Fields(cmd), PasskeyCmd: strings.Fields(passkeyCmd), Sudoers: sudoers, Timeout: timeout}
}

// AllowedSignersLine is the allowed_signers entry trusting pub for vouch acks.
func AllowedSignersLine(pub string) string {
	return Identity + ` namespaces="` + Namespace + `" ` + strings.TrimSpace(pub) + "\n"
}

// Ready reports whether the signer has been set up on this machine: its public key, the signer binary
// (Cmd's last element) and, when set, the sudoers rule. A file that cannot be stat'ed for lack of
// permission counts as present.
func (s Signer) Ready() error {
	if len(s.Cmd) == 0 {
		return errors.New("no signer command configured")
	}
	for _, path := range []string{filepath.Join(s.Dir, "signing_key.pub"), s.Cmd[len(s.Cmd)-1], s.Sudoers} {
		if path == "" {
			continue
		}
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("the ack signer is not set up (%s missing): run: sudo /usr/local/bin/vouch setup-signer", path)
		}
	}
	return nil
}

// Sign passes the statement to the signer command, which prompts for the person's password.
func (s Signer) Sign(ctx context.Context, st review.AckStatement) error {
	if err := st.Validate(); err != nil {
		return err
	}
	if len(s.Cmd) == 0 {
		return errors.New("no signer command configured")
	}
	b, _ := json.Marshal(st)
	_, err := run.Cmd(ctx, s.Timeout, "", bytes.NewReader(b), s.Cmd[0], append(s.Cmd[1:], "sign")...)
	return err
}

// SignPasskey returns a Sign step that has the passkey signer verify assertion over the statement and sign it.
func (s Signer) SignPasskey(assertion json.RawMessage) func(ctx context.Context, st review.AckStatement) error {
	return func(ctx context.Context, st review.AckStatement) error {
		if err := st.Validate(); err != nil {
			return err
		}
		if len(s.PasskeyCmd) == 0 {
			return errors.New("no signer command configured")
		}
		b, _ := json.Marshal(struct {
			Statement review.AckStatement `json:"statement"`
			Assertion json.RawMessage     `json:"assertion"`
		}{st, assertion})
		_, err := run.Cmd(ctx, s.Timeout, "", bytes.NewReader(b), s.PasskeyCmd[0], append(s.PasskeyCmd[1:], "sign-passkey")...)
		return passkeyCmdErr(err)
	}
}

// EnrollPasskey passes an enrollment body, {"token","response"}, to the passkey signer.
func (s Signer) EnrollPasskey(ctx context.Context, body io.Reader) error {
	if len(s.PasskeyCmd) == 0 {
		return errors.New("no signer command configured")
	}
	_, err := run.Cmd(ctx, s.Timeout, "", body, s.PasskeyCmd[0], append(s.PasskeyCmd[1:], "passkey-enroll")...)
	return passkeyCmdErr(err)
}

// passkeyCmdErr names the fix when sudo asks for a password, which means setup-signer has not added the rule.
func passkeyCmdErr(err error) error {
	if err != nil && strings.Contains(err.Error(), "a password is required") {
		return errors.New("the passkey signer is not set up: run: sudo /usr/local/bin/vouch setup-signer")
	}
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
	if json.Unmarshal(body, &st) != nil || st.ReviewID != m.ID || st.Key != m.Key || st.HeadTree != m.HeadTree || st.BaseTree != m.BaseTree || st.Repo != m.Repo.String() {
		return false
	}
	_, err = run.Cmd(ctx, s.Timeout, "", bytes.NewReader(body), "ssh-keygen", "-Y", "verify",
		"-f", filepath.Join(s.Dir, "allowed_signers"), "-I", Identity, "-n", Namespace, "-s", base+".json.sig")
	return err == nil
}
