package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tunedev/vouch/internal/core/ports"
)

// fakeClaude is a claude that answers with the CLAUDE_CODE_OAUTH_TOKEN it was started with.
func fakeClaude(t *testing.T) string {
	bin := filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '{\"structured_output\":{\"token\":\"%s\"}}' \"$CLAUDE_CODE_OAUTH_TOKEN\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestReviewPassesTheTokenFileToClaude(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("tok-from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		tokenFile, want string
	}{"set": {file, `"token":"tok-from-file"`}, "unset": {"", `"token":""`}} {
		cl := Claude{Bin: fakeClaude(t), Timeout: 10 * time.Second, TokenFile: c.tokenFile}
		out, err := cl.Review(context.Background(), ports.ReviewRequest{WorkDir: t.TempDir(), Prompt: "p", Schema: []byte("{}")})
		if err != nil || !strings.Contains(string(out.Raw), c.want) {
			t.Errorf("%s: raw %s err %v, want %s", name, out.Raw, err, c.want)
		}
	}
}

func TestReviewFailsOnAnUnreadableTokenFile(t *testing.T) {
	cl := Claude{Bin: fakeClaude(t), Timeout: 10 * time.Second, TokenFile: filepath.Join(t.TempDir(), "missing")}
	_, err := cl.Review(context.Background(), ports.ReviewRequest{WorkDir: t.TempDir(), Prompt: "p", Schema: []byte("{}")})
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("err %v, want one naming the token file", err)
	}
}
