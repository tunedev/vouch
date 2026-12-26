package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tunedev/vouch/internal/adapters/inbound/githooks"
	"github.com/tunedev/vouch/internal/adapters/inbound/hook"
	"github.com/tunedev/vouch/internal/adapters/outbound/gitx"
	"github.com/tunedev/vouch/internal/adapters/outbound/signer"
	"github.com/tunedev/vouch/internal/adapters/outbound/store"
	"github.com/tunedev/vouch/internal/config"
	"github.com/tunedev/vouch/internal/core/app"
	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/logx"
	runner "github.com/tunedev/vouch/internal/run"
)

const usage = `usage: vouch <command>

  review [target]     review a change set and archive it
    --background        review HEAD in a detached process and return
    --refresh           review again even when the code has an archived review
    --reviewer, --model override the configured reviewer and model
  post [--await] <review-id>   publish an archived review to its PR; --await waits for the PR to reach its commit
  ack [review-id]     acknowledge a review's findings (user only)
  setup-signer [--rotate]   (root, from /usr/local/bin) create the ack signer, or replace its key
  passkey webhook     (root) set the Discord webhook the signer announces passkey events on
  passkey add --label <name> [--rp-id <host>]   (root) enroll a phone or tablet passkey through a link
  passkey list        list enrolled passkeys and the acks each made
  passkey remove <id>   (root) delete a passkey and list the acks it made
  ack-server          serve the passkey ack page on ack_listen (publish with: tailscale serve --bg <port>)
  install-ack-server  run ack-server as a systemd user service
  secure              switch this repo to signed acks (needs: sudo /usr/local/bin/vouch setup-signer)
  gate [--pre-push]   exit 0 if the code at HEAD has a review that passes (acked counts);
                      with --pre-push, each sha in git's pre-push stdin
  init                draft rules.md for this repo with the reviewer
  rules amend "<intent>"   have the reviewer draft a change to rules.md
  rules accept        activate the pending draft (in your terminal)
  rules edit          open rules.md in $EDITOR
  repo                show this repo's gate policy
  repo set <key> <value>   set gate_severity, ack_below, post_reviews or post_wait for this repo (user only)
  repo unset <key>    fall back to the global value of key
  list                list archived reviews for this repo
  config              print the resolved config
  hook                Claude Code PreToolUse and PostToolUse entrypoint (reads JSON on stdin)
  install-hook [--git]   add the Claude hooks, or with --git the global git hooks
`

// version is the VCS revision the binary was built from, when the build recorded one.
func version() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" {
			return s.Value[:min(12, len(s.Value))]
		}
	}
	return bi.Main.Version
}

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	if args[0] == "sign" {
		return cmdSign()
	}
	if args[0] == "setup-signer" {
		return cmdSetupSigner(args[1:])
	}
	switch args[0] {
	case "sign-passkey":
		return cmdSignPasskey()
	case "passkey-enroll":
		return cmdPasskeyEnroll()
	case "passkey":
		return cmdPasskey(args[1:])
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, "vouch: config:", err)
		return 1
	}
	logs, err := openLogs(cfg.Home, cfg.Level())
	if err != nil {
		fmt.Fprintln(os.Stderr, "vouch: logs:", err)
		return 1
	}
	defer logs.Close()
	runner.KillOnSignal()
	ctx := logx.With(context.Background(), "cmd", args[0], "pid", os.Getpid(), "version", version())
	switch args[0] {
	case "config":
		return cmdConfig(ctx, cfg)
	case "repo":
		return cmdRepo(ctx, cfg, args[1:])
	case "review":
		return cmdReview(ctx, cfg, args[1:])
	case "post":
		return cmdPost(ctx, cfg, args[1:])
	case "list":
		return cmdList(ctx, cfg)
	case "ack":
		return cmdAck(ctx, cfg, args[1:])
	case "ack-server":
		return cmdAckServer(ctx, cfg)
	case "install-ack-server":
		return cmdInstallAckServer(ctx, cfg)
	case "secure":
		return cmdSecure(ctx, cfg)
	case "gate":
		return cmdGate(ctx, cfg, args[1:])
	case "init":
		return cmdInit(ctx, cfg)
	case "rules":
		return cmdRules(ctx, cfg, args[1:])
	case "hook":
		return cmdHook(ctx, cfg)
	case "install-hook":
		return cmdInstallHook(ctx, cfg, args[1:])
	default:
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "vouch:", err)
	return 1
}

func cmdReview(ctx context.Context, cfg config.Config, args []string) int {
	fs := flag.NewFlagSet("review", flag.ContinueOnError)
	refresh := fs.Bool("refresh", false, "ignore an archived review for this code")
	background := fs.Bool("background", false, "start the review in a detached process and return")
	lockKey := fs.String("lock-key", "", "internal: the review key this detached run was launched for")
	reviewerFlag := fs.String("reviewer", "", "codex or claude")
	model := fs.String("model", "", "reviewer model")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *reviewerFlag != "" {
		cfg.Reviewer = *reviewerFlag
	}
	if *model != "" {
		cfg.Model = *model
	}
	if err := cfg.Validate(); err != nil {
		return fail(err)
	}
	cwd, _ := os.Getwd()
	if *background {
		out, err := app.StartBackground(ctx, backgroundSteps(cfg, childArgs(*reviewerFlag, *model, *refresh)), cwd, *refresh)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(os.Stderr, "vouch: background review:", out)
		return 0
	}
	if *lockKey != "" {
		return detached(ctx, cfg, cwd, *lockKey, *refresh)
	}
	return reviewNow(ctx, cfg, cwd, fs.Arg(0), *refresh, false)
}

// reviewNow runs a review while holding the repo's review lock.
func reviewNow(ctx context.Context, cfg config.Config, cwd, arg string, refresh, quiet bool) int {
	lock, err := exclusive(ctx, cfg, cwd)
	if err != nil {
		return fail(err)
	}
	defer lock.Close()
	return reviewHeld(ctx, cfg, cwd, arg, refresh, quiet)
}

// exclusive takes the review lock of cwd's repo, so one review at a time uses the repo's mirror.
func exclusive(ctx context.Context, cfg config.Config, cwd string) (io.Closer, error) {
	repo, err := checkoutRepo(gitx.Git{Timeout: cfg.CallTimeout.Duration})(ctx, cwd)
	if err != nil {
		return nil, err
	}
	return store.Store{Home: cfg.Home}.LockRepo(repo, func() {
		slog.InfoContext(ctx, "waiting for repo", "repo", repo.String())
		fmt.Fprintln(os.Stderr, "vouch: waiting for another review of", repo)
	})
}

// reviewHeld runs a review; the caller holds the repo's review lock.
func reviewHeld(ctx context.Context, cfg config.Config, cwd, arg string, refresh, quiet bool) int {
	if err := preflight(ctx, cfg, "git", "gh", cfg.Reviewer, cfg.GitNexusBin); err != nil {
		return fail(err)
	}
	rv, cached, err := app.RunReview(ctx, reviewSteps(cfg), cwd, arg, refresh)
	if err != nil {
		return fail(err)
	}
	if cached {
		fmt.Fprintf(os.Stderr, "vouch: archived review %s for key %s (use --refresh to re-run)\n", rv.Meta.ID, rv.Meta.Key)
	} else {
		fmt.Fprintf(os.Stderr, "vouch: review %s saved\n", rv.Meta.ID)
	}
	if !quiet {
		fmt.Print(rv.Markdown)
	}
	return 0
}

// childArgs are the review flags a background launch forwards to its detached child.
func childArgs(reviewer, model string, refresh bool) []string {
	var a []string
	if reviewer != "" {
		a = append(a, "--reviewer", reviewer)
	}
	if model != "" {
		a = append(a, "--model", model)
	}
	if refresh {
		a = append(a, "--refresh")
	}
	return a
}

// lockFD is the inherited flocked lock file; it stays open here and is hidden from grandchildren.
const lockFD = 3

// detached runs the review a background launch locked key for, once it holds the repo's review lock.
// It does nothing when HEAD has moved off that key by then, and prints no review body because its
// output is the key's log.
func detached(ctx context.Context, cfg config.Config, cwd, key string, refresh bool) int {
	syscall.CloseOnExec(lockFD)
	ctx = logx.With(ctx, "detached", true, "key", key)
	st := store.Store{Home: cfg.Home}
	lock, err := exclusive(ctx, cfg, cwd)
	if err != nil {
		code := fail(err)
		record(ctx, st, key, code)
		return code
	}
	defer lock.Close()
	snap, err := checkoutSnapshot(gitx.Git{Timeout: cfg.CallTimeout.Duration})(ctx, cwd, "HEAD")
	if err == nil && snap.Key() != key {
		slog.InfoContext(ctx, "head moved", "head_key", snap.Key())
		return 0
	}
	code := reviewHeld(ctx, cfg, cwd, "", refresh, true)
	record(ctx, st, key, code)
	return code
}

// record leaves the outcome of a detached review for the gate: a failure marker, or none.
func record(ctx context.Context, st store.Store, key string, code int) {
	err := st.ClearFailed(key)
	if code != 0 {
		err = st.MarkFailed(key, st.LogPath(key))
	}
	slog.InfoContext(ctx, "background finished", "exit", code)
	if err != nil {
		slog.ErrorContext(ctx, "background record", "error", err.Error())
	}
}

// cmdGate gates HEAD, or with --pre-push the local shas named on stdin in git's pre-push format.
func cmdGate(ctx context.Context, cfg config.Config, args []string) int {
	fs := flag.NewFlagSet("gate", flag.ContinueOnError)
	prePush := fs.Bool("pre-push", false, "gate the refs a git pre-push hook reads on stdin")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	revs := []string{"HEAD"}
	var pushed []githooks.Pushed
	if *prePush {
		pushed = githooks.PushedRefs(os.Stdin)
		revs = nil
		for _, p := range pushed {
			revs = append(revs, p.SHA)
		}
	}
	cwd, _ := os.Getwd()
	steps := gateSteps(cfg)
	steps.NeedsAck = needsAck(cfg, cwd, pushed)
	if *prePush {
		steps.StartPoster = startPoster(cfg, cwd)
	}
	d := app.Gate(ctx, steps, cwd, revs)
	if d.Allow {
		return 0
	}
	fmt.Fprintln(os.Stderr, d.Reason)
	return 2
}

func cmdList(ctx context.Context, cfg config.Config) int {
	cwd, _ := os.Getwd()
	g := gitx.Git{Timeout: cfg.CallTimeout.Duration}
	root, err := g.Toplevel(ctx, cwd)
	if err != nil {
		return fail(err)
	}
	repo, err := g.RepoID(ctx, root)
	if err != nil {
		return fail(err)
	}
	metas, err := store.Store{Home: cfg.Home}.List(repo)
	if err != nil {
		return fail(err)
	}
	for _, m := range metas {
		fmt.Printf("%s  %s  %s\n", m.ID, m.Reviewer, m.PostedURL)
	}
	return 0
}

func cmdPost(ctx context.Context, cfg config.Config, args []string) int {
	fs := flag.NewFlagSet("post", flag.ContinueOnError)
	pr := fs.Int("pr", 0, "pull request number, when the review was of local commits")
	await := fs.Bool("await", false, "wait for an open PR whose head is the reviewed commit, then post to it")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: vouch post [--await] [--pr N] <review-id>")
		return 2
	}
	if *await {
		out, err := app.AwaitPost(ctx, awaitSteps(cfg), fs.Arg(0))
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(os.Stderr, "vouch: post:", out)
		return 0
	}
	if err := preflight(ctx, cfg, "git", "gh"); err != nil {
		return fail(err)
	}
	url, err := app.Post(ctx, postSteps(cfg), fs.Arg(0), *pr)
	if err != nil {
		return fail(err)
	}
	fmt.Println(url)
	return 0
}

func cmdAck(ctx context.Context, cfg config.Config, args []string) int {
	if len(args) > 1 {
		fmt.Fprintln(os.Stderr, "usage: vouch ack [review-id]")
		return 2
	}
	id := ""
	if len(args) == 1 {
		id = args[0]
	}
	cwd, _ := os.Getwd()
	steps := ackSteps(cfg)
	steps.Show = printFindings
	rv, err := app.Ack(ctx, steps, cwd, id, nil)
	if err != nil {
		return fail(err)
	}
	fmt.Printf("vouch: acknowledged review %s\n", rv.Meta.ID)
	if min := cfg.For(rv.Meta.Repo).GateSeverity; len(rv.Result.AtOrAbove(min)) > 0 {
		fmt.Printf("vouch: findings at %s or above still need fixing before the push will pass\n", min)
	}
	return 0
}

func printFindings(rv review.Review) {
	for _, f := range rv.Result.Findings {
		fmt.Printf("- %s %s:%d: %s\n", f.Severity, f.Path, f.Line, f.Body)
	}
}

func cmdSecure(ctx context.Context, cfg config.Config) int {
	cwd, _ := os.Getwd()
	repo, err := app.Secure(ctx, secureSteps(cfg), cwd)
	if err != nil {
		return fail(err)
	}
	fmt.Printf("vouch: %s now uses signed acks; ack from your terminal with: vouch ack\n", repo)
	return 0
}

func cmdHook(ctx context.Context, cfg config.Config) int {
	var p hook.Payload
	if err := json.NewDecoder(os.Stdin).Decode(&p); err != nil {
		return 0
	}
	ms := hook.Classify(p.ToolInput.Command, p.Cwd)
	ctx = logx.With(ctx, "event", p.HookEventName)
	if p.HookEventName == "PostToolUse" {
		if m, ok := hook.Find(ms, hook.Commit); ok {
			postCommit(logx.With(ctx, "action", string(m.Action), "dir", m.Dir), cfg, m.Dir)
		}
		return 0
	}
	if p.ToolName != "" && p.ToolName != "Bash" {
		if hook.EditsInside(p, cfg.Home) {
			deny(ctx, "edit vouch home", homeDenied(cfg.Home))
		}
		return 0
	}
	if userHome, _ := os.UserHomeDir(); hook.WritesInside(p.ToolInput.Command, p.Cwd, cfg.Home, userHome) {
		deny(ctx, "write vouch home", homeDenied(cfg.Home))
		return 0
	}
	if m, ok := hook.Find(ms, hook.RepoSet); ok {
		deny(ctx, string(m.Action), "vouch: only the user can change a repo's gate policy. "+
			"Ask them to run: vouch repo set <key> <value> (in Claude Code: ! vouch repo set <key> <value>)")
		return 0
	}
	if m, ok := hook.Find(ms, hook.Passkey); ok {
		deny(ctx, string(m.Action), "vouch: only the user can change passkeys or the signer's webhook. "+
			"Ask them to run it in their terminal: sudo /usr/local/bin/vouch passkey add|remove|webhook")
		return 0
	}
	if m, ok := hook.Find(ms, hook.RulesAccept); ok {
		slog.InfoContext(ctx, "hook", "action", string(m.Action), "dir", m.Dir, "allow", false)
		os.Stdout.Write(hook.Deny("vouch: only the user can activate review rules. " +
			"Show them the draft and ask them to run in their terminal: vouch rules accept"))
		return 0
	}
	if m, ok := hook.Find(ms, hook.AckAction); ok {
		slog.InfoContext(ctx, "hook", "action", string(m.Action), "dir", m.Dir, "allow", false)
		os.Stdout.Write(hook.Deny("vouch: only the user can acknowledge review findings. " +
			"Show them the findings and ask them to run" + app.AckCommand(repoMode(ctx, cfg, m.Dir))))
		return 0
	}
	if hook.PushAfterCommit(ms) {
		slog.InfoContext(ctx, "hook", "action", "push after commit", "allow", false)
		os.Stdout.Write(hook.Deny("vouch: commit and push in separate commands, so the new commit can be reviewed first"))
		return 0
	}
	if m, ok := hook.Find(ms, hook.Push, hook.PRCreate); ok {
		ctx = logx.With(ctx, "action", string(m.Action), "dir", m.Dir)
		steps := gateSteps(cfg)
		steps.NeedsAck = needsAck(cfg, m.Dir, nil)
		if d := app.Gate(ctx, steps, m.Dir, []string{"HEAD"}); !d.Allow {
			os.Stdout.Write(hook.Deny(d.Reason))
		}
	}
	return 0
}

func deny(ctx context.Context, action, reason string) {
	slog.InfoContext(ctx, "hook", "action", action, "allow", false)
	os.Stdout.Write(hook.Deny(reason))
}

func homeDenied(home string) string {
	return "vouch: only the user can change files in " + home + ". Ask them to run vouch repo set <key> <value>, " +
		"or vouch rules edit, in their terminal."
}

// postCommit starts a background review after Claude commits, unless vouch's git post-commit hook already did.
func postCommit(ctx context.Context, cfg config.Config, dir string) {
	if githooks.Covers(ctx, cfg.CallTimeout.Duration, dir, githooks.Dir(cfg.Home)) {
		slog.InfoContext(ctx, "hook", "outcome", "covered by git hook")
		return
	}
	app.StartBackground(ctx, backgroundSteps(cfg, nil), dir, false)
}

func cmdInstallHook(ctx context.Context, cfg config.Config, args []string) int {
	fs := flag.NewFlagSet("install-hook", flag.ContinueOnError)
	git := fs.Bool("git", false, "install global git hooks (core.hooksPath) instead of the Claude hooks")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	exe, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	if *git {
		dir := githooks.Dir(cfg.Home)
		changed, err := githooks.Install(ctx, cfg.CallTimeout.Duration, dir, exe)
		if err != nil {
			return fail(err)
		}
		if changed {
			fmt.Println("vouch: global core.hooksPath set to", dir)
		} else {
			fmt.Println("vouch: git hooks refreshed in", dir)
		}
		return 0
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	path := filepath.Join(home, ".claude", "settings.json")
	changed, err := hook.Install(path, exe+" hook")
	if err != nil {
		return fail(err)
	}
	if changed {
		fmt.Println("vouch: hook added to", path)
	} else {
		fmt.Println("vouch: hook already present in", path)
	}
	return 0
}

// cmdSign is the signer side: it runs as the signer identity, outside the person's config and logs.
func cmdSign() int {
	sig, err := signer.SignStatement(context.Background(), signer.FromEnv(os.Getenv, 0).Dir, os.Stdin, time.Minute)
	if err != nil {
		fmt.Fprintln(os.Stderr, "vouch sign:", err)
		return 1
	}
	os.Stdout.Write(sig)
	return 0
}

// cmdSetupSigner runs as root (via sudo) and sets up the signer for the person who invoked sudo.
func cmdSetupSigner(args []string) int {
	fs := flag.NewFlagSet("setup-signer", flag.ContinueOnError)
	rotate := fs.Bool("rotate", false, "replace the signing key; acks signed with the old key stop verifying")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	person := os.Getenv("SUDO_USER")
	if person == "" {
		fmt.Fprintln(os.Stderr, "vouch: run it through sudo: sudo /usr/local/bin/vouch setup-signer")
		return 1
	}
	self, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	line, err := signer.Setup(context.Background(), person, self, *rotate, time.Now())
	if err != nil {
		return fail(err)
	}
	fmt.Print("vouch: signer ready. allowed_signers line for each signed repo:\n" + line)
	if *rotate {
		fmt.Println("vouch: acks signed with the old key no longer verify; ack open work again")
	}
	return 0
}

func cmdInit(ctx context.Context, cfg config.Config) int {
	return draftRules(ctx, cfg, app.InitRules, "")
}

const rulesUsage = `usage: vouch rules amend "<intent>" | accept | edit`

func cmdRules(ctx context.Context, cfg config.Config, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, rulesUsage)
		return 2
	}
	switch args[0] {
	case "accept":
		cwd, _ := os.Getwd()
		_, ok, err := app.AcceptRules(ctx, acceptSteps(cfg), cwd)
		return activated(ok, err)
	case "edit":
		return editRules(ctx, cfg)
	case "amend":
		if len(args) != 2 || strings.TrimSpace(args[1]) == "" {
			fmt.Fprintln(os.Stderr, `usage: vouch rules amend "<what should change>"`)
			return 2
		}
		return draftRules(ctx, cfg, app.AmendRules, args[1])
	}
	fmt.Fprintln(os.Stderr, rulesUsage)
	return 2
}

// draftRules runs init or amend under the repo's review lock while the mirror syncs and the reviewer drafts;
// the lock is released before the person is asked.
func draftRules(ctx context.Context, cfg config.Config, mode app.RulesMode, intent string) int {
	if err := preflight(ctx, cfg, "git", cfg.Reviewer); err != nil {
		return fail(err)
	}
	cwd, _ := os.Getwd()
	lock, err := exclusive(ctx, cfg, cwd)
	if err != nil {
		return fail(err)
	}
	var once sync.Once
	release := func() { once.Do(func() { lock.Close() }) }
	defer release()
	steps := rulesSteps(cfg)
	approve := steps.Approve
	steps.Approve = func(ctx context.Context, p app.Proposal) (bool, error) {
		release()
		return approve(ctx, p)
	}
	_, ok, err := app.DraftRules(ctx, steps, cwd, mode, intent)
	return activated(ok, err)
}

func activated(ok bool, err error) int {
	if err != nil {
		return fail(err)
	}
	if ok {
		fmt.Println("vouch: rules activated; run vouch review --refresh to review HEAD under them")
	}
	return 0
}

func editRules(ctx context.Context, cfg config.Config) int {
	if !terminal() || os.Getenv("EDITOR") == "" {
		return fail(errors.New("vouch rules edit needs a terminal and $EDITOR"))
	}
	cwd, _ := os.Getwd()
	repo, err := checkoutRepo(gitx.Git{Timeout: cfg.CallTimeout.Duration})(ctx, cwd)
	if err != nil {
		return fail(err)
	}
	st := store.Store{Home: cfg.Home}
	if _, err := st.Rules(repo); errors.Is(err, review.ErrNoRules) {
		return fail(fmt.Errorf("%s has no rules yet: draft them with vouch init", repo))
	} else if err != nil {
		return fail(err)
	}
	if err := runEditor(st.RulesPath(repo)); err != nil {
		return fail(err)
	}
	return 0
}

// cmdConfig prints the resolved config and, inside a repo, that repo's effective policy.
func cmdConfig(ctx context.Context, cfg config.Config) int {
	fmt.Print(cfg.String())
	cwd, _ := os.Getwd()
	if repo, err := checkoutRepo(gitx.Git{Timeout: cfg.CallTimeout.Duration})(ctx, cwd); err == nil {
		fmt.Printf("\n# policy for %s\n%s", repo, cfg.Describe(repo))
	}
	return 0
}

const repoUsage = "usage: vouch repo [set <key> <value> | unset <key>]"

func cmdRepo(ctx context.Context, cfg config.Config, args []string) int {
	cwd, _ := os.Getwd()
	repo, err := checkoutRepo(gitx.Git{Timeout: cfg.CallTimeout.Duration})(ctx, cwd)
	if err != nil {
		return fail(err)
	}
	switch {
	case len(args) == 0:
		fmt.Printf("# policy for %s\n%s", repo, cfg.Describe(repo))
		return 0
	case len(args) == 3 && args[0] == "set":
		err = config.SetRepoKey(cfg.Home, repo, args[1], args[2])
	case len(args) == 2 && args[0] == "unset":
		err = config.UnsetRepoKey(cfg.Home, repo, args[1])
	default:
		fmt.Fprintln(os.Stderr, repoUsage)
		return 2
	}
	if err != nil {
		return fail(err)
	}
	slog.InfoContext(ctx, "repo policy", "repo", repo.String(), "change", strings.Join(args, " "))
	fmt.Printf("vouch: %s: %s\n", repo, strings.Join(args, " "))
	return 0
}
