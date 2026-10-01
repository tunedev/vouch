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
	segments   = regexp.MustCompile(`&&|\|\||;|\|`)
	assigns    = regexp.MustCompile(`^(\w+=\S*\s+)*`)
	gitPush    = regexp.MustCompile(`^git(?:\s+-C\s+(\S+))?\s+push\b`)
	ghPRCreate = regexp.MustCompile(`^gh\s+pr\s+create\b`)
)

// ShouldGate reports whether command pushes or opens a PR, and the directory it acts on.
func ShouldGate(command, cwd string) (string, bool) {
	for _, seg := range segments.Split(command, -1) {
		s := assigns.ReplaceAllString(strings.TrimSpace(seg), "")
		if m := gitPush.FindStringSubmatch(s); m != nil {
			if m[1] == "" {
				return cwd, true
			}
			if filepath.IsAbs(m[1]) {
				return m[1], true
			}
			return filepath.Join(cwd, m[1]), true
		}
		if ghPRCreate.MatchString(s) {
			return cwd, true
		}
	}
	return "", false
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
