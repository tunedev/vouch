package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/tunedev/vouch/internal/adapters/outbound/claude"
	"github.com/tunedev/vouch/internal/adapters/outbound/codex"
	"github.com/tunedev/vouch/internal/adapters/outbound/github"
	"github.com/tunedev/vouch/internal/adapters/outbound/gitnexus"
	"github.com/tunedev/vouch/internal/adapters/outbound/gitx"
	"github.com/tunedev/vouch/internal/adapters/outbound/store"
	"github.com/tunedev/vouch/internal/adapters/outbound/target"
	"github.com/tunedev/vouch/internal/config"
	"github.com/tunedev/vouch/internal/core/app"
	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/core/review"
	runner "github.com/tunedev/vouch/internal/run"
)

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
		cfg.GitNexusBin: "run: npm i -g gitnexus",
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
		return claude.Claude{Bin: "claude", Model: cfg.Model, Timeout: cfg.ReviewTimeout.Duration}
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
		Cached:   st.ForHead,
		Previous: st.Previous,
		Rules:    st.Rules,
		Prepare: func(ctx context.Context, t review.Target) (review.Target, string, error) {
			mirror := st.MirrorDir(t.Repo)
			if err := g.SyncMirror(ctx, mirror, t.RemoteURL, t.Checkout, prRef(t), t.HeadSHA); err != nil {
				return t, mirror, err
			}
			t.DefaultBranch = g.DefaultBranch(ctx, mirror)
			if t.BaseSHA == "" {
				base, err := g.RevParse(ctx, mirror, "origin/"+t.DefaultBranch)
				if err != nil {
					return t, mirror, err
				}
				t.BaseSHA = base
			}
			mb, err := g.MergeBase(ctx, mirror, t.BaseSHA, t.HeadSHA)
			t.MergeBase = mb
			return t, mirror, err
		},
		EnsureIndex: func(ctx context.Context, t review.Target, mirror string) error {
			state, err := st.ReadState(t.Repo)
			if err != nil || state.IndexedCommit == t.HeadSHA {
				return err
			}
			if err := gn.Analyze(ctx, mirror, t.Repo.Alias()); err != nil {
				return err
			}
			return st.WriteState(t.Repo, store.RepoState{Checkout: t.Checkout, DefaultBranch: t.DefaultBranch,
				IndexPath: filepath.Join(mirror, ".gitnexus"), IndexedCommit: t.HeadSHA})
		},
		Facts: func(ctx context.Context, t review.Target, mirror string) string {
			return gn.Facts(ctx, mirror, t.Repo.Alias(), t.MergeBase)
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
	return app.PostSteps{
		Load: st.Load,
		HunkLines: func(ctx context.Context, m review.Meta) (map[string]map[int]bool, error) {
			diff, err := g.Diff(ctx, st.MirrorDir(m.Repo), m.MergeBase, m.HeadSHA)
			return gitx.HunkLines(diff), err
		},
		Publisher:    github.GitHub{Timeout: cfg.CallTimeout.Duration},
		SetPostedURL: st.SetPostedURL,
	}
}

func gateSteps(cfg config.Config) app.GateSteps {
	st := store.Store{Home: cfg.Home}
	g := gitx.Git{Timeout: cfg.CallTimeout.Duration}
	min, _ := review.ParseSeverity(cfg.GateSeverity)
	return app.GateSteps{
		Head: func(ctx context.Context, dir string) (review.RepoID, string, error) {
			root, err := g.Toplevel(ctx, dir)
			if err != nil {
				return review.RepoID{}, "", err
			}
			url, err := g.RemoteURL(ctx, root)
			if err != nil {
				return review.RepoID{}, "", err
			}
			repo, err := gitx.ParseRepoID(url)
			if err != nil {
				return repo, "", err
			}
			head, err := g.RevParse(ctx, root, "HEAD")
			return repo, head, err
		},
		Rules:   st.Rules,
		ForHead: st.ForHead,
		Min:     min,
		Enabled: cfg.GateEnabled,
	}
}
