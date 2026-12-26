// Package hook adapts Claude Code's PreToolUse and PostToolUse hooks to vouch.
package hook

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type Payload struct {
	HookEventName string `json:"hook_event_name"`
	ToolName      string `json:"tool_name"`
	ToolInput     struct {
		Command      string `json:"command"`
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
	} `json:"tool_input"`
	Cwd string `json:"cwd"`
}

var (
	segments = regexp.MustCompile(`&&|\|\||;|\||&|\n`)
	assigns  = regexp.MustCompile(`^(\w+=\S*\s+)*`)
)

type Action string

const (
	Push        Action = "push"
	PRCreate    Action = "pr_create"
	Commit      Action = "commit"
	AckAction   Action = "ack"
	RulesAccept Action = "rules_accept"
	RepoSet     Action = "repo_set"
	Passkey     Action = "passkey"
)

// Match is one action a command performs and the directory it acts on.
type Match struct {
	Action Action
	Dir    string
}

// Classify lists, in order, the pushes, PR creations, commits, vouch acks, vouch rules accepts, vouch repo sets
// and unsets, and vouch passkey adds, removes and webhook changes in command.
// A preceding `cd <path>` segment changes the directory for later segments.
func Classify(command, cwd string) []Match {
	dir := cwd
	var ms []Match
	for _, seg := range segments.Split(command, -1) {
		s := strings.TrimRight(strings.TrimLeft(strings.TrimSpace(seg), "({ \t"), ")} \t")
		words := commandWords(strings.Fields(assigns.ReplaceAllString(s, "")))
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "cd":
			if len(words) > 1 {
				dir = resolve(dir, words[1])
			}
		case "git":
			switch sub, d := gitSub(words[1:], dir); sub {
			case "push":
				ms = append(ms, Match{Push, d})
			case "commit":
				ms = append(ms, Match{Commit, d})
			}
		case "gh":
			if len(words) > 2 && words[1] == "pr" && words[2] == "create" {
				ms = append(ms, Match{PRCreate, dir})
			}
		default:
			if filepath.Base(words[0]) != "vouch" || len(words) < 2 {
				break
			}
			switch {
			case words[1] == "ack":
				ms = append(ms, Match{AckAction, dir})
			case words[1] == "rules" && len(words) > 2 && words[2] == "accept":
				ms = append(ms, Match{RulesAccept, dir})
			case words[1] == "repo" && len(words) > 2 && (words[2] == "set" || words[2] == "unset"):
				ms = append(ms, Match{RepoSet, dir})
			case words[1] == "passkey" && len(words) > 2 && slices.Contains([]string{"add", "remove", "webhook"}, words[2]):
				ms = append(ms, Match{Passkey, dir})
			}
		}
	}
	return ms
}

var wrappers = []string{"env", "command", "exec", "time", "nohup", "sudo", "!", "then", "do", "else"}

// commandWords drops leading wrappers, sudo's options, and shell keywords, and unquotes the command word.
func commandWords(words []string) []string {
	for len(words) > 0 && slices.Contains(wrappers, words[0]) {
		if words[0] == "sudo" {
			words = sudoOptions(words)
		}
		words = words[1:]
	}
	if len(words) > 0 {
		words[0] = strings.Trim(words[0], `"'`)
	}
	return words
}

// sudoArgLetters are the sudo short options that take an argument; sudoArgLongs the long ones.
const sudoArgLetters = "CDRTUghprtu"

var sudoArgLongs = []string{"--chdir", "--chroot", "--close-from", "--command-timeout", "--group", "--host",
	"--other-user", "--prompt", "--role", "--type", "--user"}

// sudoOptions drops the options, and their arguments, that follow words[0], a sudo, keeping words[0].
func sudoOptions(words []string) []string {
	rest := words[1:]
	for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
		opt := rest[0]
		rest = rest[1:]
		if opt == "--" {
			break
		}
		if takesNextArg(opt) && len(rest) > 0 {
			rest = rest[1:]
		}
	}
	return append(words[:1:1], rest...)
}

// takesNextArg reports whether sudo option opt takes its argument from the next word.
func takesNextArg(opt string) bool {
	if strings.HasPrefix(opt, "--") {
		return slices.Contains(sudoArgLongs, opt)
	}
	for i, c := range opt[1:] {
		if strings.ContainsRune(sudoArgLetters, c) {
			return i == len(opt)-2
		}
	}
	return false
}

// Find returns the first match whose action is one of as.
func Find(ms []Match, as ...Action) (Match, bool) {
	for _, m := range ms {
		if slices.Contains(as, m.Action) {
			return m, true
		}
	}
	return Match{}, false
}

// PushAfterCommit reports whether a push or PR creation follows a commit in ms, which the gate cannot judge
// before the command runs because the commit does not exist yet.
func PushAfterCommit(ms []Match) bool {
	committed := false
	for _, m := range ms {
		switch m.Action {
		case Commit:
			committed = true
		case Push, PRCreate:
			if committed {
				return true
			}
		}
	}
	return false
}

// gitSub skips git global options and returns the subcommand and the directory it acts on.
func gitSub(args []string, dir string) (string, string) {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-C" && i+1 < len(args):
			i++
			dir = resolve(dir, args[i])
		case a == "-c" && i+1 < len(args):
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return a, dir
		}
	}
	return "", dir
}

func resolve(base, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(base, p)
}

// PreMatcher is the tools the PreToolUse hook sees: Bash for gating and refusals, the file tools for the vouch home guard.
const PreMatcher = "Bash|Edit|Write|MultiEdit|NotebookEdit"

var matchers = map[string]string{"PreToolUse": PreMatcher, "PostToolUse": "Bash"}

func Deny(reason string) []byte {
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason,
	}})
	return b
}

// Install adds the vouch hook running command for PreToolUse (PreMatcher) and PostToolUse (Bash), once each, and
// corrects the matcher of an entry already present.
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
	changed := false
	for _, event := range []string{"PreToolUse", "PostToolUse"} {
		entries, _ := hooks[event].([]any)
		if entry := withCommand(entries, command); entry != nil {
			if entry["matcher"] != matchers[event] {
				entry["matcher"] = matchers[event]
				changed = true
			}
			continue
		}
		hooks[event] = append(entries, map[string]any{
			"matcher": matchers[event],
			"hooks":   []any{map[string]any{"type": "command", "command": command, "timeout": 15, "statusMessage": "vouch"}},
		})
		changed = true
	}
	if !changed {
		return false, nil
	}
	settings["hooks"] = hooks
	out, _ := json.MarshalIndent(settings, "", "  ")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(settingsPath, append(out, '\n'), 0o644)
}

// withCommand returns the entry among entries that runs command.
func withCommand(entries []any, command string) map[string]any {
	for _, entry := range entries {
		for _, h := range asList(entry, "hooks") {
			if m, ok := h.(map[string]any); ok && m["command"] == command {
				e, _ := entry.(map[string]any)
				return e
			}
		}
	}
	return nil
}

func asList(v any, key string) []any {
	m, _ := v.(map[string]any)
	l, _ := m[key].([]any)
	return l
}
