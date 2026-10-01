package review

import (
	"fmt"
	"strings"
)

var order = []Severity{Blocker, Major, Minor, Nit}

// Render produces the human-readable review; it is also the posted body.
func Render(m Meta, r Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## vouch review: %s %s\n\n", m.Repo, m.Slug)
	fmt.Fprintf(&b, "**Verdict:** %s\n\n", r.Verdict)
	fmt.Fprintf(&b, "Head `%s`, merge-base `%s`, reviewer %s %s.\n", short(m.HeadSHA), short(m.MergeBase), m.Reviewer, m.Model)
	if r.Findings != nil {
		for _, sev := range order {
			for _, f := range *r.Findings {
				if f.Severity != sev {
					continue
				}
				fmt.Fprintf(&b, "\n### %s: `%s:%d`\n\n%s\n\n*Evidence:* %s\n", sev, f.Path, f.Line, f.Body, f.Evidence)
			}
		}
	}
	if r.Findings == nil || len(*r.Findings) == 0 {
		b.WriteString("\nNo findings.\n")
	}
	return b.String()
}
