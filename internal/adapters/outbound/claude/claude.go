// Package claude runs `claude -p` as the reviewer with a JSON schema.
package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/run"
)

type Claude struct {
	Bin     string
	Model   string
	Timeout time.Duration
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
	out, err := run.Cmd(ctx, c.Timeout, req.WorkDir, strings.NewReader(req.Prompt), c.Bin, args...)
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
