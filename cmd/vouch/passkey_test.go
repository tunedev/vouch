package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"
	"github.com/tunedev/vouch/internal/core/review"
)

// discordFake is a Discord webhook that records each message's content and answers with status.
type discordFake struct {
	mu     sync.Mutex
	msgs   []string
	status int
	url    string
}

func newDiscord(t *testing.T, status int) *discordFake {
	d := &discordFake{status: status}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var m struct{ Content string }
		json.NewDecoder(r.Body).Decode(&m)
		d.mu.Lock()
		d.msgs = append(d.msgs, m.Content)
		status := d.status
		d.mu.Unlock()
		rw.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	d.url = srv.URL + "/api/webhooks/1/secret"
	return d
}

func (d *discordFake) setStatus(status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status = status
}

func (d *discordFake) messages() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.msgs)
}

// passkeySigner is a signer dir whose webhook is a fake Discord answering status.
func (w *world) passkeySigner(status int) (string, *discordFake) {
	dir := w.signer()
	d := newDiscord(w.t, status)
	if err := os.WriteFile(filepath.Join(dir, "discord_webhook"), []byte(d.url+"\n"), 0o600); err != nil {
		w.t.Fatal(err)
	}
	return dir, d
}

var localRP = virtualwebauthn.RelyingParty{ID: "localhost", Name: "vouch", Origin: "https://localhost"}

// device is a virtual authenticator with one credential.
type device struct {
	auth virtualwebauthn.Authenticator
	cred virtualwebauthn.Credential
}

func newDevice() device {
	return device{virtualwebauthn.NewAuthenticator(), virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2)}
}

// enrollBody is the passkey-enroll stdin: d's attestation for localRP with challenge = token.
func (d device) enrollBody(t *testing.T, token string) string {
	t.Helper()
	challenge, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		t.Fatal(err)
	}
	resp := virtualwebauthn.CreateAttestationResponse(localRP, d.auth, d.cred, virtualwebauthn.AttestationOptions{
		Challenge: challenge, RelyingPartyID: localRP.ID, RelyingPartyName: localRP.Name, UserID: "vouch", UserName: "vouch",
	})
	b, _ := json.Marshal(map[string]any{"token": token, "response": json.RawMessage(resp)})
	return string(b)
}

// assertBody is the sign-passkey stdin: st with d's assertion over the hash of its encoding.
func (d device) assertBody(st review.AckStatement, counter uint32) string {
	b, _ := json.Marshal(st)
	sum := sha256.Sum256(b)
	cred := d.cred
	cred.Counter = counter
	resp := virtualwebauthn.CreateAssertionResponse(localRP, d.auth, cred,
		virtualwebauthn.AssertionOptions{Challenge: sum[:], RelyingPartyID: localRP.ID})
	body, _ := json.Marshal(map[string]any{"statement": st, "assertion": json.RawMessage(resp)})
	return string(body)
}

// terminal makes a file holding input the world's terminal.
func (w *world) terminal(input string) {
	w.t.Helper()
	path := filepath.Join(w.t.TempDir(), "tty")
	if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
		w.t.Fatal(err)
	}
	w.env = append(w.env, "VOUCH_TTY="+path)
}

// liveTerminal makes a fifo the world's terminal and returns its write end, opened read-write so that
// neither side blocks on open.
func (w *world) liveTerminal() *os.File {
	w.t.Helper()
	path := filepath.Join(w.t.TempDir(), "tty")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		w.t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { f.Close() })
	w.env = append(w.env, "VOUCH_TTY="+path)
	return f
}

// adding is a running passkey add whose enrollment link has been printed.
type adding struct {
	cmd    *exec.Cmd
	tty    *os.File
	stdout *bufio.Reader
	stderr *bytes.Buffer
	token  string
}

func (w *world) startAdd(args ...string) *adding {
	w.t.Helper()
	tty := w.liveTerminal()
	c := exec.Command(bin, append([]string{"passkey", "add"}, args...)...)
	c.Dir, c.Env = w.checkout, w.env
	pipe, _ := c.StdoutPipe()
	a := &adding{cmd: c, tty: tty, stdout: bufio.NewReader(pipe), stderr: &bytes.Buffer{}}
	c.Stderr = a.stderr
	if err := c.Start(); err != nil {
		w.t.Fatal(err)
	}
	for {
		line, err := a.stdout.ReadString('\n')
		if _, token, ok := strings.Cut(strings.TrimSpace(line), "https://localhost/enroll#"); ok {
			a.token = token
			return a
		}
		if err != nil {
			c.Wait()
			w.t.Fatalf("no enrollment link: %v\n%s", err, a.stderr)
		}
	}
}

// finish writes input to the terminal, closes it and waits for passkey add to exit.
func (a *adding) finish(input string) (string, string, int) {
	io.WriteString(a.tty, input)
	a.tty.Close()
	rest, _ := io.ReadAll(a.stdout)
	err := a.cmd.Wait()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	}
	return string(rest), a.stderr.String(), code
}

// addPasskey enrolls and activates d labelled label, returning its credential id.
func (w *world) addPasskey(d device, label string) string {
	w.t.Helper()
	a := w.startAdd("--label", label, "--rp-id", "localhost")
	id, errOut, code := w.vouch(d.enrollBody(w.t, a.token), "passkey-enroll")
	if code != 0 {
		w.t.Fatalf("passkey-enroll: %d %s", code, errOut)
	}
	if out, errOut, code := a.finish("\n"); code != 0 {
		w.t.Fatalf("passkey add: %d %s %s", code, out, errOut)
	}
	return strings.TrimSpace(id)
}

func (w *world) passkeyList() string {
	w.t.Helper()
	out, errOut, code := w.vouch("", "passkey", "list")
	if code != 0 {
		w.t.Fatalf("passkey list: %d %s", code, errOut)
	}
	return out
}

func TestPasskeyWebhookNeedsConfirmation(t *testing.T) {
	w := newWorld(t)
	dir := w.signer()
	d := newDiscord(t, http.StatusNoContent)
	w.terminal(d.url + "\nn\n")
	if _, _, code := w.vouch("", "passkey", "webhook"); code != 1 {
		t.Fatalf("declined: exit %d", code)
	}
	if w.exists(filepath.Join(dir, "discord_webhook")) {
		t.Fatal("webhook saved without confirmation")
	}
	d2 := newDiscord(t, http.StatusNoContent)
	w.terminal(d2.url + "\ny\n")
	if out, errOut, code := w.vouch("", "passkey", "webhook"); code != 0 {
		t.Fatalf("confirmed: %d %s %s", code, out, errOut)
	}
	fi, err := os.Stat(filepath.Join(dir, "discord_webhook"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("webhook file %v %v", fi, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "discord_webhook")); strings.TrimSpace(string(b)) != d2.url {
		t.Fatalf("webhook file holds %q", b)
	}
	if len(d.messages()) != 1 || len(d2.messages()) != 1 {
		t.Fatalf("test messages %q %q, want one each", d.messages(), d2.messages())
	}
}

func TestPasskeyWebhookRefusesTheGateWebhook(t *testing.T) {
	w := newWorld(t)
	dir := w.signer()
	d := newDiscord(t, http.StatusNoContent)
	os.MkdirAll(w.home, 0o755)
	gate := filepath.Join(w.home, "discord_webhook")
	os.WriteFile(gate, []byte("https://discord.com/api/webhooks/1/secret\n"), 0o600)
	w.terminal(d.url + "/?wait=true\ny\n")
	_, errOut, code := w.vouch("", "passkey", "webhook")
	if code != 1 || !strings.Contains(errOut, "create a separate webhook") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if w.exists(filepath.Join(dir, "discord_webhook")) || len(d.messages()) != 0 {
		t.Fatalf("the gate's webhook was used for the signer: %q", d.messages())
	}
	os.WriteFile(gate, []byte("https://discord.com/api/webhooks/2/other\n"), 0o600)
	w.terminal(d.url + "\ny\n")
	if out, errOut, code := w.vouch("", "passkey", "webhook"); code != 0 {
		t.Fatalf("another webhook was refused: %d %s %s", code, out, errOut)
	}
}

func TestGateWebhookReadsOnlyARegularFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("VOUCH_HOME", home)
	target := filepath.Join(t.TempDir(), "url")
	os.WriteFile(target, []byte("https://discord.com/api/webhooks/1/secret\n"), 0o600)
	os.Symlink(target, filepath.Join(home, "discord_webhook"))
	if got := gateWebhook(); got != "" {
		t.Fatalf("a symlinked gate webhook was read: %q", got)
	}
	os.Remove(filepath.Join(home, "discord_webhook"))
	if err := syscall.Mkfifo(filepath.Join(home, "discord_webhook"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() { done <- gateWebhook() }()
	select {
	case got := <-done:
		if got != "" {
			t.Fatalf("a fifo was read: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("gateWebhook blocked opening a fifo")
	}
}

func TestPasskeyWebhookReadsTheTerminalNotStdin(t *testing.T) {
	w := newWorld(t)
	dir := w.signer()
	d := newDiscord(t, http.StatusNoContent)
	w.terminal("")
	if _, _, code := w.vouch(d.url+"\ny\n", "passkey", "webhook"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if w.exists(filepath.Join(dir, "discord_webhook")) || len(d.messages()) != 0 {
		t.Fatalf("a webhook piped on stdin was used: %q", d.messages())
	}
}

func TestPasskeyAddWithoutSignerWebhookRefuses(t *testing.T) {
	w := newWorld(t)
	w.signer()
	w.terminal("")
	_, errOut, code := w.vouch("", "passkey", "add", "--label", "ipad", "--rp-id", "localhost")
	if code != 1 || !strings.Contains(errOut, "sudo /usr/local/bin/vouch passkey webhook") {
		t.Fatalf("%d %s", code, errOut)
	}
}

func TestPasskeyAddActivatesAfterEnter(t *testing.T) {
	w := newWorld(t)
	_, d := w.passkeySigner(http.StatusNoContent)
	w.addPasskey(newDevice(), "ipad")
	if list := w.passkeyList(); !strings.Contains(list, "ipad active") {
		t.Fatalf("list:\n%s", list)
	}
	if got := d.messages(); !slices.Equal(got, []string{"passkey ipad added to vouch"}) {
		t.Fatalf("discord got %q", got)
	}
}

func TestPasskeyAddRacedRemovesBoth(t *testing.T) {
	w := newWorld(t)
	_, d := w.passkeySigner(http.StatusNoContent)
	a := w.startAdd("--label", "ipad", "--rp-id", "localhost")
	if _, errOut, code := w.vouch(newDevice().enrollBody(t, a.token), "passkey-enroll"); code != 0 {
		t.Fatalf("first enroll: %d %s", code, errOut)
	}
	if _, _, code := w.vouch(newDevice().enrollBody(t, a.token), "passkey-enroll"); code != 1 {
		t.Fatalf("second enroll: exit %d", code)
	}
	if _, errOut, code := a.finish("\n"); code != 1 || !strings.Contains(errOut, "raced") {
		t.Fatalf("%d %s", code, errOut)
	}
	if list := w.passkeyList(); strings.TrimSpace(list) != "" {
		t.Fatalf("list:\n%s", list)
	}
	if len(d.messages()) != 0 {
		t.Fatalf("discord got %q", d.messages())
	}
}

func TestPasskeyAddLeavesItInactiveWhenTheAnnouncementFails(t *testing.T) {
	w := newWorld(t)
	w.passkeySigner(http.StatusInternalServerError)
	a := w.startAdd("--label", "ipad", "--rp-id", "localhost")
	if _, errOut, code := w.vouch(newDevice().enrollBody(t, a.token), "passkey-enroll"); code != 0 {
		t.Fatalf("enroll: %d %s", code, errOut)
	}
	if _, errOut, code := a.finish("\n"); code != 1 || !strings.Contains(errOut, "inactive") {
		t.Fatalf("%d %s", code, errOut)
	}
	if list := w.passkeyList(); !strings.Contains(list, "ipad inactive") {
		t.Fatalf("list:\n%s", list)
	}
}

func TestPasskeyAddOnTailscaleStripsTheTrailingDot(t *testing.T) {
	w := newWorld(t)
	dir, _ := w.passkeySigner(http.StatusNoContent)
	fake := t.TempDir()
	script := "#!/bin/sh\necho '{\"Self\":{\"DNSName\":\"pc.tail.ts.net.\"}}'\n"
	if err := os.WriteFile(filepath.Join(fake, "tailscale"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	w.env = append(w.env, "PATH="+fake+":"+os.Getenv("PATH"))
	w.terminal("")
	w.vouch("", "passkey", "add", "--label", "ipad")
	var rp struct {
		ID     string `json:"rp_id"`
		Origin string `json:"origin"`
	}
	b, err := os.ReadFile(filepath.Join(dir, "passkeys", "rp.json"))
	if err != nil || json.Unmarshal(b, &rp) != nil || rp.ID != "pc.tail.ts.net" || rp.Origin != "https://pc.tail.ts.net" {
		t.Fatalf("rp.json %s (%v)", b, err)
	}
}

func ackStatement() review.AckStatement {
	return review.AckStatement{V: 1, Repo: "github.com/acme/widget", Key: "aaaaaaaaaaaa-bbbbbbbbbbbb",
		HeadTree: strings.Repeat("a", 40), BaseTree: strings.Repeat("b", 40),
		ReviewID: "2026-12-21T101500.000-local-feat-0cab559", SignedAt: time.Now().UTC()}
}

func TestSignPasskeyAnnouncesTheAck(t *testing.T) {
	w := newWorld(t)
	_, d := w.passkeySigner(http.StatusNoContent)
	dev := newDevice()
	w.addPasskey(dev, "ipad")
	st := ackStatement()
	out, errOut, code := w.vouch(dev.assertBody(st, 1), "sign-passkey")
	if code != 0 || !strings.Contains(out, "BEGIN SSH SIGNATURE") {
		t.Fatalf("sign-passkey: %d %s %s", code, out, errOut)
	}
	want := "github.com/acme/widget review " + st.ReviewID + " acked with passkey ipad"
	if got := d.messages(); len(got) != 2 || got[1] != want {
		t.Fatalf("discord got %q, want %q last", got, want)
	}
}

func TestSignPasskeyKeepsTheAckWhenTheAnnouncementFails(t *testing.T) {
	w := newWorld(t)
	dir, d := w.passkeySigner(http.StatusNoContent)
	dev := newDevice()
	w.addPasskey(dev, "ipad")
	d.setStatus(http.StatusInternalServerError)
	st := ackStatement()
	_, errOut, code := w.vouch(dev.assertBody(st, 1), "sign-passkey")
	if code != 0 || !strings.Contains(errOut, "500") {
		t.Fatalf("sign-passkey: %d %s", code, errOut)
	}
	if !w.exists(filepath.Join(dir, "acks", st.ReviewID+".json.sig")) {
		t.Fatal("a failed announcement undid the ack")
	}
}

func TestPasskeyRemovePrintsItsAcks(t *testing.T) {
	w := newWorld(t)
	w.passkeySigner(http.StatusNoContent)
	dev := newDevice()
	id := w.addPasskey(dev, "ipad")
	st := ackStatement()
	if _, errOut, code := w.vouch(dev.assertBody(st, 1), "sign-passkey"); code != 0 {
		t.Fatalf("sign-passkey: %d %s", code, errOut)
	}
	if list := w.passkeyList(); !strings.Contains(list, st.ReviewID) {
		t.Fatalf("list does not show the ack:\n%s", list)
	}
	out, errOut, code := w.vouch("", "passkey", "remove", id)
	if code != 0 || !strings.Contains(out, st.ReviewID) {
		t.Fatalf("remove: %d %s %s", code, out, errOut)
	}
	if list := w.passkeyList(); strings.TrimSpace(list) != "" {
		t.Fatalf("list after remove:\n%s", list)
	}
}

func TestAgentProcessesNamesAVouchReview(t *testing.T) {
	c := exec.Command(os.Args[0])
	c.Args = []string{"/usr/local/bin/vouch", "review"}
	c.Env = append(os.Environ(), "VOUCH_TEST_SLEEP=1")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { c.Process.Kill(); c.Wait() }()
	var got []string
	for range 50 {
		if got = agentProcesses(os.Getuid()); slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, "vouch review") }) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("agent processes %q do not name the vouch review", got)
}
