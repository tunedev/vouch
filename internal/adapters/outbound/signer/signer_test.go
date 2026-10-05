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

func TestSignStatementReplacesStaleSignature(t *testing.T) {
	dir := keyDir(t)
	signDirect(t, dir, meta())
	signDirect(t, dir, meta())
	if !(Signer{Dir: dir, Timeout: time.Minute}).Verified(context.Background(), meta()) {
		t.Fatal("re-signed statement does not verify")
	}
}
