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
		{"vouch rules accept", []Match{{RulesAccept, "/w"}}},
		{"env vouch rules accept", []Match{{RulesAccept, "/w"}}},
		{"cd /r && ~/.local/bin/vouch rules accept", []Match{{RulesAccept, "/r"}}},
		{`vouch rules amend "accept canaries"`, nil},
		{"vouch init", nil},
		{"echo vouch rules accept", nil},
		{"vouch list", nil},
		{"env vouch ack", []Match{{AckAction, "/w"}}},
		{"command vouch ack", []Match{{AckAction, "/w"}}},
		{"exec vouch ack", []Match{{AckAction, "/w"}}},
		{"time vouch ack", []Match{{AckAction, "/w"}}},
		{"nohup vouch ack", []Match{{AckAction, "/w"}}},
		{"sudo env vouch ack", []Match{{AckAction, "/w"}}},
		{"! vouch ack", []Match{{AckAction, "/w"}}},
		{"if x; then vouch ack; fi", []Match{{AckAction, "/w"}}},
		{`"vouch" ack`, []Match{{AckAction, "/w"}}},
		{"'vouch' ack", []Match{{AckAction, "/w"}}},
		{"time git push", []Match{{Push, "/w"}}},
		{"echo vouch ack", nil},
		{`git commit -m "vouch ack"`, []Match{{Commit, "/w"}}},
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
		{"vouch repo set gate_severity minor", []Match{{RepoSet, "/w"}}},
		{"env vouch repo unset ack_below", []Match{{RepoSet, "/w"}}},
		{"vouch repo", nil},
		{"sudo /usr/local/bin/vouch passkey add --label ipad", []Match{{Passkey, "/w"}}},
		{"sudo vouch passkey remove abc", []Match{{Passkey, "/w"}}},
		{"vouch passkey webhook", []Match{{Passkey, "/w"}}},
		{"vouch passkey list", nil},
		{"sudo -n vouch passkey remove abc", []Match{{Passkey, "/w"}}},
		{"sudo -u root /usr/local/bin/vouch passkey add --label x", []Match{{Passkey, "/w"}}},
		{"sudo -E -g wheel vouch passkey webhook", []Match{{Passkey, "/w"}}},
		{"sudo --user=root vouch passkey remove abc", []Match{{Passkey, "/w"}}},
		{"sudo -- vouch passkey remove abc", []Match{{Passkey, "/w"}}},
		{"sudo -uroot vouch passkey remove abc", []Match{{Passkey, "/w"}}},
		{"sudo -nu root vouch passkey remove abc", []Match{{Passkey, "/w"}}},
		{"sudo -n vouch ack", []Match{{AckAction, "/w"}}},
		{"sudo -u me env vouch rules accept", []Match{{RulesAccept, "/w"}}},
		{"sudo -n git push", []Match{{Push, "/w"}}},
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

func TestWritesInside(t *testing.T) {
	home := t.TempDir()
	vh := filepath.Join(home, ".vouch")
	os.MkdirAll(vh, 0o755)
	link := filepath.Join(home, "link")
	os.Symlink(vh, link)
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"echo x > ~/.vouch/config.toml", true},
		{"echo x >>$HOME/.vouch/config.toml", true},
		{"printf x | tee ${HOME}/.vouch/config.toml", true},
		{"sed -i 's/a/b/' ~/.vouch/config.toml", true},
		{"rm -rf " + vh + "/repos", true},
		{"mv /tmp/x " + link + "/config.toml", true},
		{"cd /tmp && cp x ~/.vouch/", true},
		{"cd ~/.vouch && sed -i 's/blocker/nit/' config.toml", true},
		{"cd $HOME/.vouch; echo x > config.toml", true},
		{"cd ~/.vouch && cat config.toml > /tmp/out", false},
		{"cat ~/.vouch/config.toml", false},
		{"sed 's/a/b/' ~/.vouch/config.toml", false},
		{"grep gate ~/.vouch/config.toml > /tmp/out", false},
		{"echo x > /tmp/vouch-other", false},
		{"go test ./... 2>&1", false},
	} {
		if got := WritesInside(c.cmd, "/w", vh, home); got != c.want {
			t.Errorf("%q: got %v want %v", c.cmd, got, c.want)
		}
	}
}

func TestEditsInside(t *testing.T) {
	home := t.TempDir()
	vh := filepath.Join(home, ".vouch")
	os.MkdirAll(vh, 0o755)
	link := filepath.Join(home, "link")
	os.Symlink(vh, link)
	edit := func(path string) Payload {
		var p Payload
		p.ToolName, p.Cwd, p.ToolInput.FilePath = "Edit", home, path
		return p
	}
	for path, want := range map[string]bool{
		filepath.Join(vh, "config.toml"):            true,
		filepath.Join(link, "config.toml"):          true,
		".vouch/repos/x/rules.md":                   true,
		filepath.Join(vh, "new-file-not-there-yet"): true,
		filepath.Join(home, "project", "main.go"):   false,
		filepath.Join(home, ".vouchy", "x"):         false,
	} {
		if got := EditsInside(edit(path), vh); got != want {
			t.Errorf("%s: got %v want %v", path, got, want)
		}
	}
	var nb Payload
	nb.ToolName, nb.ToolInput.NotebookPath = "NotebookEdit", filepath.Join(vh, "n.ipynb")
	if !EditsInside(nb, vh) {
		t.Error("notebook_path inside the vouch home must count")
	}
}

func TestInstallUpgradesBashOnlyMatcher(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(p, []byte(`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/bin/vouch hook"}]}],`+
		`"PostToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/bin/vouch hook"}]}]}}`), 0o644)
	for i, want := range []bool{true, false} {
		if changed, err := Install(p, "/bin/vouch hook"); err != nil || changed != want {
			t.Fatalf("run %d: changed %v err %v", i, changed, err)
		}
	}
	var s struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
		} `json:"hooks"`
	}
	b, _ := os.ReadFile(p)
	json.Unmarshal(b, &s)
	if len(s.Hooks["PreToolUse"]) != 1 || s.Hooks["PreToolUse"][0].Matcher != PreMatcher || s.Hooks["PostToolUse"][0].Matcher != "Bash" {
		t.Fatalf("settings: %s", b)
	}
}
