package app

import (
	"fmt"
	"strings"

	"github.com/tunedev/vouch/internal/core/review"
)

func rulesHeader(b *strings.Builder, title string, repo review.RepoID) {
	fmt.Fprintf(b, "# %s: %s\n\n", title, repo)
	fmt.Fprintf(b, "You are in a read-only checkout of this repository. GitNexus alias: %s; "+
		"you may run the gitnexus CLI read-only to see module boundaries.\n\n", repo.Alias())
}

// InitRulesPrompt asks the reviewer to draft rules.md from what the repository says about itself.
func InitRulesPrompt(repo review.RepoID, docs string) string {
	var b strings.Builder
	rulesHeader(&b, "Draft review rules", repo)
	b.WriteString(`You are drafting the rules vouch will apply when it reviews every change to this repository.

Read what the repository says about itself: the agent docs below, the README, contributing docs,
linter, formatter and CI configuration, and the test layout.

Write rules that:
- can be checked against a diff;
- each end with (source: <path>:<line>) naming where the repository states or practises it;
- include nothing the repository does not state or clearly practise;
- are grouped under short topic headings;
- number at most 30.

Return JSON with "markdown" (the whole rules.md) and "summary" (one paragraph: what you read and how many rules you wrote).

## Agent docs
`)
	if strings.TrimSpace(docs) == "" {
		docs = "(none found)\n"
	}
	b.WriteString(docs)
	return b.String()
}

// AmendRulesPrompt asks the reviewer for the smallest change to rules.md that expresses the person's intent.
func AmendRulesPrompt(repo review.RepoID, current, intent string) string {
	var b strings.Builder
	rulesHeader(&b, "Amend review rules", repo)
	fmt.Fprintf(&b, "The person wants this change to the rules:\n\n%s\n\n", strings.TrimSpace(intent))
	b.WriteString(`Return JSON with "markdown" (the whole new rules.md) and "summary" (what changed, in one or two sentences).
Change as little as possible: every rule unrelated to the change stays byte-identical.
A new or changed rule ends with (source: person's request) unless the repository itself states it.

## Current rules.md
`)
	b.WriteString(current)
	return b.String()
}
