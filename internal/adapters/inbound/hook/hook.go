// Package hook adapts Claude Code's PreToolUse hook to the vouch gate.
package hook

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type Payload struct {
	ToolName  string `json:"tool_name"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
	Cwd string `json:"cwd"`
}

var (
	segments = regexp.MustCompile(`&&|\|\||;|\||&|\n`)
	assigns  = regexp.MustCompile(`^(\w+=\S*\s+)*`)
)

// ShouldGate reports whether command pushes or opens a PR, and the directory it acts on.
// A preceding `cd <path>` segment changes the directory for later segments.
func ShouldGate(command, cwd string) (string, bool) {
	dir := cwd
	for _, seg := range segments.Split(command, -1) {
		s := strings.TrimRight(strings.TrimLeft(strings.TrimSpace(seg), "({ \t"), ")} \t")
		words := strings.Fields(assigns.ReplaceAllString(s, ""))
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "cd":
			if len(words) > 1 {
				dir = resolve(dir, words[1])
			}
		case "git":
			if d, ok := gitPushDir(words[1:], dir); ok {
				return d, true
			}
		case "gh":
			if len(words) > 2 && words[1] == "pr" && words[2] == "create" {
				return dir, true
			}
		}
	}
	return "", false
}

// gitPushDir skips git global options and reports whether the subcommand is push.
func gitPushDir(args []string, dir string) (string, bool) {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-C" && i+1 < len(args):
			i++
			dir = resolve(dir, args[i])
		case a == "-c" && i+1 < len(args):
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return dir, a == "push"
		}
	}
	return "", false
}

func resolve(base, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(base, p)
}

func Deny(reason string) []byte {
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason,
	}})
	return b
}

// Install adds a Bash PreToolUse hook running command to the settings file, once.
func Install(settingsPath, command string) (bool, error) {
	settings := map[string]any{}
	b, err := os.ReadFile(settingsPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &settings); err != nil {
			return false, err
		}
	}
	hooks, _ := settings["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	pre, _ := hooks["PreToolUse"].([]any)
	for _, entry := range pre {
		for _, h := range asList(entry, "hooks") {
			if m, ok := h.(map[string]any); ok && m["command"] == command {
				return false, nil
			}
		}
	}
	hooks["PreToolUse"] = append(pre, map[string]any{
		"matcher": "Bash",
		"hooks":   []any{map[string]any{"type": "command", "command": command, "timeout": 15, "statusMessage": "vouch gate"}},
	})
	settings["hooks"] = hooks
	out, _ := json.MarshalIndent(settings, "", "  ")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(settingsPath, append(out, '\n'), 0o644)
}

func asList(v any, key string) []any {
	m, _ := v.(map[string]any)
	l, _ := m[key].([]any)
	return l
}
