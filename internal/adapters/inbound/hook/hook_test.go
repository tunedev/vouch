package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		cmd  string
		want []Match
	}{
		{"git push origin feat", []Match{{Push, "/w"}}},
		{"git add . && git commit -m x && git push", []Match{{Commit, "/w"}, {Push, "/w"}}},
		{"git -C ../other push", []Match{{Push, "/other"}}},
		{"FOO=1 git push --force-with-lease", []Match{{Push, "/w"}}},
		{"gh pr create --fill", []Match{{PRCreate, "/w"}}},
		{"git status", nil},
		{"echo git push", nil},
		{"ls", nil},
		{"vouch ack", []Match{{AckAction, "/w"}}},
		{"cd /r && ~/.local/bin/vouch ack 2026-x", []Match{{AckAction, "/r"}}},
		{"vouch list", nil},
		{"git add .\ngit push", []Match{{Push, "/w"}}},
		{"(git push)", []Match{{Push, "/w"}}},
		{"{ git push; }", []Match{{Push, "/w"}}},
		{"git --no-pager push", []Match{{Push, "/w"}}},
		{"git -c core.x=y push origin", []Match{{Push, "/w"}}},
		{"git --git-dir=.git push", []Match{{Push, "/w"}}},
		{"cd ../repo && git push", []Match{{Push, "/repo"}}},
		{"cd /abs && git -C sub push", []Match{{Push, "/abs/sub"}}},
		{"git push-foo", nil},
		{"git log --oneline", nil},
		{"git commit -m x", []Match{{Commit, "/w"}}},
		{"git -C ../o commit --amend --no-edit", []Match{{Commit, "/o"}}},
		{"git commit-tree abc", nil},
	}
	for _, c := range cases {
		if got := Classify(c.cmd, "/w"); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %v want %v", c.cmd, got, c.want)
		}
	}
}

func TestInstallIsIdempotentAndPreservesSettings(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(p, []byte(`{"model":"x","hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`), 0o644)
	for i, want := range []bool{true, false} {
		changed, err := Install(p, "/bin/vouch hook")
		if err != nil || changed != want {
			t.Fatalf("run %d: changed %v err %v", i, changed, err)
		}
	}
	var s map[string]any
	b, _ := os.ReadFile(p)
	json.Unmarshal(b, &s)
	hooks := s["hooks"].(map[string]any)
	if s["model"] != "x" || hooks["Stop"] == nil || len(hooks["PreToolUse"].([]any)) != 1 || len(hooks["PostToolUse"].([]any)) != 1 {
		t.Fatalf("settings: %s", b)
	}
}
