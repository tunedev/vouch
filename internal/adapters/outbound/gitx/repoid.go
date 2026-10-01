package gitx

import (
	"context"
	"fmt"
	"strings"

	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/run"
)

// ParseRepoID takes host/owner/name from the last three path segments of a remote URL.
func ParseRepoID(url string) (review.RepoID, error) {
	s := url
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	s = strings.Replace(s, ":", "/", 1)
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '/' })
	if len(parts) < 3 {
		return review.RepoID{}, fmt.Errorf("cannot read host/owner/repo from remote %q", url)
	}
	host := parts[len(parts)-3]
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	return review.RepoID{
		Host:  host,
		Owner: parts[len(parts)-2],
		Name:  strings.TrimSuffix(parts[len(parts)-1], ".git"),
	}, nil
}

// RepoID identifies the repo at root by its origin remote. An SSH remote's host is
// resolved through ssh config, so a Host alias becomes the real hostname.
func (g Git) RepoID(ctx context.Context, root string) (review.RepoID, error) {
	url, err := g.RemoteURL(ctx, root)
	if err != nil {
		return review.RepoID{}, err
	}
	id, err := ParseRepoID(url)
	if err != nil || !isSSH(url) {
		return id, err
	}
	id.Host, err = g.sshHostname(ctx, id.Host)
	return id, err
}

// isSSH reports an ssh:// URL or scp-like user@host:path, where no slash precedes the first colon.
func isSSH(url string) bool {
	if strings.HasPrefix(url, "ssh://") {
		return true
	}
	before, _, found := strings.Cut(url, ":")
	return found && !strings.Contains(url, "://") && !strings.Contains(before, "/")
}

func (g Git) sshHostname(ctx context.Context, alias string) (string, error) {
	out, err := run.Cmd(ctx, g.Timeout, "", nil, "ssh", "-G", alias)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(out), "\n") {
		if host, ok := strings.CutPrefix(line, "hostname "); ok {
			return strings.TrimSpace(host), nil
		}
	}
	return "", fmt.Errorf("ssh -G %s printed no hostname", alias)
}
