package review

import (
	"strings"
	"testing"
	"time"
)

func meta() Meta {
	return Meta{ID: "2026-10-05T101500.000-local-feat-0cab559", Repo: RepoID{Host: "github.com", Owner: "acme", Name: "widget"},
		Key: "aaaaaaaaaaaa-bbbbbbbbbbbb", HeadTree: strings.Repeat("a", 40), BaseTree: strings.Repeat("b", 40)}
}

func TestStatementValidate(t *testing.T) {
	at := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	if err := NewAckStatement(meta(), at).Validate(); err != nil {
		t.Fatalf("valid statement rejected: %v", err)
	}
	legacy := meta()
	legacy.Key, legacy.HeadTree, legacy.BaseTree = "", "", ""
	if err := NewAckStatement(legacy, at).Validate(); err == nil || !strings.Contains(err.Error(), "vouch review --refresh") {
		t.Fatalf("a review without a tree key must ask for a refresh, got %v", err)
	}
	for name, mutate := range map[string]func(*AckStatement){
		"version":    func(s *AckStatement) { s.V = 2 },
		"repo":       func(s *AckStatement) { s.Repo = "" },
		"repo shape": func(s *AckStatement) { s.Repo = "a b/c/d" },
		"long id":    func(s *AckStatement) { s.ReviewID = strings.Repeat("a", 200) },
		"key":        func(s *AckStatement) { s.Key = "aaaa-bbbb" },
		"head tree":  func(s *AckStatement) { s.HeadTree = "xyz" },
		"review id":  func(s *AckStatement) { s.ReviewID = "../../etc/passwd" },
		"time":       func(s *AckStatement) { s.SignedAt = time.Time{} },
	} {
		s := NewAckStatement(meta(), at)
		mutate(&s)
		if s.Validate() == nil {
			t.Errorf("%s: invalid statement accepted", name)
		}
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{"": Standard, "standard": Standard, "signed": Signed, "bogus": Standard} {
		if got := ParseMode(in); got != want {
			t.Errorf("ParseMode(%q) = %q, want %q", in, got, want)
		}
	}
}
