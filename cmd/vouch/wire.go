package main

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tunedev/vouch/internal/adapters/outbound/claude"
	"github.com/tunedev/vouch/internal/adapters/outbound/codex"
	"github.com/tunedev/vouch/internal/adapters/outbound/github"
	"github.com/tunedev/vouch/internal/adapters/outbound/gitnexus"
	"github.com/tunedev/vouch/internal/adapters/outbound/gitx"
	"github.com/tunedev/vouch/internal/adapters/outbound/signer"
	"github.com/tunedev/vouch/internal/adapters/outbound/store"
	"github.com/tunedev/vouch/internal/adapters/outbound/target"
	"github.com/tunedev/vouch/internal/config"
	"github.com/tunedev/vouch/internal/core/app"
	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/logx"
	runner "github.com/tunedev/vouch/internal/run"
)

// openLogs appends to <home>/logs/vouch.jsonl and makes it the default slog destination.
func openLogs(home string, level slog.Level) (io.Closer, error) {
	dir := filepath.Join(home, "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "vouch.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	slog.SetDefault(slog.New(logx.NewHandler(f, level)))
	return f, nil
}

func loadConfig() (config.Config, error) {
	home, err := config.Home(os.Getenv)
	if err != nil {
		return config.Config{}, err
	}
	return config.Load(home, os.Getenv)
}

// preflight fails fast with the exact fix when a required tool is missing or logged out.
func preflight(ctx context.Context, cfg config.Config, tools ...string) error {
	fixes := map[string]string{
		"git": "install git", "gh": "install gh, then run: gh auth login",
		"codex": "install codex, then run: codex login", "claude": "install Claude Code",
		cfg.GitNexusBin: "install it (npm i -g gitnexus) or set gitnexus_bin in " + filepath.Join(cfg.Home, "config.toml"),
	}
	for _, t := range tools {
		if _, err := exec.LookPath(t); err != nil {
			return fmt.Errorf("%s not found on PATH: %s", t, fixes[t])
		}
	}
	checks := map[string][]string{"gh": {"auth", "status"}, "codex": {"login", "status"}}
	for _, t := range tools {
		if args, ok := checks[t]; ok {
			if _, err := runner.Cmd(ctx, cfg.CallTimeout.Duration, "", nil, t, args...); err != nil {
				return fmt.Errorf("%s is not logged in: %s", t, fixes[t])
			}
		}
	}
	return nil
}

func reviewer(cfg config.Config) ports.Reviewer {
	if cfg.Reviewer == "claude" {
		return claude.Claude{Bin: "claude", Model: cfg.Model, Timeout: cfg.ReviewTimeout.Duration, TokenFile: cfg.ClaudeTokenFile}
	}
	return codex.Codex{Bin: "codex", Model: cfg.Model, Sandbox: cfg.Sandbox, Timeout: cfg.ReviewTimeout.Duration}
}

func reviewSteps(cfg config.Config) app.ReviewSteps {
	st := store.Store{Home: cfg.Home}
	g := gitx.Git{Timeout: cfg.CallTimeout.Duration}
	gn := gitnexus.GitNexus{Bin: cfg.GitNexusBin, Timeout: cfg.CallTimeout.Duration, IndexTimeout: cfg.IndexTimeout.Duration,
		MaxSymbols: cfg.MaxSymbols, DetectLimit: cfg.DetectLimit}
	res := target.Resolver{Git: g, GitHub: github.GitHub{Timeout: cfg.CallTimeout.Duration}}

	return app.ReviewSteps{
		Resolve:  res.Resolve,
		Snapshot: g.Snapshot,
		Cached:   st.Current,
		Previous: st.Previous,
		Rules:    st.Rules,
		Prepare: func(ctx context.Context, t review.Target) (review.Target, string, error) {
			mirror := st.MirrorDir(t.Repo)
			if err := g.SyncMirror(ctx, mirror, t.RemoteURL, t.Checkout, prRef(t), t.HeadSHA); err != nil {
				return t, mirror, err
			}
			t.DefaultBranch = g.DefaultBranch(ctx, mirror)
			return t, mirror, nil
		},
		EnsureIndex: func(ctx context.Context, t review.Target, mirror string) error {
			state, err := st.ReadState(t.Repo)
			if err != nil || state.IndexedCommit == t.HeadSHA {
				return err
			}
			err = gn.Analyze(ctx, mirror, t.Repo.Alias())
			logIndexSize(ctx, mirror, "analyze")
			if err != nil {
				return err
			}
			return st.WriteIndex(t.Repo, t.Checkout, t.DefaultBranch, filepath.Join(mirror, ".gitnexus"), t.HeadSHA)
		},
		Facts: func(ctx context.Context, t review.Target, mirror string) string {
			facts := gn.Facts(ctx, mirror, t.Repo.Alias(), t.MergeBase)
			logIndexSize(ctx, mirror, "facts")
			return facts
		},
		Diff: func(ctx context.Context, t review.Target, mirror string) (string, error) {
			return g.Diff(ctx, mirror, t.MergeBase, t.HeadSHA)
		},
		Save:        st.Save,
		SaveInvalid: st.SaveInvalid,
		Reviewer:    reviewer(cfg),
		Retries:     cfg.Retries,
		Now:         time.Now,
	}
}

// prRef is the PR whose head ref the mirror fetches; only PR targets need it.
func prRef(t review.Target) int {
	if t.Kind == review.KindPR {
		return t.PR
	}
	return 0
}

func postSteps(cfg config.Config) app.PostSteps {
	st := store.Store{Home: cfg.Home}
	g := gitx.Git{Timeout: cfg.CallTimeout.Duration}
	gh := github.GitHub{Timeout: cfg.CallTimeout.Duration}
	return app.PostSteps{
		Load:   st.Load,
		PRHead: gh.PRHead,
		HunkLines: func(ctx context.Context, m review.Meta) (map[string]map[int]bool, error) {
			diff, err := g.Diff(ctx, st.MirrorDir(m.Repo), m.MergeBase, m.HeadSHA)
			return gitx.HunkLines(diff), err
		},
		Publisher:    gh,
		SetPostedURL: st.SetPostedURL,
	}
}

func ackSteps(cfg config.Config) app.AckSteps {
	st := store.Store{Home: cfg.Home}
	g := gitx.Git{Timeout: cfg.CallTimeout.Duration}
	sg := signer.FromEnv(os.Getenv, cfg.CallTimeout.Duration)
	return app.AckSteps{
		Repo:     checkoutRepo(g),
		Snapshot: checkoutSnapshot(g),
		OptedIn:  optedIn(st),
		ForKey:   st.ForKey,
		Load:     st.Load,
		Mode:     st.Mode,
		Ack:      st.Ack,
		Sign:     sg.Sign,
		Policy:   cfg.For,
		Now:      time.Now,
	}
}

func gateSteps(cfg config.Config) app.GateSteps {
	st := store.Store{Home: cfg.Home}
	g := gitx.Git{Timeout: cfg.CallTimeout.Duration}
	sg := signer.FromEnv(os.Getenv, cfg.CallTimeout.Duration)
	return app.GateSteps{
		Repo:     checkoutRepo(g),
		Snapshot: checkoutSnapshot(g),
		OptedIn:  optedIn(st),
		ForKey:   st.ForKey,
		Running: func(key string) (time.Time, bool) {
			l, ok := st.Running(key)
			return l.Started, ok
		},
		Failed:   st.Failed,
		Now:      time.Now,
		Policy:   cfg.For,
		Enabled:  cfg.GateEnabled,
		Mode:     st.Mode,
		Verified: sg.Verified,
	}
}

func secureSteps(cfg config.Config) app.SecureSteps {
	st := store.Store{Home: cfg.Home}
	return app.SecureSteps{
		Repo:    checkoutRepo(gitx.Git{Timeout: cfg.CallTimeout.Duration}),
		OptedIn: optedIn(st),
		Ready:   signer.FromEnv(os.Getenv, cfg.CallTimeout.Duration).Ready,
		SetMode: st.SetMode,
	}
}

// checkoutRepo identifies the repository of the checkout containing dir.
func checkoutRepo(g gitx.Git) func(ctx context.Context, dir string) (review.RepoID, error) {
	return func(ctx context.Context, dir string) (review.RepoID, error) {
		root, err := g.Toplevel(ctx, dir)
		if err != nil {
			return review.RepoID{}, err
		}
		return g.RepoID(ctx, root)
	}
}

// checkoutSnapshot computes the review key of rev in the checkout containing dir, against its local origin/<default>.
func checkoutSnapshot(g gitx.Git) func(ctx context.Context, dir, rev string) (review.Snapshot, error) {
	return func(ctx context.Context, dir, rev string) (review.Snapshot, error) {
		root, err := g.Toplevel(ctx, dir)
		if err != nil {
			return review.Snapshot{}, err
		}
		base, err := g.RevParse(ctx, root, "origin/"+g.DefaultBranch(ctx, root))
		if err != nil {
			return review.Snapshot{}, err
		}
		return g.Snapshot(ctx, root, base, rev)
	}
}

// repoMode is the ack mode of the repo containing dir; a dir with no resolvable repo is Standard.
func repoMode(ctx context.Context, cfg config.Config, dir string) review.Mode {
	repo, err := checkoutRepo(gitx.Git{Timeout: cfg.CallTimeout.Duration})(ctx, dir)
	if err != nil {
		return review.Standard
	}
	return store.Store{Home: cfg.Home}.Mode(repo)
}

func optedIn(st store.Store) func(review.RepoID) bool {
	return func(r review.RepoID) bool {
		_, err := st.Rules(r)
		return err == nil
	}
}

// backgroundSteps starts detached reviews that run with childArgs in addition to --lock-key.
func backgroundSteps(cfg config.Config, childArgs []string) app.BackgroundSteps {
	st := store.Store{Home: cfg.Home}
	g := gitx.Git{Timeout: cfg.CallTimeout.Duration}
	return app.BackgroundSteps{
		Repo:     checkoutRepo(g),
		Snapshot: checkoutSnapshot(g),
		OptedIn:  optedIn(st),
		Cached:   st.Current,
		Start:    start(st, childArgs),
	}
}

// start locks key and re-executes vouch as `review --lock-key <key>` in its own session, writing to the
// key's log. The child inherits the locked file, so the key stays locked until the child exits.
func start(st store.Store, childArgs []string) func(ctx context.Context, dir, key string) (bool, error) {
	return func(ctx context.Context, dir, key string) (bool, error) {
		lock, ok, err := st.Lock(key, time.Now())
		if err != nil || !ok {
			return false, err
		}
		defer lock.Close()
		pid, err := spawn(ctx, st, lock, dir, key, childArgs)
		if err != nil {
			return false, err
		}
		slog.InfoContext(ctx, "background spawned", "child_pid", pid, "log", st.LogPath(key))
		if err := st.SetLockPID(lock, pid, time.Now()); err != nil {
			slog.ErrorContext(ctx, "background lock pid", "error", err.Error())
		}
		return true, nil
	}
}

func spawn(ctx context.Context, st store.Store, lock *os.File, dir, key string, childArgs []string) (int, error) {
	return detach(ctx, dir, st.LogPath(key), []*os.File{lock}, append([]string{"review", "--lock-key", key}, childArgs...)...)
}

// detach starts vouch with args in its own session in dir, appending its output to logPath. extra are
// inherited from fd 3.
func detach(ctx context.Context, dir, logPath string, extra []*os.File, args ...string) (int, error) {
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	c := exec.Command(exe, args...)
	c.Dir, c.Env, c.Stdout, c.Stderr = dir, runner.Env(), f, f
	c.ExtraFiles = extra
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return 0, err
	}
	pid := c.Process.Pid
	if err := c.Process.Release(); err != nil {
		slog.ErrorContext(ctx, "detach release", "error", err.Error())
	}
	return pid, nil
}

// startPoster runs `vouch post --await <id>` detached from the push, appending to <home>/logs/post.log.
func startPoster(cfg config.Config, dir string) func(ctx context.Context, id string) error {
	return func(ctx context.Context, id string) error {
		pid, err := detach(ctx, dir, filepath.Join(cfg.Home, "logs", "post.log"), nil, "post", "--await", id)
		if err == nil {
			slog.InfoContext(ctx, "poster spawned", "review_id", id, "child_pid", pid)
		}
		return err
	}
}

func awaitSteps(cfg config.Config) app.AwaitSteps {
	ps := postSteps(cfg)
	return app.AwaitSteps{
		Load:       store.Store{Home: cfg.Home}.Load,
		Policy:     cfg.For,
		PRsForHead: github.GitHub{Timeout: cfg.CallTimeout.Duration}.PRsForHead,
		Post:       func(ctx context.Context, id string, pr int) (string, error) { return app.Post(ctx, ps, id, pr) },
		Sleep:      sleep,
		Every:      10 * time.Second,
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func rulesSteps(cfg config.Config) app.RulesSteps {
	st := store.Store{Home: cfg.Home}
	g := gitx.Git{Timeout: cfg.CallTimeout.Duration}
	return app.RulesSteps{
		Repo:      checkoutRepo(g),
		Rules:     st.Rules,
		Draft:     st.Draft,
		DraftPath: st.DraftPath,
		Prepare: func(ctx context.Context, dir string, repo review.RepoID) (string, error) {
			root, err := g.Toplevel(ctx, dir)
			if err != nil {
				return "", err
			}
			url, err := g.RemoteURL(ctx, root)
			if err != nil {
				return "", err
			}
			head, err := g.RevParse(ctx, root, "HEAD")
			if err != nil {
				return "", err
			}
			mirror := st.MirrorDir(repo)
			return mirror, g.SyncMirror(ctx, mirror, url, root, 0, head)
		},
		Docs:       func(ctx context.Context, mirror string) string { return agentDocs(ctx, g, mirror) },
		Reviewer:   reviewer(cfg),
		Retries:    cfg.Retries,
		WriteDraft: st.WriteDraft,
		WriteRaw:   st.WriteRulesRaw,
		Approve:    draftApprove(st),
		Activate:   st.AcceptDraft,
	}
}

func acceptSteps(cfg config.Config) app.AcceptSteps {
	st := store.Store{Home: cfg.Home}
	return app.AcceptSteps{
		Repo:     checkoutRepo(gitx.Git{Timeout: cfg.CallTimeout.Duration}),
		Rules:    st.Rules,
		Draft:    st.Draft,
		Approve:  acceptApprove(st),
		Activate: st.AcceptDraft,
	}
}

// agentDocs collects the repo's regular CLAUDE.md and AGENTS.md files as committed at HEAD, each capped at
// 16 KB and 64 KB in all. Symlinks and submodules are skipped; content comes from git, not the filesystem.
func agentDocs(ctx context.Context, g gitx.Git, mirror string) string {
	out, err := runner.Cmd(ctx, g.Timeout, mirror, nil, "git", "ls-files", "-s", "-z", "--", "*CLAUDE.md", "*AGENTS.md")
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, entry := range strings.Split(string(out), "\x00") {
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok || !(strings.HasPrefix(meta, "100644 ") || strings.HasPrefix(meta, "100755 ")) {
			continue
		}
		body, err := runner.Cmd(ctx, g.Timeout, mirror, nil, "git", "show", "HEAD:"+path)
		if err != nil {
			continue
		}
		if len(body) > 16<<10 {
			body = body[:16<<10]
		}
		if b.Len()+len(body) > 64<<10 {
			break
		}
		fmt.Fprintf(&b, "### %s\n%s\n\n", path, body)
	}
	return b.String()
}

// logIndexSize records the GitNexus database size and the index directory total, so growth can be traced to the run that caused it.
func logIndexSize(ctx context.Context, mirror, after string) {
	dir := filepath.Join(mirror, ".gitnexus")
	var lbug, total int64
	if fi, err := os.Stat(filepath.Join(dir, "lbug")); err == nil {
		lbug = fi.Size()
	}
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	slog.InfoContext(ctx, "index size", "after", after, "lbug_bytes", lbug, "dir_bytes", total)
}
