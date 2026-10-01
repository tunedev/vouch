package gitx

import (
	"fmt"
	"strings"

	"github.com/tunedev/vouch/internal/core/review"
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
