// Package config resolves vouch configuration: defaults, then config.toml, then VOUCH_* env.
// Flags are applied by the caller after Load.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/tunedev/vouch/internal/core/review"
)

type Duration struct{ time.Duration }

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	d.Duration = v
	return err
}

func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

type Config struct {
	Reviewer        string                `toml:"reviewer"`
	Model           string                `toml:"model"`
	Sandbox         string                `toml:"sandbox"`
	ReviewTimeout   Duration              `toml:"review_timeout"`
	CallTimeout     Duration              `toml:"call_timeout"`
	IndexTimeout    Duration              `toml:"index_timeout"`
	Retries         int                   `toml:"retries"`
	MaxSymbols      int                   `toml:"max_symbols"`
	DetectLimit     int                   `toml:"detect_limit"`
	GateSeverity    string                `toml:"gate_severity"`
	GateEnabled     bool                  `toml:"gate_enabled"`
	AckBelow        bool                  `toml:"ack_below"`
	PostReviews     bool                  `toml:"post_reviews"`
	PostWait        Duration              `toml:"post_wait"`
	GitNexusBin     string                `toml:"gitnexus_bin"`
	ClaudeTokenFile string                `toml:"claude_token_file"`
	LogLevel        string                `toml:"log_level"`
	AckListen       string                `toml:"ack_listen"`
	Repos           map[string]RepoPolicy `toml:"repos"`
	Home            string                `toml:"-"`
}

// RepoPolicy is one [repos."<host>/<owner>/<repo>"] table; a nil field falls back to the global key of the same name.
type RepoPolicy struct {
	GateSeverity *string   `toml:"gate_severity"`
	AckBelow     *bool     `toml:"ack_below"`
	PostReviews  *bool     `toml:"post_reviews"`
	PostWait     *Duration `toml:"post_wait"`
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
		AckBelow:      true,
		PostWait:      Duration{3 * time.Minute},
		GitNexusBin:   "gitnexus",
		LogLevel:      "info",
		AckListen:     "127.0.0.1:8475",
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
	b, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Config{Home: home}, fmt.Errorf("config.toml: %w", err)
	}
	c, err := parse(home, string(b))
	if err != nil {
		return c, err
	}
	if err := applyEnv(&c, getenv); err != nil {
		return c, err
	}
	return c, c.Validate()
}

// parse applies config.toml content over the defaults and rejects unknown keys.
func parse(home, data string) (Config, error) {
	c := Defaults()
	c.Home = home
	md, err := toml.Decode(data, &c)
	if err != nil {
		return c, fmt.Errorf("config.toml: %w", err)
	}
	if keys := md.Undecoded(); len(keys) > 0 {
		return c, fmt.Errorf("config.toml: unknown key(s): %s", joinKeys(keys))
	}
	return c, nil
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
		"VOUCH_LOG_LEVEL": &c.LogLevel, "VOUCH_CLAUDE_TOKEN_FILE": &c.ClaudeTokenFile,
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
	if err := checkSeverity(c.GateSeverity); err != nil {
		errs = append(errs, err)
	}
	for name, d := range map[string]Duration{"review_timeout": c.ReviewTimeout, "call_timeout": c.CallTimeout,
		"index_timeout": c.IndexTimeout, "post_wait": c.PostWait} {
		if d.Duration <= 0 {
			errs = append(errs, fmt.Errorf("%s must be positive", name))
		}
	}
	for id, r := range c.Repos {
		if err := r.validate(id); err != nil {
			errs = append(errs, fmt.Errorf("repos.%q: %w", id, err))
		}
	}
	if c.Retries < 0 || c.MaxSymbols < 1 || c.DetectLimit < 1 {
		errs = append(errs, errors.New("retries must be >= 0; max_symbols and detect_limit >= 1"))
	}
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(c.LogLevel)); err != nil {
		errs = append(errs, fmt.Errorf("log_level must be debug|info|warn|error, got %q", c.LogLevel))
	}
	if !loopback(c.AckListen) {
		errs = append(errs, fmt.Errorf("ack_listen must be a loopback host:port, got %q", c.AckListen))
	}
	return errors.Join(errs...)
}

// loopback reports whether addr is host:port with a loopback IP or localhost as the host and a numeric port.
func loopback(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

func checkSeverity(s string) error {
	if _, err := review.ParseSeverity(s); err != nil {
		return fmt.Errorf("gate_severity must be blocker|major|minor|nit, got %q", s)
	}
	return nil
}

func (r RepoPolicy) validate(id string) error {
	var errs []error
	if parts := strings.Split(id, "/"); len(parts) != 3 || slices.Contains(parts, "") {
		errs = append(errs, errors.New("repo id must be host/owner/name"))
	}
	if r.GateSeverity != nil {
		errs = append(errs, checkSeverity(*r.GateSeverity))
	}
	if r.PostWait != nil && r.PostWait.Duration <= 0 {
		errs = append(errs, errors.New("post_wait must be positive"))
	}
	return errors.Join(errs...)
}

// For is repo's policy: its table's keys over the global ones.
func (c Config) For(repo review.RepoID) review.Policy {
	p := review.Policy{GateSeverity: review.Severity(c.GateSeverity), AckBelow: c.AckBelow,
		PostReviews: c.PostReviews, PostWait: c.PostWait.Duration}
	r := c.Repos[repo.String()]
	if r.GateSeverity != nil {
		p.GateSeverity = review.Severity(*r.GateSeverity)
	}
	if r.AckBelow != nil {
		p.AckBelow = *r.AckBelow
	}
	if r.PostReviews != nil {
		p.PostReviews = *r.PostReviews
	}
	if r.PostWait != nil {
		p.PostWait = r.PostWait.Duration
	}
	return p
}

// Describe renders repo's policy as TOML lines, each marked with whether the repo's table or the global key set it.
func (c Config) Describe(repo review.RepoID) string {
	p, r := c.For(repo), c.Repos[repo.String()]
	from := func(set bool) string {
		if set {
			return "repo"
		}
		return "global"
	}
	return fmt.Sprintf("gate_severity = %q  # %s\nack_below = %t  # %s\npost_reviews = %t  # %s\npost_wait = %q  # %s\n",
		p.GateSeverity, from(r.GateSeverity != nil), p.AckBelow, from(r.AckBelow != nil),
		p.PostReviews, from(r.PostReviews != nil), p.PostWait.String(), from(r.PostWait != nil))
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
