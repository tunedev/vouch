// Package codex runs `codex exec` as the reviewer with a strict output schema.
package codex

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/run"
)

type Codex struct {
	Bin     string
	Model   string
	Sandbox string
	Timeout time.Duration
}

func (c Codex) Name() string { return "codex" }

func (c Codex) Review(ctx context.Context, req ports.ReviewRequest) (ports.ReviewOutput, error) {
	tmp, err := os.MkdirTemp("", "vouch-codex-")
	if err != nil {
		return ports.ReviewOutput{}, err
	}
	defer os.RemoveAll(tmp)
	schema, out := filepath.Join(tmp, "schema.json"), filepath.Join(tmp, "out.json")
	if err := os.WriteFile(schema, req.Schema, 0o644); err != nil {
		return ports.ReviewOutput{}, err
	}
	args := []string{"exec", "-C", req.WorkDir, "-s", c.Sandbox, "--output-schema", schema, "-o", out}
	if c.Model != "" {
		args = append(args, "-m", c.Model)
	}
	args = append(args, "-")
	if _, err := run.Cmd(ctx, c.Timeout, req.WorkDir, strings.NewReader(req.Prompt), c.Bin, args...); err != nil {
		return ports.ReviewOutput{}, fmt.Errorf("%w: %v", ports.ErrTransient, err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		return ports.ReviewOutput{}, fmt.Errorf("%w: codex wrote no output: %v", ports.ErrTransient, err)
	}
	ver, _ := run.Cmd(ctx, 30*time.Second, "", nil, c.Bin, "--version")
	return ports.ReviewOutput{Raw: raw, Version: strings.TrimSpace(string(ver)), Model: c.Model}, nil
}
