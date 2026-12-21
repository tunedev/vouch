package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/adapters/inbound/githooks"
	"github.com/tunedev/vouch/internal/adapters/outbound/discord"
	"github.com/tunedev/vouch/internal/adapters/outbound/signer"
	"github.com/tunedev/vouch/internal/config"
	"github.com/tunedev/vouch/internal/core/review"
	runner "github.com/tunedev/vouch/internal/run"
)

const notifyTimeout = 5 * time.Second

// needsAck posts the ack link for a review to the person's webhook, once per review. pushed names the refs
// a pre-push gate was given; with none, the branch is the one checked out in dir.
func needsAck(cfg config.Config, dir string, pushed []githooks.Pushed) func(context.Context, review.RepoID, review.Review, review.Policy) {
	return func(ctx context.Context, repo review.RepoID, rv review.Review, p review.Policy) {
		hook, err := os.ReadFile(filepath.Join(cfg.Home, "discord_webhook"))
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				slog.ErrorContext(ctx, "ack notice", "error", err.Error())
			}
			return
		}
		marker := filepath.Join(cfg.Home, "notified", rv.Meta.ID)
		if _, err := os.Stat(marker); err == nil {
			return
		}
		text := ackMessage(repo, branchOf(ctx, cfg, dir, rv, pushed), rv, p, ackLink(cfg, rv.Meta.ID))
		if err := discord.Post(ctx, strings.TrimSpace(string(hook)), text, notifyTimeout); err != nil {
			slog.ErrorContext(ctx, "ack notice", "review_id", rv.Meta.ID, "error", err.Error())
			return
		}
		if err := markNotified(marker); err != nil {
			slog.ErrorContext(ctx, "ack notice marker", "error", err.Error())
		}
	}
}

func markNotified(marker string) error {
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		return err
	}
	return os.WriteFile(marker, nil, 0o644)
}

func ackMessage(repo review.RepoID, branch string, rv review.Review, p review.Policy, link string) string {
	text := fmt.Sprintf("%s/%s %s: review %s needs your ack. %d finding(s) below %s.",
		repo.Owner, repo.Name, branch, rv.Meta.ID, len(rv.Result.Findings), p.GateSeverity)
	if link != "" {
		text += "\n" + link
	}
	return text
}

// ackLink is the ack page of review id, or empty before the signer has an rp.json.
func ackLink(cfg config.Config, id string) string {
	rp, err := signer.ReadRP(signer.FromEnv(os.Getenv, cfg.CallTimeout.Duration).Dir)
	if err != nil || rp.ID == "" {
		return ""
	}
	return "https://" + rp.ID + "/review/" + id
}

// branchOf is the pushed branch whose sha is rv's head, else the first pushed branch, else the one checked out in dir,
// or "(detached)" on a detached HEAD.
func branchOf(ctx context.Context, cfg config.Config, dir string, rv review.Review, pushed []githooks.Pushed) string {
	for _, p := range pushed {
		if p.SHA == rv.Meta.HeadSHA {
			return strings.TrimPrefix(p.Ref, "refs/heads/")
		}
	}
	if len(pushed) > 0 {
		return strings.TrimPrefix(pushed[0].Ref, "refs/heads/")
	}
	out, err := runner.Cmd(ctx, cfg.CallTimeout.Duration, dir, nil, "git", "branch", "--show-current")
	if err != nil {
		return "(unknown)"
	}
	if branch := strings.TrimSpace(string(out)); branch != "" {
		return branch
	}
	return "(detached)"
}
