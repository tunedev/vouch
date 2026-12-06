// Package gitnexus indexes the mirror and turns the change set into graph facts for the reviewer.
package gitnexus

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tunedev/vouch/internal/run"
)

type Symbol struct{ Type, Name, File string }

type GitNexus struct {
	Bin          string
	Timeout      time.Duration
	IndexTimeout time.Duration
	MaxSymbols   int
	DetectLimit  int
}

var changedLine = regexp.MustCompile(`^  ([A-Za-z]+) (.+) → (\S+)$`)
var prose = regexp.MustCompile(`\.(md|mdx|markdown|txt|rst|adoc)$`)

// ParseChanged reads "  Type Name → path" lines from detect-changes text, which has no JSON mode.
func ParseChanged(out string) []Symbol {
	var syms []Symbol
	for _, l := range strings.Split(out, "\n") {
		if m := changedLine.FindStringSubmatch(l); m != nil {
			syms = append(syms, Symbol{Type: m[1], Name: m[2], File: m[3]})
		}
	}
	return syms
}

// Rank separates code symbols from Markdown headings, which GitNexus also indexes as symbols.
func Rank(syms []Symbol) (code, docs []Symbol) {
	for _, s := range syms {
		if prose.MatchString(s.File) {
			docs = append(docs, s)
		} else {
			code = append(code, s)
		}
	}
	return code, docs
}

// Analyze rebuilds the mirror's index in full, since GitNexus's incremental update accumulates stale
// edges until it fails. It skips the full-text search indexes: detect-changes and impact never read
// them, and LadybugDB's FTS build hangs or crashes on some repos.
func (g GitNexus) Analyze(ctx context.Context, mirror, alias string) error {
	_, err := run.Cmd(ctx, g.IndexTimeout, mirror, nil, g.Bin, "analyze", "--force", "--skip-fts", "--name", alias, "--index-only")
	return err
}

func (g GitNexus) Facts(ctx context.Context, mirror, alias, mergeBase string) string {
	out, err := run.Cmd(ctx, g.Timeout, mirror, nil, g.Bin, "detect-changes", "-r", alias,
		"-s", "compare", "-b", mergeBase, "-l", strconv.Itoa(g.DetectLimit))
	if err != nil {
		return "GitNexus detect-changes failed: " + err.Error()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "### detect-changes (merge-base %s, capped at %d symbols)\n```\n%s\n```\n\n", mergeBase, g.DetectLimit, strings.TrimSpace(string(out)))

	code, docs := Rank(ParseChanged(string(out)))
	if len(code) == 0 {
		fmt.Fprintf(&b, "### Named risks\nNo changed code symbols in the graph; %d Markdown heading symbol(s) excluded. Review the diff on its own merits.\n", len(docs))
		return b.String()
	}
	fmt.Fprintf(&b, "### Named risks (upstream dependents, depth 2, capped at %d code symbols)\n", g.MaxSymbols)
	for i, s := range code {
		if i == g.MaxSymbols {
			fmt.Fprintf(&b, "- (capped: %d more changed code symbols not drilled into)\n", len(code)-g.MaxSymbols)
			break
		}
		b.WriteString(g.risks(ctx, mirror, alias, s))
	}
	if len(docs) > 0 {
		fmt.Fprintf(&b, "- (excluded: %d Markdown heading symbol(s))\n", len(docs))
	}
	return b.String()
}

type impact struct {
	Status          string `json:"status"`
	TotalCandidates int    `json:"totalCandidates"`
	ByDepth         map[string][]struct {
		Name         string  `json:"name"`
		FilePath     string  `json:"filePath"`
		RelationType string  `json:"relationType"`
		Confidence   float64 `json:"confidence"`
	} `json:"byDepth"`
}

func (g GitNexus) risks(ctx context.Context, mirror, alias string, s Symbol) string {
	out, err := run.Cmd(ctx, g.Timeout, mirror, nil, g.Bin, "impact", s.Name, "-r", alias, "-f", s.File,
		"--direction", "upstream", "--depth", "2", "--limit", "5")
	if err != nil {
		return fmt.Sprintf("- NOTE: impact failed for `%s` (%s): %v\n", s.Name, s.File, err)
	}
	var im impact
	if json.Unmarshal(out, &im) != nil {
		return fmt.Sprintf("- NOTE: impact returned no usable data for `%s` (%s)\n", s.Name, s.File)
	}
	if im.Status == "ambiguous" {
		return fmt.Sprintf("- NOTE: `%s` is ambiguous in the graph (%d candidates); skipped.\n", s.Name, im.TotalCandidates)
	}
	deps := im.ByDepth["1"]
	if len(deps) == 0 {
		return fmt.Sprintf("- CLEAN (graph): no direct dependents of %s `%s` (%s).\n", s.Type, s.Name, s.File)
	}
	var b strings.Builder
	for _, d := range deps {
		fmt.Fprintf(&b, "- RISK: `%s` in `%s` depends on changed %s `%s` (%s, confidence %.2f): verify it still holds.\n",
			d.Name, d.FilePath, s.Type, s.Name, d.RelationType, d.Confidence)
	}
	return b.String()
}
