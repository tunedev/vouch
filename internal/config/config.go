// Package config resolves vouch configuration: defaults, then config.toml, then VOUCH_* env.
// Flags are applied by the caller after Load.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

type Duration struct{ time.Duration }

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	d.Duration = v
	return err
}

func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

type Config struct {
	Reviewer      string   `toml:"reviewer"`
	Model         string   `toml:"model"`
	Sandbox       string   `toml:"sandbox"`
	ReviewTimeout Duration `toml:"review_timeout"`
	CallTimeout   Duration `toml:"call_timeout"`
	IndexTimeout  Duration `toml:"index_timeout"`
	Retries       int      `toml:"retries"`
	MaxSymbols    int      `toml:"max_symbols"`
	DetectLimit   int      `toml:"detect_limit"`
	GateSeverity  string   `toml:"gate_severity"`
	GateEnabled   bool     `toml:"gate_enabled"`
	GitNexusBin   string   `toml:"gitnexus_bin"`
	LogLevel      string   `toml:"log_level"`
	Home          string   `toml:"-"`
}

func Defaults() Config {
	return Config{
		Reviewer:      "codex",
		Sandbox:       "read-only",
		ReviewTimeout: Duration{20 * time.Minute},
		CallTimeout:   Duration{2 * time.Minute},
		IndexTimeout:  Duration{30 * time.Minute},
		Retries:       1,
		MaxSymbols:    5,
		DetectLimit:   8,
		GateSeverity:  "blocker",
		GateEnabled:   true,
		GitNexusBin:   "gitnexus",
		LogLevel:      "info",
	}
}

// Home returns VOUCH_HOME, or ~/.vouch.
func Home(getenv func(string) string) (string, error) {
	if h := getenv("VOUCH_HOME"); h != "" {
		return h, nil
	}
	u, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(u, ".vouch"), nil
}

func Load(home string, getenv func(string) string) (Config, error) {
	c := Defaults()
	c.Home = home
	md, err := toml.DecodeFile(filepath.Join(home, "config.toml"), &c)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return c, fmt.Errorf("config.toml: %w", err)
	}
	if keys := md.Undecoded(); len(keys) > 0 {
		return c, fmt.Errorf("config.toml: unknown key(s): %s", joinKeys(keys))
	}
	if err := applyEnv(&c, getenv); err != nil {
		return c, err
	}
	return c, c.Validate()
}

func joinKeys(keys []toml.Key) string {
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.String()
	}
	return strings.Join(names, ", ")
}

func applyEnv(c *Config, getenv func(string) string) error {
	strs := map[string]*string{
		"VOUCH_REVIEWER": &c.Reviewer, "VOUCH_MODEL": &c.Model, "VOUCH_SANDBOX": &c.Sandbox,
		"VOUCH_GATE_SEVERITY": &c.GateSeverity, "VOUCH_GITNEXUS_BIN": &c.GitNexusBin,
		"VOUCH_LOG_LEVEL": &c.LogLevel,
	}
	for k, p := range strs {
		if v := getenv(k); v != "" {
			*p = v
		}
	}
	durs := map[string]*Duration{
		"VOUCH_REVIEW_TIMEOUT": &c.ReviewTimeout, "VOUCH_CALL_TIMEOUT": &c.CallTimeout, "VOUCH_INDEX_TIMEOUT": &c.IndexTimeout,
	}
	for k, p := range durs {
		if v := getenv(k); v != "" {
			if err := p.UnmarshalText([]byte(v)); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		}
	}
	ints := map[string]*int{"VOUCH_RETRIES": &c.Retries, "VOUCH_MAX_SYMBOLS": &c.MaxSymbols, "VOUCH_DETECT_LIMIT": &c.DetectLimit}
	for k, p := range ints {
		if v := getenv(k); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
			*p = n
		}
	}
	if v := getenv("VOUCH_GATE_ENABLED"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("VOUCH_GATE_ENABLED: %w", err)
		}
		c.GateEnabled = b
	}
	return nil
}

func (c Config) Validate() error {
	var errs []error
	if c.Reviewer != "codex" && c.Reviewer != "claude" {
		errs = append(errs, fmt.Errorf("reviewer must be codex or claude, got %q", c.Reviewer))
	}
	if c.Sandbox != "read-only" {
		errs = append(errs, fmt.Errorf("sandbox must be read-only, got %q", c.Sandbox))
	}
	switch c.GateSeverity {
	case "blocker", "major", "minor", "nit":
	default:
		errs = append(errs, fmt.Errorf("gate_severity must be blocker|major|minor|nit, got %q", c.GateSeverity))
	}
	for name, d := range map[string]Duration{"review_timeout": c.ReviewTimeout, "call_timeout": c.CallTimeout, "index_timeout": c.IndexTimeout} {
		if d.Duration <= 0 {
			errs = append(errs, fmt.Errorf("%s must be positive", name))
		}
	}
	if c.Retries < 0 || c.MaxSymbols < 1 || c.DetectLimit < 1 {
		errs = append(errs, errors.New("retries must be >= 0; max_symbols and detect_limit >= 1"))
	}
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(c.LogLevel)); err != nil {
		errs = append(errs, fmt.Errorf("log_level must be debug|info|warn|error, got %q", c.LogLevel))
	}
	return errors.Join(errs...)
}

// Level is LogLevel as a slog level; Validate has already rejected anything else.
func (c Config) Level() slog.Level {
	var lvl slog.Level
	lvl.UnmarshalText([]byte(c.LogLevel))
	return lvl
}

// String renders the resolved config as TOML, with home as a comment.
func (c Config) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# home = %s\n", c.Home)
	toml.NewEncoder(&b).Encode(c)
	return b.String()
}
