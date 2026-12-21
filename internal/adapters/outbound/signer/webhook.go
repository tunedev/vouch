package signer

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/adapters/outbound/discord"
)

const postTimeout = 10 * time.Second

var errNoWebhook = errors.New("no signer webhook: run: sudo /usr/local/bin/vouch passkey webhook")

func webhookPath(dir string) string { return filepath.Join(dir, "discord_webhook") }

// SignerWebhookReady fails unless the signer's webhook, dir/discord_webhook, exists.
func SignerWebhookReady(dir string) error {
	if _, err := os.Stat(webhookPath(dir)); errors.Is(err, fs.ErrNotExist) {
		return errNoWebhook
	} else if err != nil {
		return err
	}
	return nil
}

// PostSigner posts text to the signer's webhook.
func PostSigner(ctx context.Context, dir, text string) error {
	b, err := os.ReadFile(webhookPath(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return errNoWebhook
	}
	if err != nil {
		return err
	}
	return discord.Post(ctx, strings.TrimSpace(string(b)), text, postTimeout)
}

// TryWebhook posts a test message to url.
func TryWebhook(ctx context.Context, url string) error {
	return discord.Post(ctx, url, "vouch: test message from the ack signer", postTimeout)
}

// WriteSignerWebhook makes url the signer's webhook, readable only by the signer dir's owner.
func WriteSignerWebhook(dir, url string) error {
	return writeOwned(webhookPath(dir), []byte(url+"\n"), 0o600)
}
