package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
