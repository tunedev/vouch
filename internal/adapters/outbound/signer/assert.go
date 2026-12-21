package signer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/tunedev/vouch/internal/core/review"
)

const (
	statementMaxAge  = 10 * time.Minute
	statementMaxSkew = time.Minute
)

type passkeyInput struct {
	Statement review.AckStatement `json:"statement"`
	Assertion json.RawMessage     `json:"assertion"`
}

// PasskeyAck records which passkey made the ack of review ReviewID, beside the ack in dir/acks; the
// review id is the record's file name.
type PasskeyAck struct {
	ReviewID   string    `json:"-"`
	Credential string    `json:"credential"`
	Label      string    `json:"label"`
	At         time.Time `json:"at"`
}

// PasskeyAcks lists the acks credential id made.
func PasskeyAcks(dir, id string) ([]PasskeyAck, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "acks", "*.passkey.json"))
	if err != nil {
		return nil, err
	}
	var acks []PasskeyAck
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var a PasskeyAck
		if err := json.Unmarshal(b, &a); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if a.Credential == id {
			a.ReviewID = strings.TrimSuffix(filepath.Base(path), ".passkey.json")
			acks = append(acks, a)
		}
	}
	return acks, nil
}

// SignWithPasskey verifies the sign-passkey body read from in, an active passkey's assertion over the
// SHA-256 of the re-encoded statement, and saves the credential's sign count. It then writes
// acks/<review id>.passkey.json naming the passkey and signs and writes the statement, removing the record
// if signing fails. It returns the armored signature and the passkey's label. The registry stays locked
// until the ack is written.
func SignWithPasskey(ctx context.Context, dir string, in io.Reader, now time.Time, timeout time.Duration) (sig []byte, label string, err error) {
	var input passkeyInput
	dec := json.NewDecoder(io.LimitReader(in, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		return nil, "", fmt.Errorf("sign-passkey input: %w", err)
	}
	st := input.Statement
	if err := st.Validate(); err != nil {
		return nil, "", err
	}
	if err := checkFresh(st.SignedAt, now); err != nil {
		return nil, "", err
	}
	body, _ := json.Marshal(st)
	unlock, err := lockRegistry(dir)
	if err != nil {
		return nil, "", err
	}
	defer unlock()
	pk, err := verifyAssertion(dir, body, input.Assertion)
	if err != nil {
		return nil, "", err
	}
	if err := writePasskey(dir, pk); err != nil {
		return nil, "", err
	}
	recPath := passkeyRecordPath(dir, st.ReviewID)
	rec, _ := json.Marshal(PasskeyAck{Credential: pk.ID(), Label: pk.Label, At: now})
	if err := writeMode(recPath, rec, 0o644); err != nil {
		return nil, "", err
	}
	if sig, err = signAndWrite(ctx, dir, body, st, timeout); err != nil {
		os.Remove(recPath)
		return nil, "", err
	}
	return sig, pk.Label, nil
}

func passkeyRecordPath(dir, reviewID string) string {
	return filepath.Join(dir, "acks", reviewID+".passkey.json")
}

// checkFresh requires signedAt within statementMaxAge before now and at most statementMaxSkew after it.
func checkFresh(signedAt, now time.Time) error {
	switch {
	case now.Sub(signedAt) > statementMaxAge:
		return fmt.Errorf("statement signed_at %s is more than 10 minutes old: reload the page and ack again", signedAt.Format(time.RFC3339))
	case signedAt.Sub(now) > statementMaxSkew:
		return fmt.Errorf("statement signed_at %s is more than a minute ahead of the signer's clock", signedAt.Format(time.RFC3339))
	}
	return nil
}

// verifyAssertion checks assertion against rp.json and the active passkeys, with the SHA-256 of body as the
// challenge and user presence and verification required. It returns the passkey with its updated sign
// count, refusing a count that went backwards.
func verifyAssertion(dir string, body, assertion []byte) (Passkey, error) {
	wa, err := relyingParty(dir)
	if err != nil {
		return Passkey{}, err
	}
	active, err := activePasskeys(dir)
	if err != nil {
		return Passkey{}, err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(assertion)
	if err != nil {
		return Passkey{}, fmt.Errorf("passkey assertion: %w", err)
	}
	sum := sha256.Sum256(body)
	user := vouchUser{}
	session := webauthn.SessionData{Challenge: base64.RawURLEncoding.EncodeToString(sum[:]), UserID: user.WebAuthnID(),
		UserVerification: protocol.VerificationRequired}
	for _, pk := range active {
		user.creds = append(user.creds, pk.Credential)
		session.AllowedCredentialIDs = append(session.AllowedCredentialIDs, pk.Credential.ID)
	}
	cred, err := wa.ValidateLogin(user, session, parsed)
	if err != nil {
		return Passkey{}, assertionError(err)
	}
	if flags := parsed.Response.AuthenticatorData.Flags; !flags.HasUserPresent() || !flags.HasUserVerified() {
		return Passkey{}, errors.New("passkey assertion: user presence and verification are required")
	}
	for _, pk := range active {
		if !bytes.Equal(pk.Credential.ID, cred.ID) {
			continue
		}
		if cred.Authenticator.CloneWarning {
			return Passkey{}, fmt.Errorf("passkey %s: sign count %d is not above the stored %d", pk.Label,
				parsed.Response.AuthenticatorData.Counter, pk.Authenticator.SignCount)
		}
		pk.Credential = *cred
		return pk, nil
	}
	return Passkey{}, errors.New("passkey assertion: unknown credential")
}

// assertionError wraps a go-webauthn error with its debug detail, which names the check that failed.
func assertionError(err error) error {
	if perr, ok := errors.AsType[*protocol.Error](err); ok && perr.DevInfo != "" {
		return fmt.Errorf("passkey assertion: %w: %s", err, perr.DevInfo)
	}
	return fmt.Errorf("passkey assertion: %w", err)
}

// activePasskeys lists the passkeys that may ack, refusing when there are none.
func activePasskeys(dir string) ([]Passkey, error) {
	pks, err := Passkeys(dir)
	if err != nil {
		return nil, err
	}
	var active []Passkey
	for _, pk := range pks {
		if pk.Active {
			active = append(active, pk)
		}
	}
	if len(active) == 0 {
		return nil, errors.New("no active passkey: run: sudo /usr/local/bin/vouch passkey add")
	}
	return active, nil
}
