package signer

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

// pending is an enrollment in progress.
type pending struct {
	Expires time.Time `json:"expires"`
	Label   string    `json:"label"`
}

// used is a consumed enrollment: the credential it created, and whether a second response arrived.
type used struct {
	Credential string `json:"credential"`
	Raced      bool   `json:"raced"`
}

// EnrollState is what arrived for an enrollment token.
type EnrollState struct {
	Credentials []string
	Raced       bool
}

type enrollInput struct {
	Token    string          `json:"token"`
	Response json.RawMessage `json:"response"`
}

// vouchUser is the single WebAuthn user every passkey belongs to, holding the credentials it may log in with.
type vouchUser struct{ creds []webauthn.Credential }

func (vouchUser) WebAuthnID() []byte                           { return []byte("vouch") }
func (vouchUser) WebAuthnName() string                         { return "vouch" }
func (vouchUser) WebAuthnDisplayName() string                  { return "vouch" }
func (u vouchUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func pendingPath(dir, token string) string {
	sum := sha256.Sum256([]byte(token))
	return filepath.Join(pendingDir(dir), hex.EncodeToString(sum[:]))
}

// NewEnrollment records an enrollment for label, valid for EnrollWindow from now, and returns its token.
func NewEnrollment(dir, label string, now time.Time) (string, error) {
	if err := ensureRegistry(dir); err != nil {
		return "", err
	}
	raw := make([]byte, 32)
	rand.Read(raw)
	token := base64.RawURLEncoding.EncodeToString(raw)
	b, _ := json.Marshal(pending{Expires: now.Add(EnrollWindow), Label: label})
	return token, writeOwned(pendingPath(dir, token), b, 0o600)
}

// Enroll verifies the passkey-enroll body read from in against rp.json and the token's pending enrollment,
// and stores the new credential inactive. A token already used is marked raced and refused.
func Enroll(dir string, in io.Reader, now time.Time) (Passkey, error) {
	var input enrollInput
	dec := json.NewDecoder(io.LimitReader(in, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		return Passkey{}, fmt.Errorf("enrollment: %w", err)
	}
	unlock, err := lockRegistry(dir)
	if err != nil {
		return Passkey{}, err
	}
	defer unlock()
	path := pendingPath(dir, input.Token)
	if err := markRaced(path + ".used"); !errors.Is(err, fs.ErrNotExist) {
		return Passkey{}, errors.Join(errors.New("enrollment token already used"), err)
	}
	p, err := readPending(path, now)
	if err != nil {
		return Passkey{}, err
	}
	cred, err := verifyCreation(dir, input)
	if err != nil {
		return Passkey{}, err
	}
	pk := Passkey{Credential: *cred, Label: p.Label, AddedAt: now}
	if err := storeNew(dir, pk); err != nil {
		return Passkey{}, err
	}
	b, _ := json.Marshal(used{Credential: pk.ID()})
	if err := writeMode(path+".used", b, 0o600); err != nil {
		return Passkey{}, err
	}
	return pk, os.Remove(path)
}

// Enrollment reports the credentials that arrived for token and whether the enrollment was raced.
func Enrollment(dir, token string) (EnrollState, error) {
	var u used
	b, err := os.ReadFile(pendingPath(dir, token) + ".used")
	if errors.Is(err, fs.ErrNotExist) {
		return EnrollState{}, nil
	}
	if err != nil {
		return EnrollState{}, err
	}
	if err := json.Unmarshal(b, &u); err != nil {
		return EnrollState{}, err
	}
	return EnrollState{Credentials: []string{u.Credential}, Raced: u.Raced}, nil
}

// markRaced sets raced on the used record at path; it returns fs.ErrNotExist when there is none.
func markRaced(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var u used
	if err := json.Unmarshal(b, &u); err != nil {
		return err
	}
	u.Raced = true
	b, _ = json.Marshal(u)
	return writeMode(path, b, 0o600)
}

func readPending(path string, now time.Time) (pending, error) {
	var p pending
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return p, errors.New("unknown enrollment token")
	}
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, err
	}
	if !now.Before(p.Expires) {
		return p, errors.New("enrollment token expired")
	}
	return p, nil
}

// verifyCreation checks the creation response against rp.json, with the token as the challenge and user
// verification required.
func verifyCreation(dir string, input enrollInput) (*webauthn.Credential, error) {
	wa, err := relyingParty(dir)
	if err != nil {
		return nil, err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(input.Response)
	if err != nil {
		return nil, fmt.Errorf("passkey response: %w", err)
	}
	session := webauthn.SessionData{Challenge: input.Token, UserID: vouchUser{}.WebAuthnID(),
		UserVerification: protocol.VerificationRequired, CredParams: webauthn.CredentialParametersDefault()}
	cred, err := wa.CreateCredential(vouchUser{}, session, parsed)
	if err != nil {
		return nil, fmt.Errorf("passkey response: %w", err)
	}
	return cred, nil
}

// relyingParty is the WebAuthn relying party rp.json describes.
func relyingParty(dir string) (*webauthn.WebAuthn, error) {
	rp, err := ReadRP(dir)
	if err != nil {
		return nil, err
	}
	return webauthn.New(&webauthn.Config{RPID: rp.ID, RPDisplayName: "vouch", RPOrigins: []string{rp.Origin}})
}

// storeNew writes pk, refusing to replace an existing credential file.
func storeNew(dir string, pk Passkey) error {
	path, err := passkeyPath(dir, pk.ID())
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("credential %s is already enrolled", pk.ID())
	}
	return writePasskey(dir, pk)
}
