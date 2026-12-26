package signer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"
	"github.com/tunedev/vouch/internal/core/review"
)

// device is a virtual authenticator holding one credential enrolled in dir.
type device struct {
	dir  string
	auth virtualwebauthn.Authenticator
	cred virtualwebauthn.Credential
	id   string
}

// enrollDevice enrolls a new credential labelled label in dir, active when active is set.
func enrollDevice(t *testing.T, dir, label string, auth virtualwebauthn.Authenticator, active bool) *device {
	t.Helper()
	token, err := NewEnrollment(dir, label, now)
	if err != nil {
		t.Fatal(err)
	}
	cred := virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2)
	pk, err := Enroll(dir, bytes.NewReader(attestCred(t, testRP, auth, cred, token)), now)
	if err != nil {
		t.Fatal(err)
	}
	if active {
		if err := Activate(dir, pk.ID()); err != nil {
			t.Fatal(err)
		}
	}
	return &device{dir: dir, auth: auth, cred: cred, id: pk.ID()}
}

// ipad is an active passkey labelled ipad in a signer dir with a signing key.
func ipad(t *testing.T) *device {
	t.Helper()
	dir := keyDir(t)
	if err := WriteRP(dir, RP{ID: testRP.ID, Origin: testRP.Origin}); err != nil {
		t.Fatal(err)
	}
	return enrollDevice(t, dir, "ipad", virtualwebauthn.NewAuthenticator(), true)
}

// assertBody returns a sign-passkey body carrying st, with d's assertion at counter over the hash of
// json.Marshal(signed).
func (d *device) assertBody(t *testing.T, st, signed review.AckStatement, counter uint32) []byte {
	t.Helper()
	b, _ := json.Marshal(signed)
	sum := sha256.Sum256(b)
	cred := d.cred
	cred.Counter = counter
	resp := virtualwebauthn.CreateAssertionResponse(testRP, d.auth, cred,
		virtualwebauthn.AssertionOptions{Challenge: sum[:], RelyingPartyID: testRP.ID})
	body, _ := json.Marshal(map[string]any{"statement": st, "assertion": json.RawMessage(resp)})
	return body
}

func (d *device) ack(t *testing.T, st review.AckStatement, counter uint32, at time.Time) ([]byte, string, error) {
	t.Helper()
	return SignWithPasskey(context.Background(), d.dir, bytes.NewReader(d.assertBody(t, st, st, counter)), at, time.Minute)
}

func statement(m review.Meta, at time.Time) review.AckStatement { return review.NewAckStatement(m, at) }

// signedAt has nanoseconds, as NewAckStatement keeps them.
var signedAt = now.Add(-2*time.Minute + 123456789*time.Nanosecond)

func noAck(t *testing.T, dir, id string) {
	t.Helper()
	for _, ext := range []string{".json", ".json.sig", ".passkey.json"} {
		if _, err := os.Stat(filepath.Join(dir, "acks", id+ext)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("acks/%s%s exists after a refused ack (%v)", id, ext, err)
		}
	}
}

func refusedAck(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("SignWithPasskey error %v, want one containing %q", err, want)

	}
}

func TestPasskeyAckVerifies(t *testing.T) {
	d := ipad(t)
	sig, label, err := d.ack(t, statement(meta(), signedAt), 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if label != "ipad" || !bytes.Contains(sig, []byte("BEGIN SSH SIGNATURE")) {
		t.Fatalf("label %q, signature %q", label, sig)
	}
	if !(Signer{Dir: d.dir, Timeout: time.Minute}).Verified(context.Background(), meta()) {
		t.Fatal("passkey ack does not verify")
	}
	var rec struct {
		Credential string    `json:"credential"`
		Label      string    `json:"label"`
		At         time.Time `json:"at"`
	}
	b, err := os.ReadFile(filepath.Join(d.dir, "acks", meta().ID+".passkey.json"))
	if err != nil || json.Unmarshal(b, &rec) != nil || rec.Credential != d.id || rec.Label != "ipad" || !rec.At.Equal(now) {
		t.Fatalf("passkey record %s (%v), want credential %s, label ipad, at %v", b, err, d.id, now)
	}
}

func TestPasskeyAckRefusesAnotherStatement(t *testing.T) {
	d := ipad(t)
	other := meta()
	other.Key = "cccccccccccc-dddddddddddd"
	body := d.assertBody(t, statement(other, signedAt), statement(meta(), signedAt), 1)
	_, _, err := SignWithPasskey(context.Background(), d.dir, bytes.NewReader(body), now, time.Minute)
	refusedAck(t, err, "challenge")
	noAck(t, d.dir, meta().ID)
}

func TestPasskeyAckRefusesAnInactivePasskey(t *testing.T) {
	d := ipad(t)
	inactive := enrollDevice(t, d.dir, "android", virtualwebauthn.NewAuthenticator(), false)
	_, _, err := inactive.ack(t, statement(meta(), signedAt), 1, now)
	refusedAck(t, err, "not owned by the user")
	noAck(t, d.dir, meta().ID)
}

func TestPasskeyAckRefusesAStaleStatement(t *testing.T) {
	d := ipad(t)
	_, _, err := d.ack(t, statement(meta(), now.Add(-11*time.Minute)), 1, now)
	refusedAck(t, err, "reload the page")
	_, _, err = d.ack(t, statement(meta(), now.Add(2*time.Minute)), 2, now)
	refusedAck(t, err, "ahead")
	noAck(t, d.dir, meta().ID)
	if _, _, err := d.ack(t, statement(meta(), now.Add(-9*time.Minute)), 3, now); err != nil {
		t.Fatalf("a 9-minute-old statement was refused: %v", err)
	}
}

func TestPasskeyAckRefusesWithoutUserVerification(t *testing.T) {
	d := ipad(t)
	d.auth.Options.UserNotVerified = true
	_, _, err := d.ack(t, statement(meta(), signedAt), 1, now)
	refusedAck(t, err, "User verification required")
	noAck(t, d.dir, meta().ID)
}

func TestPasskeyAckRefusesACounterThatGoesBack(t *testing.T) {
	d := ipad(t)
	if _, _, err := d.ack(t, statement(meta(), signedAt), 5, now); err != nil {
		t.Fatal(err)
	}
	other := meta()
	other.ID = "2026-10-05T101600.000-local-feat-0cab559"
	_, _, err := d.ack(t, statement(other, signedAt), 3, now)
	refusedAck(t, err, "sign count")
	noAck(t, d.dir, other.ID)

	synced := ipad(t)
	for _, m := range []review.Meta{meta(), other} {
		if _, _, err := synced.ack(t, statement(m, signedAt), 0, now); err != nil {
			t.Fatalf("a zero counter after zero was refused: %v", err)
		}
	}
}

// TestTwoPasskeyAcksAtOnceKeepTheHigherCount races counters 6 and 7 from one credential: the higher always signs,
// the lower signs unless it reached the registry second, and the stored count ends at the higher.
func TestTwoPasskeyAcksAtOnceKeepTheHigherCount(t *testing.T) {
	d := ipad(t)
	for round := range uint32(5) {
		low, high := 6+2*round, 7+2*round
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i, counter := range []uint32{low, high} {
			m := meta()
			m.ID = "2026-10-05T1016" + string(rune('0'+round)) + string(rune('0'+i)) + ".000-local-feat-0cab559"
			body := d.assertBody(t, statement(m, signedAt), statement(m, signedAt), counter)
			wg.Go(func() {
				_, _, errs[i] = SignWithPasskey(context.Background(), d.dir, bytes.NewReader(body), now, time.Minute)
			})
		}
		wg.Wait()
		if errs[1] != nil {
			t.Fatalf("round %d: counter %d refused: %v", round, high, errs[1])
		}
		if errs[0] != nil && !strings.Contains(errs[0].Error(), "sign count") {
			t.Fatalf("round %d: counter %d failed with %v", round, low, errs[0])
		}
		pk, err := readPasskey(filepath.Join(passkeysDir(d.dir), d.id+".json"))
		if err != nil || pk.Authenticator.SignCount != high || pk.Label != "ipad" || !pk.Active {
			t.Fatalf("round %d: stored %s active=%v count %d (%v), want active ipad at count %d", round, pk.Label, pk.Active, pk.Authenticator.SignCount, err, high)
		}
	}
}

func TestPostSignerUsesTheSignerWebhook(t *testing.T) {
	dir := t.TempDir()
	if err := PostSigner(context.Background(), dir, "x"); err == nil || !strings.Contains(err.Error(), "no signer webhook") {
		t.Fatalf("PostSigner without a webhook: %v", err)
	}
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Content string }
		json.NewDecoder(r.Body).Decode(&body)
		got <- body.Content
	}))
	defer srv.Close()
	os.WriteFile(filepath.Join(dir, "discord_webhook"), []byte(srv.URL+"\n"), 0o600)
	if err := PostSigner(context.Background(), dir, "acme/widget review r1 acked with passkey ipad"); err != nil {
		t.Fatal(err)
	}
	if c := <-got; c != "acme/widget review r1 acked with passkey ipad" {
		t.Fatalf("posted %q", c)
	}
}

func TestPasskeyAckWithoutItsRecordLeavesNoAck(t *testing.T) {
	d := ipad(t)
	os.MkdirAll(filepath.Join(d.dir, "acks", meta().ID+".passkey.json", "x"), 0o755)
	if _, _, err := d.ack(t, statement(meta(), signedAt), 1, now); err == nil {
		t.Fatal("an ack whose record could not be written succeeded")
	}
	for _, ext := range []string{".json", ".json.sig"} {
		if _, err := os.Stat(filepath.Join(d.dir, "acks", meta().ID+ext)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("acks/%s%s exists without its passkey record (%v)", meta().ID, ext, err)
		}
	}
}

func TestPasskeyAckThatFailsToSignLeavesNoRecord(t *testing.T) {
	d := ipad(t)
	os.Remove(filepath.Join(d.dir, "signing_key"))
	if _, _, err := d.ack(t, statement(meta(), signedAt), 1, now); err == nil {
		t.Fatal("signed without a key")
	}
	noAck(t, d.dir, meta().ID)
}

func TestPasswordAckDropsThePasskeyRecord(t *testing.T) {
	d := ipad(t)
	if _, _, err := d.ack(t, statement(meta(), signedAt), 1, now); err != nil {
		t.Fatal(err)
	}
	signDirect(t, d.dir, meta())
	if acks, err := PasskeyAcks(d.dir, d.id); err != nil || len(acks) != 0 {
		t.Fatalf("a password ack is still attributed to the passkey: %v %v", acks, err)
	}
}
