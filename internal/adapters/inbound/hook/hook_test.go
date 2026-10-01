package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestShouldGate(t *testing.T) {
	cases := []struct {
		cmd, wantDir string
		gate         bool
	}{
		{"git push origin feat", "/w", true},
		{"git add . && git commit -m x && git push", "/w", true},
		{"git -C ../other push", "/other", true},
		{"FOO=1 git push --force-with-lease", "/w", true},
		{"gh pr create --fill", "/w", true},
		{"git status", "", false},
		{"echo git push", "", false},
		{"ls", "", false},
	}
	for _, c := range cases {
		dir, gate := ShouldGate(c.cmd, "/w")
		if gate != c.gate || (gate && dir != c.wantDir) {
			t.Errorf("%q: got %q %v", c.cmd, dir, gate)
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
	if s["model"] != "x" || hooks["Stop"] == nil || len(hooks["PreToolUse"].([]any)) != 1 {
		t.Fatalf("settings: %s", b)
	}
}
