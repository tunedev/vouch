package signer

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSudoersAllowsPasskeyCommandsWithoutPassword(t *testing.T) {
	got := Sudoers("tunedev")
	want := "Defaults!/usr/local/lib/vouch/vouch-sign timestamp_timeout=0\n" +
		"tunedev ALL=(vouchack) /usr/local/lib/vouch/vouch-sign sign\n" +
		"tunedev ALL=(vouchack) NOPASSWD: /usr/local/lib/vouch/vouch-sign sign-passkey, /usr/local/lib/vouch/vouch-sign passkey-enroll\n"
	if got != want {
		t.Fatalf("sudoers:\n%s\nwant:\n%s", got, want)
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
	if _, err := Setup(context.Background(), "nobody", "/bin/true", false, time.Now()); err == nil || !strings.Contains(err.Error(), "sudo /usr/local/bin/vouch setup-signer") {
		t.Fatalf("got %v", err)
	}
}

func TestRootOwnedRefusesUserOwnedFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	f := filepath.Join(t.TempDir(), "vouch")
	os.WriteFile(f, nil, 0o755)
	if err := rootOwned(f); err == nil || !strings.Contains(err.Error(), "/usr/local/bin/vouch") {
		t.Fatalf("got %v", err)
	}
}

func TestPersonShape(t *testing.T) {
	for _, ok := range []string{"tunedev", "_a", "a-b_1"} {
		if !personShape.MatchString(ok) {
			t.Errorf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"", "Root", "a b", "a\nALL", "-a", "a;b", "1a"} {
		if personShape.MatchString(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestWriteModeReplacesTheFileWhole(t *testing.T) {
	dir := t.TempDir()
	path, link := filepath.Join(dir, "f.json"), filepath.Join(dir, "reader-view")
	if err := writeMode(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, link); err != nil {
		t.Fatal(err)
	}
	if err := writeMode(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(link); string(b) != "old" {
		t.Fatalf("the old file was rewritten in place: %q", b)
	}
	fi, err := os.Stat(path)
	if b, _ := os.ReadFile(path); err != nil || string(b) != "new" || fi.Mode().Perm() != 0o600 {
		t.Fatalf("new file %q, %v, %v", b, fi, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Fatalf("temp files left: %v", entries)
	}
}

func TestEnsureChildDirRefusesASymlink(t *testing.T) {
	dir := t.TempDir()
	os.Symlink(t.TempDir(), filepath.Join(dir, "passkeys"))
	parent, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	if f, err := ensureChildDir(parent, "passkeys", 0o700, os.Getuid(), os.Getgid()); err == nil {
		f.Close()
		t.Fatal("a symlinked directory was accepted")
	}
	f, err := ensureChildDir(parent, "acks", 0o700, os.Getuid(), os.Getgid())
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if fi, err := os.Lstat(filepath.Join(dir, "acks")); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("acks: %v %v", fi, err)
	}
}

func TestKeyFilesRefuseASymlink(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "shadow")
	os.WriteFile(secret, []byte("root:secret\n"), 0o600)
	for _, name := range []string{"signing_key", "signing_key.pub"} {
		dir := t.TempDir()
		if name == "signing_key.pub" {
			os.WriteFile(filepath.Join(dir, "signing_key"), []byte("key"), 0o600)
		}
		os.Symlink(secret, filepath.Join(dir, name))
		root, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err := ensureKey(context.Background(), root, false, time.Now()); err == nil {
			t.Errorf("ensureKey accepted a symlinked %s", name)
		}
		if pub, err := readPub(root); err == nil {
			t.Errorf("readPub followed a symlinked %s: %q", name, pub)
		}
		fi, _ := os.Stat(secret)
		if b, _ := os.ReadFile(secret); string(b) != "root:secret\n" || fi.Mode().Perm() != 0o600 {
			t.Fatalf("the symlink target was changed through %s: %q %v", name, b, fi.Mode())
		}
	}
}

func TestEnsureKeyMakesAKeyPairReadPubReads(t *testing.T) {
	dir := t.TempDir()
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := ensureKey(context.Background(), root, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	pub, err := readPub(root)
	if err != nil || !strings.HasPrefix(string(pub), "ssh-ed25519 ") {
		t.Fatalf("public key %q, %v", pub, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "signing_key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("private key %v %v", fi, err)
	}
}

func TestReadPubReportsAMissingKeyAsMissing(t *testing.T) {
	root, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := readPub(root); err == nil || !errors.Is(err, fs.ErrNotExist) || strings.Contains(err.Error(), "symlink") {
		t.Fatalf("got %v", err)
	}
}
