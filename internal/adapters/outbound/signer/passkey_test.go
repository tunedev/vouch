package signer

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"
)

var testRP = virtualwebauthn.RelyingParty{ID: "pc.tail.ts.net", Name: "vouch", Origin: "https://pc.tail.ts.net"}

var now = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

// registry creates a signer dir whose rp.json names testRP.
func registry(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := WriteRP(dir, RP{ID: testRP.ID, Origin: testRP.Origin}); err != nil {
		t.Fatal(err)
	}
	return dir
}

// attestWith returns a passkey-enroll body: auth's attestation for rp with challenge = token.
func attestWith(t *testing.T, rp virtualwebauthn.RelyingParty, auth virtualwebauthn.Authenticator, token string) []byte {
	return attestCred(t, rp, auth, virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2), token)
}

// attestCred is attestWith for a given virtual credential.
func attestCred(t *testing.T, rp virtualwebauthn.RelyingParty, auth virtualwebauthn.Authenticator, cred virtualwebauthn.Credential, token string) []byte {
	t.Helper()
	challenge, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		t.Fatal(err)
	}
	resp := virtualwebauthn.CreateAttestationResponse(rp, auth, cred, virtualwebauthn.AttestationOptions{
		Challenge: challenge, RelyingPartyID: rp.ID, RelyingPartyName: rp.Name, UserID: "vouch", UserName: "vouch",
	})
	body, _ := json.Marshal(map[string]any{"token": token, "response": json.RawMessage(resp)})
	return body
}

func attest(t *testing.T, rp virtualwebauthn.RelyingParty, token string) []byte {
	return attestWith(t, rp, virtualwebauthn.NewAuthenticator(), token)
}

func newToken(t *testing.T, dir string) string {
	t.Helper()
	token, err := NewEnrollment(dir, "ipad", now)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func passkeys(t *testing.T, dir string) []Passkey {
	t.Helper()
	pks, err := Passkeys(dir)
	if err != nil {
		t.Fatal(err)
	}
	return pks
}

func refused(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Enroll error %v, want one containing %q", err, want)
	}
}

func TestEnrollStoresAnInactivePasskey(t *testing.T) {
	dir := registry(t)
	token := newToken(t, dir)
	pk, err := Enroll(dir, bytes.NewReader(attest(t, testRP, token)), now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	pks := passkeys(t, dir)
	if len(pks) != 1 || pks[0].ID() != pk.ID() || pks[0].Label != "ipad" || pks[0].Active || len(pks[0].PublicKey) == 0 {
		t.Fatalf("registry holds %+v, want one inactive ipad passkey %s", pks, pk.ID())
	}
	st, err := Enrollment(dir, token)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Credentials) != 1 || st.Credentials[0] != pk.ID() || st.Raced {
		t.Fatalf("enrollment state %+v, want credential %s, not raced", st, pk.ID())
	}
	fi, err := os.Stat(filepath.Join(dir, "passkeys", pk.ID()+".json"))
	if err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("credential file: %v %v", fi, err)
	}
}

func TestEnrollRefusesAnExpiredToken(t *testing.T) {
	dir := registry(t)
	token := newToken(t, dir)
	_, err := Enroll(dir, bytes.NewReader(attest(t, testRP, token)), now.Add(11*time.Minute))
	refused(t, err, "expired")
	if pks := passkeys(t, dir); len(pks) != 0 {
		t.Fatalf("passkeys written: %+v", pks)
	}
}

func TestEnrollRefusesAnUnknownToken(t *testing.T) {
	dir := registry(t)
	newToken(t, dir)
	other := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	_, err := Enroll(dir, bytes.NewReader(attest(t, testRP, other)), now)
	refused(t, err, "unknown enrollment token")
	if pks := passkeys(t, dir); len(pks) != 0 {
		t.Fatalf("passkeys written: %+v", pks)
	}
}

func TestASecondEnrollMarksTheTokenRaced(t *testing.T) {
	dir := registry(t)
	token := newToken(t, dir)
	first, err := Enroll(dir, bytes.NewReader(attest(t, testRP, token)), now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Enroll(dir, bytes.NewReader(attest(t, testRP, token)), now)
	refused(t, err, "already used")
	st, err := Enrollment(dir, token)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Raced || len(st.Credentials) != 1 || st.Credentials[0] != first.ID() {
		t.Fatalf("enrollment state %+v, want raced with credential %s", st, first.ID())
	}
	if pks := passkeys(t, dir); len(pks) != 1 {
		t.Fatalf("registry holds %d passkeys, want 1", len(pks))
	}
}

func TestEnrollRefusesWithoutUserVerification(t *testing.T) {
	dir := registry(t)
	token := newToken(t, dir)
	auth := virtualwebauthn.NewAuthenticatorWithOptions(virtualwebauthn.AuthenticatorOptions{UserNotVerified: true})
	_, err := Enroll(dir, bytes.NewReader(attestWith(t, testRP, auth, token)), now)
	refused(t, err, "validating the authenticator response")
	if pks := passkeys(t, dir); len(pks) != 0 {
		t.Fatalf("passkeys written: %+v", pks)
	}
}

func TestEnrollRefusesTheWrongOrigin(t *testing.T) {
	dir := registry(t)
	token := newToken(t, dir)
	evil := testRP
	evil.Origin = "https://evil.ts.net"
	_, err := Enroll(dir, bytes.NewReader(attest(t, evil, token)), now)
	refused(t, err, "origin")
	if pks := passkeys(t, dir); len(pks) != 0 {
		t.Fatalf("passkeys written: %+v", pks)
	}
}

func TestRemoveStaleInactiveKeepsActiveAndFresh(t *testing.T) {
	dir := registry(t)
	enroll := func(at time.Time) Passkey {
		t.Helper()
		token, err := NewEnrollment(dir, "ipad", at)
		if err != nil {
			t.Fatal(err)
		}
		pk, err := Enroll(dir, bytes.NewReader(attest(t, testRP, token)), at)
		if err != nil {
			t.Fatal(err)
		}
		return pk
	}
	stale, active, fresh := enroll(now), enroll(now), enroll(now.Add(5*time.Minute))
	if err := Activate(dir, active.ID()); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleInactive(dir, now.Add(12*time.Minute)); err != nil {
		t.Fatal(err)
	}
	left := map[string]bool{}
	for _, pk := range passkeys(t, dir) {
		left[pk.ID()] = pk.Active
	}
	if _, ok := left[stale.ID()]; ok || !left[active.ID()] || len(left) != 2 {
		t.Fatalf("left %v; want active %s (active) and fresh %s, not stale %s", left, active.ID(), fresh.ID(), stale.ID())
	}
	if _, ok := left[fresh.ID()]; !ok {
		t.Fatalf("fresh passkey %s removed", fresh.ID())
	}
}

func TestRemoveStaleInactiveSweepsOldEnrollments(t *testing.T) {
	dir := registry(t)
	unused, err := NewEnrollment(dir, "ipad", now)
	if err != nil {
		t.Fatal(err)
	}
	usedToken := newToken(t, dir)
	if _, err := Enroll(dir, bytes.NewReader(attest(t, testRP, usedToken)), now); err != nil {
		t.Fatal(err)
	}
	fresh := newToken(t, dir)
	old := []string{pendingPath(dir, unused), pendingPath(dir, usedToken) + ".used"}
	for _, path := range old {
		if err := os.Chtimes(path, now.Add(-11*time.Minute), now.Add(-11*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	os.Chtimes(pendingPath(dir, fresh), now, now)
	if err := RemoveStaleInactive(dir, now); err != nil {
		t.Fatal(err)
	}
	for _, path := range old {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s kept (%v)", filepath.Base(path), err)
		}
	}
	if _, err := os.Stat(pendingPath(dir, fresh)); err != nil {
		t.Errorf("fresh enrollment removed: %v", err)
	}
}

func TestRemovePasskeyRefusesNonCanonicalIDs(t *testing.T) {
	dir := registry(t)
	for _, id := range []string{"rp", "", "a", "AB"} {
		if err := RemovePasskey(dir, id); err == nil || !strings.Contains(err.Error(), "invalid credential id") {
			t.Fatalf("RemovePasskey(%q) = %v, want invalid credential id", id, err)
		}
	}
	if _, err := ReadRP(dir); err != nil {
		t.Fatalf("rp.json gone: %v", err)
	}
}
