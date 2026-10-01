// Package github talks to GitHub through the gh CLI.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/run"
)

var ErrNoPR = errors.New("no pull request")

type PR struct {
	Number     int    `json:"number"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	URL        string `json:"url"`
	HeadRefOid string `json:"headRefOid"`
	BaseRefOid string `json:"baseRefOid"`
}

type GitHub struct{ Timeout time.Duration }

func (g GitHub) PRView(ctx context.Context, dir, arg string) (PR, error) {
	args := []string{"pr", "view"}
	if arg != "" {
		args = append(args, arg)
	}
	args = append(args, "--json", "number,title,body,url,headRefOid,baseRefOid")
	out, err := run.Cmd(ctx, g.Timeout, dir, nil, "gh", args...)
	if err != nil {
		if strings.Contains(err.Error(), "no pull requests found") {
			return PR{}, ErrNoPR
		}
		return PR{}, err
	}
	var pr PR
	return pr, json.Unmarshal(out, &pr)
}
