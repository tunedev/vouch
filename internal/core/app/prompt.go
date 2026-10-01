package app

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/tunedev/vouch/internal/core/review"
)

//go:embed discipline.md
var discipline string

type PromptInput struct {
	Target   review.Target
	Rules    string
	Diff     string
	Facts    string
	Previous string
}

func BuildPrompt(in PromptInput) string {
	t := in.Target
	var b strings.Builder
	fmt.Fprintf(&b, "# Review: %s %s\n\n", t.Repo, t.Slug())
	if t.Title != "" {
		fmt.Fprintf(&b, "Title: %s\nURL: %s\n", t.Title, t.URL)
	}
	fmt.Fprintf(&b, "Base: %s\nMerge-base: %s\nHead: %s\nGitNexus repo alias: %s\n\n", t.BaseSHA, t.MergeBase, t.HeadSHA, t.Repo.Alias())
	if t.Body != "" {
		fmt.Fprintf(&b, "## Description\n%s\n\n", t.Body)
	}
	fmt.Fprintf(&b, "## Repository rules\n%s\n\n", strings.TrimSpace(in.Rules))
	fmt.Fprintf(&b, "## Diff (merge-base to head)\n```diff\n%s\n```\n\n", in.Diff)
	fmt.Fprintf(&b, "## Graph facts (GitNexus)\n%s\n\n", in.Facts)
	if in.Previous != "" {
		fmt.Fprintf(&b, "## Previous review (same target, earlier head)\n%s\n\n", in.Previous)
	}
	b.WriteString(discipline)
	return b.String()
}
