// Package review holds the entities of a code review: what is reviewed, what was found, and its record.
package review

import (
	"fmt"
	"path/filepath"
	"regexp"
)

type Kind string

const (
	KindPR     Kind = "pr"
	KindBranch Kind = "branch"
	KindRange  Kind = "range"
	KindLocal  Kind = "local"
)

type RepoID struct {
	Host  string `json:"host"`
	Owner string `json:"owner"`
	Name  string `json:"name"`
}

func (r RepoID) Path() string   { return filepath.Join(r.Host, r.Owner, r.Name) }
func (r RepoID) Alias() string  { return r.Owner + "__" + r.Name }
func (r RepoID) String() string { return r.Host + "/" + r.Owner + "/" + r.Name }

// Target is a change set resolved to immutable SHAs. BaseSHA and MergeBase are filled once the mirror holds both ends.
type Target struct {
	Kind          Kind
	Label         string
	Repo          RepoID
	Checkout      string
	RemoteURL     string
	DefaultBranch string
	PR            int
	Title         string
	Body          string
	URL           string
	BaseSHA       string
	HeadSHA       string
	MergeBase     string
}

var unsafe = regexp.MustCompile(`[^A-Za-z0-9]+`)

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func (t Target) Slug() string {
	switch t.Kind {
	case KindPR:
		return fmt.Sprintf("pr%d", t.PR)
	case KindRange:
		return "range-" + short(t.BaseSHA) + "-" + short(t.HeadSHA)
	default:
		return string(t.Kind) + "-" + unsafe.ReplaceAllString(t.Label, "-")
	}
}
