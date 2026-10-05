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
