package gitx

import (
	"regexp"
	"strconv"
	"strings"
)

var hunkHeader = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// HunkLines returns, per file, the new-side line numbers a PR review comment can anchor to.
func HunkLines(diff string) map[string]map[int]bool {
	out := map[string]map[int]bool{}
	var path string
	line := 0
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "+++ "):
			path = strings.TrimPrefix(strings.TrimPrefix(l, "+++ "), "b/")
			out[path] = map[int]bool{}
		case strings.HasPrefix(l, "--- "), strings.HasPrefix(l, "diff --git"):
		case hunkHeader.MatchString(l):
			line, _ = strconv.Atoi(hunkHeader.FindStringSubmatch(l)[1])
		case path == "" || line == 0:
		case strings.HasPrefix(l, "-"):
		case strings.HasPrefix(l, "+"), strings.HasPrefix(l, " "):
			out[path][line] = true
			line++
		}
	}
	return out
}
