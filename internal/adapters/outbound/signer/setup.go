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

// Sudoers lets person run the signer as the signer identity, asking for the password on every use.
func Sudoers(person string) string {
	return "Defaults!" + SignerBin + " timestamp_timeout=0\n" +
		person + " ALL=(" + User + ") " + SignerBin + " sign\n"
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

func signerIDs() (int, int, error) {
	u, err := user.Lookup(User)
	if err != nil {
		return 0, 0, err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return 0, 0, err
	}
	gid, err := strconv.Atoi(u.Gid)
	return uid, gid, err
}

func ensureDirs() error {
	uid, gid, err := signerIDs()
	if err != nil {
		return err
	}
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
		if err := os.Remove(key); err != nil {
			return err
		}
	}
	if _, err := run.Cmd(ctx, time.Minute, "", nil, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "vouch-ack", "-f", key); err != nil {
		return err
	}
	uid, gid, err := signerIDs()
	if err != nil {
		return err
	}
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
