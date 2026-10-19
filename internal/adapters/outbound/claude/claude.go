// Package claude runs `claude -p` as the reviewer with a JSON schema.
package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/run"
)

// Claude reviews with Bin. A non-empty TokenFile holds the OAuth token the reviewer authenticates with,
// passed to it as CLAUDE_CODE_OAUTH_TOKEN; otherwise the reviewer uses vouch's own environment and login.
type Claude struct {
	Bin       string
	Model     string
	Timeout   time.Duration
	TokenFile string
}

func (c Claude) Name() string { return "claude" }

type envelope struct {
	StructuredOutput json.RawMessage `json:"structured_output"`
	IsError          bool            `json:"is_error"`
	Result           string          `json:"result"`
}

func (c Claude) Review(ctx context.Context, req ports.ReviewRequest) (ports.ReviewOutput, error) {
	args := []string{"-p", "--output-format", "json", "--json-schema", string(req.Schema), "--permission-mode", "plan"}
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	extra, err := c.env()
	if err != nil {
		return ports.ReviewOutput{}, err
	}
	out, err := run.CmdEnv(ctx, c.Timeout, req.WorkDir, extra, strings.NewReader(req.Prompt), c.Bin, args...)
	if err != nil {
		return ports.ReviewOutput{}, fmt.Errorf("%w: %v", ports.ErrTransient, err)
	}
	var env envelope
	if err := json.Unmarshal(out, &env); err != nil {
		return ports.ReviewOutput{Raw: out}, nil
	}
	if env.IsError {
		return ports.ReviewOutput{}, fmt.Errorf("%w: claude: %s", ports.ErrTransient, env.Result)
	}
	ver, _ := run.Cmd(ctx, 30*time.Second, "", nil, c.Bin, "--version")
	return ports.ReviewOutput{Raw: env.StructuredOutput, Version: strings.TrimSpace(string(ver)), Model: c.Model}, nil
}

// env is the reviewer's extra environment: the token from TokenFile, when one is set. Errors name the file,
// never its content.
func (c Claude) env() ([]string, error) {
	if c.TokenFile == "" {
		return nil, nil
	}
	b, err := os.ReadFile(c.TokenFile)
	if err != nil {
		return nil, fmt.Errorf("claude_token_file %s: %w", c.TokenFile, errors.Unwrap(err))
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return nil, fmt.Errorf("claude_token_file %s is empty", c.TokenFile)
	}
	return []string{"CLAUDE_CODE_OAUTH_TOKEN=" + tok}, nil
}
