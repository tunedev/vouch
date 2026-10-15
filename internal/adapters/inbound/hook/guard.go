package hook

import (
	"path/filepath"
	"slices"
	"strings"
)

// EditsInside reports whether a file tool call targets a path inside dir.
func EditsInside(p Payload, dir string) bool {
	target := p.ToolInput.FilePath
	if target == "" {
		target = p.ToolInput.NotebookPath
	}
	return target != "" && inside(resolve(p.Cwd, target), dir)
}

// WritesInside reports whether command redirects output into dir, or runs a file-changing command with an
// operand inside it. A leading ~, $HOME or ${HOME} expands to userHome and $VOUCH_HOME to dir. A preceding
// `cd <path>` segment changes the directory later segments resolve against.
func WritesInside(command, cwd, dir, userHome string) bool {
	for _, seg := range segments.Split(command, -1) {
		words := commandWords(strings.Fields(assigns.ReplaceAllString(strings.TrimSpace(seg), "")))
		if len(words) == 0 {
			continue
		}
		if words[0] == "cd" {
			if len(words) > 1 {
				cwd = resolve(cwd, expand(words[1], userHome, dir))
			}
			continue
		}
		in := func(w string) bool { return inside(resolve(cwd, expand(w, userHome, dir)), dir) }
		for i := range words {
			if t, ok := redirectTarget(words, i); ok && in(t) {
				return true
			}
		}
		if writes(words) && slices.ContainsFunc(words[1:], func(w string) bool { return !strings.HasPrefix(w, "-") && in(w) }) {
			return true
		}
	}
	return false
}

// redirectTarget returns the file words[i] sends output to: the text after '>', or the next word.
func redirectTarget(words []string, i int) (string, bool) {
	_, after, ok := strings.Cut(words[i], ">")
	if !ok {
		return "", false
	}
	if after = strings.TrimLeft(after, ">|"); after != "" {
		return after, true
	}
	if i+1 < len(words) {
		return words[i+1], true
	}
	return "", false
}

func writes(words []string) bool {
	switch filepath.Base(words[0]) {
	case "tee", "mv", "cp", "rm", "ln", "truncate", "install", "chmod":
		return true
	case "sed":
		return slices.ContainsFunc(words[1:], func(w string) bool {
			return strings.HasPrefix(w, "-i") || strings.HasPrefix(w, "--in-place")
		})
	}
	return false
}

func expand(w, userHome, dir string) string {
	w = strings.Trim(w, `"'`)
	for prefix, to := range map[string]string{"~": userHome, "$HOME": userHome, "${HOME}": userHome, "$VOUCH_HOME": dir, "${VOUCH_HOME}": dir} {
		if w == prefix || strings.HasPrefix(w, prefix+"/") {
			return to + w[len(prefix):]
		}
	}
	return w
}

// inside reports whether p is dir or below it, comparing as given and with symlinks resolved.
func inside(p, dir string) bool {
	for _, d := range []string{filepath.Clean(dir), realPath(dir)} {
		for _, q := range []string{filepath.Clean(p), realPath(p)} {
			if rel, err := filepath.Rel(d, q); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
				return true
			}
		}
	}
	return false
}

// realPath resolves symlinks in p, or in its nearest existing parent when p does not exist yet.
func realPath(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p
	}
	return filepath.Join(realPath(parent), filepath.Base(p))
}
