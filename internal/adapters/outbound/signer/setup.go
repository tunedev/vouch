package signer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"github.com/tunedev/vouch/internal/run"
)

const (
	SignerBin   = "/usr/local/lib/vouch/vouch-sign"
	SudoersPath = "/etc/sudoers.d/vouch"
	User        = "vouchack"
)

// Sudoers lets person run the signer as the signer identity: sign asks for the password on every use;
// sign-passkey and passkey-enroll need none, since each needs a passkey or an enrollment token.
func Sudoers(person string) string {
	return "Defaults!" + SignerBin + " timestamp_timeout=0\n" +
		person + " ALL=(" + User + ") " + SignerBin + " sign\n" +
		person + " ALL=(" + User + ") NOPASSWD: " + SignerBin + " sign-passkey, " + SignerBin + " passkey-enroll\n"
}

// Setup creates the signer identity, key, ack directory, signer binary copy and sudoers rule, and returns
// the allowed_signers line. It is idempotent; with rotate it keeps the old public key and makes a new pair.
func Setup(ctx context.Context, person, self string, rotate bool, now time.Time) (string, error) {
	if os.Geteuid() != 0 {
		return "", errors.New("setup-signer must run as root: sudo /usr/local/bin/vouch setup-signer")
	}
	if err := validPerson(person); err != nil {
		return "", err
	}
	if err := rootOwned(self); err != nil {
		return "", err
	}
	if err := rootOwned(filepath.Dir(self)); err != nil {
		return "", err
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
	pubPath := filepath.Join(DefaultDir, "signing_key.pub")
	if err := os.Chmod(pubPath, 0o644); err != nil {
		return "", err
	}
	pub, err := os.ReadFile(pubPath)
	if err != nil {
		return "", err
	}
	line := AllowedSignersLine(string(pub))
	return line, writeMode(filepath.Join(DefaultDir, "allowed_signers"), []byte(line), 0o644)
}

const installHint = "run `make install` from a clean vouch checkout, then `sudo /usr/local/bin/vouch setup-signer`"

var personShape = regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)

func validPerson(person string) error {
	if !personShape.MatchString(person) {
		return fmt.Errorf("invalid user name %q", person)
	}
	if _, err := user.Lookup(person); err != nil {
		return fmt.Errorf("unknown user %q: %w", person, err)
	}
	return nil
}

// rootOwned fails unless path is owned by root and not writable by group or others.
func rootOwned(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != 0 || fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s must be owned by root and not group or world writable: %s", path, installHint)
	}
	return nil
}

// writeMode replaces path atomically with data at mode, regardless of umask: it writes and syncs a
// temporary file in the same directory, then renames it over path.
func writeMode(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := writeSynced(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func writeSynced(f *os.File, data []byte, mode os.FileMode) error {
	defer f.Close()
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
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

// ensureDirs creates the signer's directories, owned by the signer identity. Each directory below
// DefaultDir is reached from its parent's descriptor without following a symlink, since the signer
// identity can write in those parents.
func ensureDirs() error {
	uid, gid, err := signerIDs()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(DefaultDir, 0o755); err != nil {
		return err
	}
	root, err := os.Open(DefaultDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := ownDir(root, 0o755, uid, gid); err != nil {
		return err
	}
	acks, err := ensureChildDir(root, "acks", 0o755, uid, gid)
	if err != nil {
		return err
	}
	acks.Close()
	passkeys, err := ensureChildDir(root, "passkeys", 0o755, uid, gid)
	if err != nil {
		return err
	}
	defer passkeys.Close()
	pending, err := ensureChildDir(passkeys, "pending", 0o700, uid, gid)
	if err != nil {
		return err
	}
	return pending.Close()
}

// ensureChildDir creates directory name in parent if missing, refusing a symlink, and sets its mode and
// owner through its descriptor, which it returns.
func ensureChildDir(parent *os.File, name string, mode os.FileMode, uid, gid int) (*os.File, error) {
	pfd := int(parent.Fd())
	if err := syscall.Mkdirat(pfd, name, uint32(mode)); err != nil && !errors.Is(err, syscall.EEXIST) {
		return nil, fmt.Errorf("%s/%s: %w", parent.Name(), name, err)
	}
	fd, err := syscall.Openat(pfd, name, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%s/%s must be a directory, not a symlink: %w", parent.Name(), name, err)
	}
	f := os.NewFile(uintptr(fd), filepath.Join(parent.Name(), name))
	if err := ownDir(f, mode, uid, gid); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func ownDir(f *os.File, mode os.FileMode, uid, gid int) error {
	if err := f.Chown(uid, gid); err != nil {
		return err
	}
	return f.Chmod(mode)
}

// DropToSigner makes the process the signer identity for good, so that what it writes in the signer dir
// is the signer's and it follows no link the signer planted with more rights than the signer has.
func DropToSigner() error {
	uid, gid, err := signerIDs()
	if err != nil {
		return err
	}
	if err := syscall.Setgroups([]int{gid}); err != nil {
		return err
	}
	if err := syscall.Setresgid(gid, gid, gid); err != nil {
		return err
	}
	return syscall.Setresuid(uid, uid, uid)
}

func ensureKey(ctx context.Context, rotate bool, now time.Time) error {
	key := filepath.Join(DefaultDir, "signing_key")
	if _, err := os.Stat(key); err == nil {
		_, pubErr := os.Stat(key + ".pub")
		if !rotate && pubErr == nil {
			return nil
		}
		if pubErr == nil {
			if err := os.Rename(key+".pub", key+".pub."+now.Format("20060102T150405")); err != nil {
				return err
			}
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
	if err := os.Chmod(filepath.Dir(SignerBin), 0o755); err != nil {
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
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	return os.Rename(tmp, SignerBin)
}

func installSudoers(ctx context.Context, person string) error {
	tmp := SudoersPath + ".new"
	if err := writeMode(tmp, []byte(Sudoers(person)), 0o440); err != nil {
		return err
	}
	if _, err := run.Cmd(ctx, time.Minute, "", nil, "visudo", "-cf", tmp); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("sudoers rule rejected: %w", err)
	}
	return os.Rename(tmp, SudoersPath)
}
