package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/tunedev/vouch/internal/adapters/inbound/ackserver"
	"github.com/tunedev/vouch/internal/adapters/outbound/signer"
	"github.com/tunedev/vouch/internal/adapters/outbound/store"
	"github.com/tunedev/vouch/internal/config"
	"github.com/tunedev/vouch/internal/core/app"
	"github.com/tunedev/vouch/internal/core/review"
	runner "github.com/tunedev/vouch/internal/run"
)

// maxPending bounds the reviews the ack page lists.
const maxPending = 50

const ackServerUnitName = "vouch-ack-server.service"

const ackServerUnit = `[Unit]
Description=vouch ack server

[Service]
ExecStart=%h/.local/bin/vouch ack-server
Restart=on-failure

[Install]
WantedBy=default.target
`

// cmdAckServer serves the ack page on ack_listen until the process is signalled.
func cmdAckServer(ctx context.Context, cfg config.Config) int {
	srv := &http.Server{
		Addr:              cfg.AckListen,
		Handler:           ackserver.New(ackDeps(cfg)),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      cfg.CallTimeout.Duration + 30*time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	_, port, _ := net.SplitHostPort(cfg.AckListen)
	slog.InfoContext(ctx, "ack server", "listen", cfg.AckListen)
	fmt.Fprintf(os.Stderr, "vouch: ack server on http://%s; publish it on your tailnet once with: tailscale serve --bg %s\n", cfg.AckListen, port)
	return fail(srv.ListenAndServe())
}

func ackDeps(cfg config.Config) ackserver.Deps {
	st := store.Store{Home: cfg.Home}
	sg := signer.FromEnv(os.Getenv, cfg.CallTimeout.Duration)
	return ackserver.Deps{
		Pending:   pendingAcks(cfg, st, sg),
		Load:      st.Load,
		Blocking:  blocking(cfg),
		Challenge: ackserver.Challenger(st.Load, time.Now, activeCredentials(sg.Dir)),
		Ack: func(ctx context.Context, id string, statement review.AckStatement, assertion json.RawMessage) error {
			steps := ackSteps(cfg)
			steps.Sign = sg.SignPasskey(assertion)
			steps.Show = func(review.Review) {}
			_, err := app.Ack(ctx, steps, "", id, &statement)
			return err
		},
		Enroll: sg.EnrollPasskey,
		Now:    time.Now,
		RPID:   rpID(sg.Dir),
	}
}

// rpID reads rp.json's host on each call, so a relying party set up after the server starts is served;
// with no readable rp.json it is "".
func rpID(dir string) func() string {
	return func() string {
		rp, err := signer.ReadRP(dir)
		if err != nil {
			return ""
		}
		return rp.ID
	}
}

func activeCredentials(dir string) func() ([]string, error) {
	return func() ([]string, error) {
		pks, err := signer.Passkeys(dir)
		var ids []string
		for _, pk := range pks {
			if pk.Active {
				ids = append(ids, pk.ID())
			}
		}
		return ids, err
	}
}

// pendingAcks lists, across signed repos, the newest review of each key that has no verified ack and that
// the gate refuses, as blocking or as unacked, newest first and at most maxPending.
func pendingAcks(cfg config.Config, st store.Store, sg signer.Signer) func(ctx context.Context) ([]ackserver.Item, error) {
	return func(ctx context.Context) ([]ackserver.Item, error) {
		repos, err := st.Repos()
		if err != nil {
			return nil, err
		}
		var items []ackserver.Item
		for _, repo := range repos {
			if st.Mode(repo) != review.Signed {
				continue
			}
			found, err := repoPending(ctx, cfg, st, sg, repo)
			if err != nil {
				return nil, err
			}
			items = append(items, found...)
		}
		slices.SortFunc(items, func(a, b ackserver.Item) int { return b.StartedAt.Compare(a.StartedAt) })
		return items[:min(len(items), maxPending)], nil
	}
}

func repoPending(ctx context.Context, cfg config.Config, st store.Store, sg signer.Signer, repo review.RepoID) ([]ackserver.Item, error) {
	metas, err := st.List(repo)
	if err != nil {
		return nil, err
	}
	policy := cfg.For(repo)
	seen := map[string]bool{}
	var items []ackserver.Item
	for _, m := range metas {
		if seen[m.Key] || len(seen) == maxPending {
			continue
		}
		seen[m.Key] = true
		if sg.Verified(ctx, m) {
			continue
		}
		rv, err := st.Load(m.ID)
		if err != nil {
			return nil, err
		}
		if standing := app.Standing(rv, policy); standing != "blocking" && standing != "unacked" {
			continue
		}
		items = append(items, ackserver.Item{ID: m.ID, Repo: m.Repo.String(), Label: m.Label, Key: m.Key,
			StartedAt: m.StartedAt, Blocking: len(rv.Result.AtOrAbove(policy.GateSeverity))})
	}
	return items, nil
}

// blocking counts a review's findings at or above its repo's gate severity.
func blocking(cfg config.Config) func(rv review.Review) int {
	return func(rv review.Review) int { return len(rv.Result.AtOrAbove(cfg.For(rv.Meta.Repo).GateSeverity)) }
}

// cmdInstallAckServer writes the ack server's systemd user unit and enables and starts it.
func cmdInstallAckServer(ctx context.Context, cfg config.Config) int {
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	path := filepath.Join(home, ".config", "systemd", "user", ackServerUnitName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fail(err)
	}
	if err := os.WriteFile(path, []byte(ackServerUnit), 0o644); err != nil {
		return fail(err)
	}
	for _, args := range [][]string{{"--user", "daemon-reload"}, {"--user", "enable", "--now", ackServerUnitName}} {
		if _, err := runner.Cmd(ctx, cfg.CallTimeout.Duration, "", nil, "systemctl", args...); err != nil {
			return fail(err)
		}
	}
	_, port, _ := net.SplitHostPort(cfg.AckListen)
	fmt.Printf("vouch: %s installed and started; publish it on your tailnet once with: tailscale serve --bg %s\n", path, port)
	return 0
}
