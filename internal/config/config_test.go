package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestPrecedenceDefaultsFileEnv(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "config.toml"), []byte("model = \"from-file\"\nmax_symbols = 9\n"), 0o644)

	c, err := Load(home, env(map[string]string{"VOUCH_MODEL": "from-env"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Model != "from-env" || c.MaxSymbols != 9 || c.Reviewer != "codex" || c.ReviewTimeout.Duration != 20*time.Minute {
		t.Fatalf("got %+v", c)
	}
}

func TestInvalidConfigFailsLoudly(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "config.toml"), []byte("reviewer = \"gpt\"\n"), 0o644)
	_, err := Load(home, env(nil))
	if err == nil || !strings.Contains(err.Error(), "reviewer") {
		t.Fatalf("want reviewer error, got %v", err)
	}
	_, err = Load(t.TempDir(), env(map[string]string{"VOUCH_REVIEW_TIMEOUT": "soon"}))
	if err == nil || !strings.Contains(err.Error(), "VOUCH_REVIEW_TIMEOUT") {
		t.Fatalf("want timeout error, got %v", err)
	}
}

func TestUnknownConfigKeyFails(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "config.toml"), []byte("review_timout = \"5m\"\n"), 0o644)
	_, err := Load(home, env(nil))
	if err == nil || !strings.Contains(err.Error(), "unknown key(s): review_timout") {
		t.Fatalf("want unknown key error, got %v", err)
	}
}

func TestSandboxMustBeReadOnly(t *testing.T) {
	_, err := Load(t.TempDir(), env(map[string]string{"VOUCH_SANDBOX": "danger-full-access"}))
	if err == nil || !strings.Contains(err.Error(), "sandbox") {
		t.Fatalf("want sandbox error, got %v", err)
	}
}

func TestLogLevelFromEnvAndValidated(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "VOUCH_LOG_LEVEL" {
				return v
			}
			return ""
		}
	}
	c, err := Load(t.TempDir(), env("debug"))
	if err != nil || c.Level() != slog.LevelDebug {
		t.Fatalf("debug: %v %v", c.Level(), err)
	}
	if c, _ := Load(t.TempDir(), env("")); c.Level() != slog.LevelInfo {
		t.Fatalf("default must be info, got %v", c.Level())
	}
	if _, err := Load(t.TempDir(), env("loud")); err == nil {
		t.Fatal("unknown level must fail validation")
	}
}

var widget = review.RepoID{Host: "github.com", Owner: "acme", Name: "widget"}

func TestRepoTableOverridesOnlyItsKeys(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "config.toml"), []byte(`gate_severity = "major"
post_wait = "1m"

[repos."github.com/acme/widget"]
gate_severity = "minor"
ack_below = false
`), 0o644)
	c, err := Load(home, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := review.Policy{GateSeverity: review.Minor, AckBelow: false, PostReviews: false, PostWait: time.Minute}
	if got := c.For(widget); got != want {
		t.Fatalf("widget: got %+v want %+v", got, want)
	}
	other := review.RepoID{Host: "github.com", Owner: "acme", Name: "other"}
	want = review.Policy{GateSeverity: review.Major, AckBelow: true, PostReviews: false, PostWait: time.Minute}
	if got := c.For(other); got != want {
		t.Fatalf("other: got %+v want %+v", got, want)
	}
	d := c.Describe(widget)
	for _, line := range []string{`gate_severity = "minor"  # repo`, `ack_below = false  # repo`, `post_reviews = false  # global`, `post_wait = "1m0s"  # global`} {
		if !strings.Contains(d, line) {
			t.Errorf("describe missing %q:\n%s", line, d)
		}
	}
}

func TestRepoTableValidation(t *testing.T) {
	for _, c := range []struct{ toml, want string }{
		{"[repos.\"github.com/acme/widget\"]\ncolour = \"red\"\n", `unknown key(s): repos."github.com/acme/widget".colour`},
		{"[repos.\"github.com/acme/widget\"]\ngate_severity = \"huge\"\n", `repos."github.com/acme/widget": gate_severity must be blocker|major|minor|nit, got "huge"`},
		{"[repos.\"acme/widget\"]\nack_below = false\n", `repos."acme/widget": repo id must be host/owner/name`},
		{"[repos.\"github.com/acme/widget\"]\npost_wait = \"0s\"\n", `repos."github.com/acme/widget": post_wait must be positive`},
		{"post_wait = \"0s\"\n", "post_wait must be positive"},
	} {
		home := t.TempDir()
		os.WriteFile(filepath.Join(home, "config.toml"), []byte(c.toml), 0o644)
		if _, err := Load(home, env(nil)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: want %q, got %v", c.toml, c.want, err)
		}
	}
}

func TestSetAndUnsetRepoKey(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "config.toml")
	os.WriteFile(path, []byte("# mine\nmodel = \"m1\"\n"), 0o644)
	for k, v := range map[string]string{"gate_severity": "major", "ack_below": "false", "post_reviews": "true", "post_wait": "90s"} {
		if err := SetRepoKey(home, widget, k, v); err != nil {
			t.Fatalf("set %s: %v", k, err)
		}
	}
	c, err := Load(home, env(nil))
	want := review.Policy{GateSeverity: review.Major, AckBelow: false, PostReviews: true, PostWait: 90 * time.Second}
	if err != nil || c.For(widget) != want || c.Model != "m1" {
		t.Fatalf("got %+v model %q err %v", c.For(widget), c.Model, err)
	}
	for _, bad := range [][2]string{{"gate_severity", "huge"}, {"ack_below", "maybe"}, {"post_wait", "0s"}, {"colour", "red"}} {
		before, _ := os.ReadFile(path)
		if err := SetRepoKey(home, widget, bad[0], bad[1]); err == nil {
			t.Errorf("set %s=%s must fail", bad[0], bad[1])
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Errorf("a refused set must leave the file unchanged")
		}
	}
	for _, k := range []string{"gate_severity", "ack_below", "post_reviews", "post_wait"} {
		if err := UnsetRepoKey(home, widget, k); err != nil {
			t.Fatalf("unset %s: %v", k, err)
		}
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), "repos") || !strings.Contains(string(b), `model = "m1"`) {
		t.Fatalf("unsetting every key must drop the table and keep the rest:\n%s", b)
	}
}

func TestSetRepoKeyCreatesConfig(t *testing.T) {
	home := filepath.Join(t.TempDir(), "fresh")
	if err := SetRepoKey(home, widget, "gate_severity", "minor"); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(home, env(nil)); err != nil || c.For(widget).GateSeverity != review.Minor {
		t.Fatalf("%+v %v", c.For(widget), err)
	}
}

func TestAckListenDefaultsToLoopback(t *testing.T) {
	c, err := Load(t.TempDir(), env(nil))
	if err != nil || c.AckListen != "127.0.0.1:8475" {
		t.Fatalf("got %q, %v", c.AckListen, err)
	}
}

func TestAckListenRefusesANonLoopbackAddress(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:8475", "pc:8475"} {
		home := t.TempDir()
		os.WriteFile(filepath.Join(home, "config.toml"), []byte("ack_listen = \""+addr+"\"\n"), 0o644)
		_, err := Load(home, env(nil))
		if err == nil || !strings.Contains(err.Error(), "ack_listen") {
			t.Fatalf("%s: want ack_listen error, got %v", addr, err)
		}
	}
}
