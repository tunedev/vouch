// Package ports declares what the core needs from a reviewer and a publisher.
package ports

import (
	"context"
	"errors"

	"github.com/tunedev/vouch/internal/core/review"
)

// ErrTransient marks a failure worth one retry: timeout, network, a crashed run.
var ErrTransient = errors.New("transient")

type ReviewRequest struct {
	Prompt  string
	WorkDir string
	Schema  []byte
}

type ReviewOutput struct {
	Raw     []byte
	Version string
	Model   string
}

type Reviewer interface {
	Name() string
	Review(ctx context.Context, req ReviewRequest) (ReviewOutput, error)
}

type InlineComment struct {
	Path string
	Line int
	Body string
}

type Publication struct {
	Repo      review.RepoID
	PR        int
	CommitSHA string
	Body      string
	Comments  []InlineComment
}

type Publisher interface {
	Publish(ctx context.Context, p Publication) (string, error)
}
