package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mdp/qrterminal/v4"
	"github.com/tunedev/vouch/internal/adapters/outbound/signer"
	"github.com/tunedev/vouch/internal/config"
	"github.com/tunedev/vouch/internal/core/review"
	runner "github.com/tunedev/vouch/internal/run"
)

const passkeyUsage = "usage: vouch passkey webhook | add --label <name> [--rp-id <host>] | list | remove <id>"

// cmdSignPasskey is the signer side of a passkey ack: it signs, then announces the ack on the signer's
// webhook. A failed announcement is reported and leaves the ack in place.
func cmdSignPasskey() int {
	dir := signer.FromEnv(os.Getenv, 0).Dir
	body, err := io.ReadAll(io.LimitReader(os.Stdin, 64<<10))
	if err != nil {
		fmt.Fprintln(os.Stderr, "vouch sign-passkey:", err)
		return 1
	}
	ctx := context.Background()
	sig, label, err := signer.SignWithPasskey(ctx, dir, bytes.NewReader(body), time.Now(), time.Minute)
	if err != nil {
		fmt.Fprintln(os.Stderr, "vouch sign-passkey:", err)
		return 1
	}
	os.Stdout.Write(sig)
	var in struct {
		Statement review.AckStatement `json:"statement"`
	}
	json.Unmarshal(body, &in)
	text := in.Statement.Repo + " review " + in.Statement.ReviewID + " acked with passkey " + label
	if err := signer.PostSigner(ctx, dir, text); err != nil {
		fmt.Fprintln(os.Stderr, "vouch sign-passkey: announcing the ack:", err)
	}
	return 0
}

// cmdPasskeyEnroll is the signer side of an enrollment: it stores the new credential inactive and prints its id.
func cmdPasskeyEnroll() int {
	pk, err := signer.Enroll(signer.FromEnv(os.Getenv, 0).Dir, os.Stdin, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, "vouch passkey-enroll:", err)
		return 1
	}
	fmt.Println(pk.ID())
	return 0
}

func cmdPasskey(args []string) int {
	s := signer.FromEnv(os.Getenv, 0)
	switch {
	case len(args) == 1 && args[0] == "webhook":
		gate := gateWebhook()
		return rootOnly(s.Dir, "webhook", true, func(term io.Reader) int { return passkeyWebhook(s.Dir, gate, term) })
	case len(args) >= 1 && args[0] == "add":
		return rootOnly(s.Dir, "add", true, func(term io.Reader) int { return passkeyAdd(s, args[1:], term) })
	case len(args) == 1 && args[0] == "list":
		return passkeyList(s.Dir)
	case len(args) == 2 && args[0] == "remove":
		return rootOnly(s.Dir, "remove", false, func(io.Reader) int { return passkeyRemove(s.Dir, args[1]) })
	}
	fmt.Fprintln(os.Stderr, passkeyUsage)
	return 2
}

// rootOnly runs cmd, with the person's terminal when tty is set. Against the production signer dir it runs only as root
// through sudo, with no agent process of the invoking user running, and runs cmd as the signer identity.
// Against any other dir it runs cmd as is, with VOUCH_TTY naming the terminal.
func rootOnly(dir, name string, tty bool, cmd func(term io.Reader) int) int {
	if dir != signer.DefaultDir {
		return withTerminal(tty, os.Getenv("VOUCH_TTY"), cmd)
	}
	uid, err := strconv.Atoi(os.Getenv("SUDO_UID"))
	if os.Geteuid() != 0 || err != nil {
		return fail(fmt.Errorf("run it through sudo: sudo /usr/local/bin/vouch passkey %s", name))
	}
	if agents := agentProcesses(uid); len(agents) > 0 {
		return fail(fmt.Errorf("stop these, then rerun: %s", strings.Join(agents, ", ")))
	}
	return withTerminal(tty, "/dev/tty", func(term io.Reader) int {
		if err := signer.DropToSigner(); err != nil {
			return fail(err)
		}
		return cmd(term)
	})
}

// withTerminal runs cmd reading from the terminal at path when tty is set, never stdin, which a pipe or
// file can supply; without tty cmd gets no reader.
func withTerminal(tty bool, path string, cmd func(term io.Reader) int) int {
	if !tty {
		return cmd(nil)
	}
	f, err := os.Open(path)
	if err != nil {
		return fail(fmt.Errorf("vouch passkey needs a terminal: %w", err))
	}
	defer f.Close()
	return cmd(f)
}

// agentProcesses names the processes of uid that are Claude Code, foundry work or vouch review.
func agentProcesses(uid int) []string {
	procs, _ := filepath.Glob("/proc/[0-9]*")
	var found []string
	for _, proc := range procs {
		fi, err := os.Stat(proc)
		if err != nil {
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != uid {
			continue
		}
		if name := agentName(proc); name != "" {
			found = append(found, name+" (pid "+filepath.Base(proc)+")")
		}
	}
	return found
}

// agentName is the agent proc runs, from its comm and cmdline, or "".
func agentName(proc string) string {
	comm, _ := os.ReadFile(filepath.Join(proc, "comm"))
	cmdline, _ := os.ReadFile(filepath.Join(proc, "cmdline"))
	argv := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	if strings.TrimSpace(string(comm)) == "claude" || filepath.Base(argv[0]) == "claude" {
		return "claude"
	}
	if len(argv) < 2 {
		return ""
	}
	switch cmd := filepath.Base(argv[0]) + " " + argv[1]; cmd {
	case "foundry work", "vouch review":
		return cmd
	}
	return ""
}

// gateWebhook is the gate's webhook URL in the invoking person's vouch home: VOUCH_HOME, else SUDO_USER's
// ~/.vouch, else the current user's. It reads at most 4 KiB of a regular file, following no symlink, and is
// "" when there is none.
func gateWebhook() string {
	home := os.Getenv("VOUCH_HOME")
	if person := os.Getenv("SUDO_USER"); home == "" && person != "" {
		if u, err := user.Lookup(person); err == nil {
			home = filepath.Join(u.HomeDir, ".vouch")
		}
	}
	if home == "" {
		home, _ = config.Home(os.Getenv)
	}
	f, err := os.OpenFile(filepath.Join(home, "discord_webhook"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(f, 4<<10))
	return strings.TrimSpace(string(b))
}

// sameWebhook reports whether two Discord webhook URLs name one webhook: the same id in their
// /webhooks/<id>/<token> paths, whatever the host, trailing slash or query; without an id, the same string.
func sameWebhook(a, b string) bool {
	ida, idb := webhookID(a), webhookID(b)
	if ida == "" || idb == "" {
		return strings.TrimSpace(a) == strings.TrimSpace(b)
	}
	return ida == idb
}

// webhookID is the id in a webhook URL's /webhooks/<id>/<token> path, or "".
func webhookID(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if i := slices.Index(parts, "webhooks"); i >= 0 && i+2 < len(parts) {
		return parts[i+1]
	}
	return ""
}

// passkeyWebhook makes a webhook URL typed at the terminal the signer's, once its test message arrived. It
// refuses gate, the gate's webhook, which the person's processes can read.
func passkeyWebhook(dir, gate string, term io.Reader) int {
	in := bufio.NewReader(term)
	fmt.Print("Discord webhook URL for the signer's announcements: ")
	hook, err := readLine(in)
	if err != nil {
		return fail(err)
	}
	if gate != "" && sameWebhook(hook, gate) {
		return fail(errors.New("that is the gate's webhook in ~/.vouch/discord_webhook, which agents can read: create a separate webhook in another channel for the signer"))
	}
	if err := signer.TryWebhook(context.Background(), hook); err != nil {
		return fail(err)
	}
	fmt.Print("Did the test message arrive in your own channel? [y/N] ")
	if answer, _ := readLine(in); answer != "y" && answer != "yes" {
		return fail(errors.New("webhook not saved"))
	}
	if err := signer.WriteSignerWebhook(dir, hook); err != nil {
		return fail(err)
	}
	fmt.Println("vouch: signer webhook saved")
	return 0
}

func readLine(in *bufio.Reader) (string, error) {
	line, err := in.ReadString('\n')
	if line = strings.TrimSpace(line); line == "" && err != nil {
		return "", errors.New("no input")
	}
	return line, nil
}

// passkeyAdd enrolls a passkey through a one-time link and activates it once its enrollment is announced.
func passkeyAdd(s signer.Signer, args []string, term io.Reader) int {
	fs := flag.NewFlagSet("passkey add", flag.ContinueOnError)
	label := fs.String("label", "", "name of the device holding the passkey")
	rpID := fs.String("rp-id", "", "relying party host on first use; default: this machine's Tailscale name")
	if err := fs.Parse(args); err != nil || *label == "" || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, passkeyUsage)
		return 2
	}
	ctx := context.Background()
	now := time.Now()
	for _, check := range []func() error{s.Ready, func() error { return signer.SignerWebhookReady(s.Dir) },
		func() error { return signer.RemoveStaleInactive(s.Dir, now) }} {
		if err := check(); err != nil {
			return fail(err)
		}
	}
	rp, err := relyingParty(ctx, s.Dir, *rpID)
	if err != nil {
		return fail(err)
	}
	token, err := signer.NewEnrollment(s.Dir, *label, now)
	if err != nil {
		return fail(err)
	}
	link := "https://" + rp.ID + "/enroll#" + token
	fmt.Println("Open this link on the device:")
	fmt.Println(link)
	qrterminal.GenerateHalfBlock(link, qrterminal.L, os.Stdout)
	fmt.Println("Press Enter once the device says the passkey was saved; the link expires in 10 minutes.")
	if err := awaitEnter(term, now.Add(signer.EnrollWindow)); err != nil {
		return fail(err)
	}
	return activateEnrolled(ctx, s.Dir, token)
}

// relyingParty reads rp.json, writing it on first use from rpID or this machine's Tailscale name.
func relyingParty(ctx context.Context, dir, rpID string) (signer.RP, error) {
	rp, err := signer.ReadRP(dir)
	if err == nil {
		if rpID != "" && rpID != rp.ID {
			return rp, fmt.Errorf("rp.json names %s and enrolled passkeys are bound to it; --rp-id %s not applied", rp.ID, rpID)
		}
		return rp, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return rp, err
	}
	if rpID == "" {
		if rpID, err = tailscaleName(ctx); err != nil {
			return rp, err
		}
	}
	rp = signer.RP{ID: rpID, Origin: "https://" + rpID}
	if err := signer.WriteRP(dir, rp); err != nil {
		return rp, err
	}
	fmt.Println("vouch: relying party", rp.ID, "written to rp.json")
	return rp, nil
}

// tailscaleName is this machine's MagicDNS name, without its trailing dot.
func tailscaleName(ctx context.Context) (string, error) {
	out, err := runner.Cmd(ctx, 10*time.Second, "", nil, "tailscale", "status", "--json")
	if err != nil {
		return "", err
	}
	var st struct{ Self struct{ DNSName string } }
	if err := json.Unmarshal(out, &st); err != nil {
		return "", fmt.Errorf("tailscale status: %w", err)
	}
	name := strings.TrimSuffix(st.Self.DNSName, ".")
	if name == "" {
		return "", errors.New("tailscale reports no DNS name for this machine: pass --rp-id")
	}
	return name, nil
}

// awaitEnter waits for a line on term until deadline. The reading goroutine ends with the process.
func awaitEnter(term io.Reader, deadline time.Time) error {
	line := make(chan error, 1)
	go func() {
		_, err := bufio.NewReader(term).ReadString('\n')
		line <- err
	}()
	select {
	case err := <-line:
		if err != nil {
			return errors.New("stopped before Enter; nothing was activated")
		}
		return nil
	case <-time.After(time.Until(deadline)):
		return errors.New("the enrollment link expired; nothing was activated")
	}
}

// activateEnrolled activates the one passkey that arrived for token once its enrollment is announced, and
// removes every passkey for a raced token.
func activateEnrolled(ctx context.Context, dir, token string) int {
	st, err := signer.Enrollment(dir, token)
	if err != nil {
		return fail(err)
	}
	if st.Raced {
		for _, id := range st.Credentials {
			if err := signer.RemovePasskey(dir, id); err != nil {
				return fail(err)
			}
		}
		return fail(errors.New("enrollment raced: more than one passkey answered the link; removed them, run passkey add again"))
	}
	if len(st.Credentials) != 1 {
		return fail(errors.New("no passkey arrived for the link"))
	}
	pk, err := findPasskey(dir, st.Credentials[0])
	if err != nil {
		return fail(err)
	}
	fmt.Printf("vouch: passkey %s label %s aaguid %x\n", pk.ID(), pk.Label, pk.Authenticator.AAGUID)
	if err := signer.PostSigner(ctx, dir, "passkey "+pk.Label+" added to vouch"); err != nil {
		return fail(fmt.Errorf("announcing the passkey failed, so it stays inactive: %w; rerun passkey add once Discord is reachable", err))
	}
	if err := signer.Activate(dir, pk.ID()); err != nil {
		return fail(err)
	}
	fmt.Printf("vouch: passkey %s active\n", pk.Label)
	return 0
}

func findPasskey(dir, id string) (signer.Passkey, error) {
	pks, err := signer.Passkeys(dir)
	if err != nil {
		return signer.Passkey{}, err
	}
	for _, pk := range pks {
		if pk.ID() == id {
			return pk, nil
		}
	}
	return signer.Passkey{}, fmt.Errorf("no passkey %s", id)
}

// passkeyList prints each passkey and the acks it made.
func passkeyList(dir string) int {
	pks, err := signer.Passkeys(dir)
	if err != nil {
		return fail(err)
	}
	for _, pk := range pks {
		state := "inactive"
		if pk.Active {
			state = "active"
		}
		fmt.Printf("%s %s %s added %s\n", pk.Label, state, pk.ID(), pk.AddedAt.Format(time.RFC3339))
		acks, err := signer.PasskeyAcks(dir, pk.ID())
		if err != nil {
			return fail(err)
		}
		printAcks(acks)
	}
	return 0
}

func printAcks(acks []signer.PasskeyAck) {
	for _, a := range acks {
		fmt.Printf("  acked %s at %s\n", a.ReviewID, a.At.Format(time.RFC3339))
	}
}

// passkeyRemove deletes passkey id and prints the acks it made, which still count.
func passkeyRemove(dir, id string) int {
	pk, err := findPasskey(dir, id)
	if err != nil {
		return fail(err)
	}
	acks, err := signer.PasskeyAcks(dir, id)
	if err != nil {
		return fail(err)
	}
	if err := signer.RemovePasskey(dir, id); err != nil {
		return fail(err)
	}
	fmt.Printf("vouch: removed passkey %s %s\n", pk.Label, id)
	if len(acks) == 0 {
		fmt.Println("vouch: it made no acks")
		return 0
	}
	fmt.Println("vouch: the acks it made still count; ack that work again if it is in doubt:")
	printAcks(acks)
	return 0
}
