// Package github talks to GitHub through the gh CLI.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/core/ports"
	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/run"
)

// ErrNoPR means no pull request exists for the checkout, including a checkout whose
// remotes are not on a GitHub host.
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
		if strings.Contains(err.Error(), "no pull requests found") ||
			strings.Contains(err.Error(), "point to a known GitHub host") {
			return PR{}, ErrNoPR
		}
		return PR{}, err
	}
	var pr PR
	return pr, json.Unmarshal(out, &pr)
}

// PRHead returns the current head SHA of pull request pr in repo, from any working directory.
func (g GitHub) PRHead(ctx context.Context, repo review.RepoID, pr int) (string, error) {
	out, err := run.Cmd(ctx, g.Timeout, "", nil, "gh", "pr", "view", strconv.Itoa(pr), "-R", repo.String(), "--json", "headRefOid")
	if err != nil {
		return "", err
	}
	var p PR
	return p.HeadRefOid, json.Unmarshal(out, &p)
}

type reviewComment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Side string `json:"side"`
	Body string `json:"body"`
}

type reviewPayload struct {
	CommitID string          `json:"commit_id"`
	Event    string          `json:"event"`
	Body     string          `json:"body"`
	Comments []reviewComment `json:"comments"`
}

// Publish creates one COMMENT review; GitHub rejects approve or request-changes on the author's own PR.
func (g GitHub) Publish(ctx context.Context, p ports.Publication) (string, error) {
	payload := reviewPayload{CommitID: p.CommitSHA, Event: "COMMENT", Body: p.Body, Comments: []reviewComment{}}
	for _, c := range p.Comments {
		payload.Comments = append(payload.Comments, reviewComment{Path: c.Path, Line: c.Line, Side: "RIGHT", Body: c.Body})
	}
	in, _ := json.Marshal(payload)
	path := fmt.Sprintf("repos/%s/%s/pulls/%d/reviews", p.Repo.Owner, p.Repo.Name, p.PR)
	out, err := run.Cmd(ctx, g.Timeout, "", bytes.NewReader(in), "gh", "api", "--method", "POST", "--hostname", p.Repo.Host, path, "--input", "-")
	if err != nil && (strings.Contains(err.Error(), "422") || strings.Contains(err.Error(), "Unprocessable")) {
		return "", fmt.Errorf("%w: %w", ports.ErrCommentsRejected, err)
	}
	if err != nil {
		return "", err
	}
	var resp struct {
		HTMLURL string `json:"html_url"`
	}
	return resp.HTMLURL, json.Unmarshal(out, &resp)
}

// PRsForHead lists the open pull requests in repo whose head is sha.
func (g GitHub) PRsForHead(ctx context.Context, repo review.RepoID, sha string) ([]int, error) {
	path := fmt.Sprintf("repos/%s/%s/commits/%s/pulls", repo.Owner, repo.Name, sha)
	out, err := run.Cmd(ctx, g.Timeout, "", nil, "gh", "api", "--hostname", repo.Host, path)
	if err != nil {
		return nil, err
	}
	var prs []struct {
		Number int    `json:"number"`
		State  string `json:"state"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := json.Unmarshal(out, &prs); err != nil {
		return nil, err
	}
	var open []int
	for _, p := range prs {
		if p.State == "open" && p.Head.SHA == sha {
			open = append(open, p.Number)
		}
	}
	return open, nil
}
