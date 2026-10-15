package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/tunedev/vouch/internal/core/review"
)

// repoKeys parses a value given on the command line into what the repo table stores.
var repoKeys = map[string]func(string) (any, error){
	"gate_severity": func(v string) (any, error) { return v, checkSeverity(v) },
	"ack_below":     func(v string) (any, error) { return strconv.ParseBool(v) },
	"post_reviews":  func(v string) (any, error) { return strconv.ParseBool(v) },
	"post_wait": func(v string) (any, error) {
		d, err := time.ParseDuration(v)
		if err == nil && d <= 0 {
			err = errors.New("post_wait must be positive")
		}
		return v, err
	},
}

// SetRepoKey sets key in repo's table of <home>/config.toml. The file is rewritten only when the result is valid;
// values survive the rewrite, comments and layout do not.
func SetRepoKey(home string, repo review.RepoID, key, value string) error {
	parseValue, ok := repoKeys[key]
	if !ok {
		return unknownRepoKey(key)
	}
	v, err := parseValue(value)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return editRepoTable(home, repo, func(t map[string]any) { t[key] = v })
}

// UnsetRepoKey removes key from repo's table, and the table once it is empty.
func UnsetRepoKey(home string, repo review.RepoID, key string) error {
	if _, ok := repoKeys[key]; !ok {
		return unknownRepoKey(key)
	}
	return editRepoTable(home, repo, func(t map[string]any) { delete(t, key) })
}

func unknownRepoKey(key string) error {
	return fmt.Errorf("unknown repo key %q: use gate_severity, ack_below, post_reviews or post_wait", key)
}

func editRepoTable(home string, repo review.RepoID, edit func(map[string]any)) error {
	path := filepath.Join(home, "config.toml")
	doc := map[string]any{}
	if _, err := toml.DecodeFile(path, &doc); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("config.toml: %w", err)
	}
	repos, _ := doc["repos"].(map[string]any)
	if repos == nil {
		repos = map[string]any{}
	}
	table, _ := repos[repo.String()].(map[string]any)
	if table == nil {
		table = map[string]any{}
	}
	edit(table)
	repos[repo.String()] = table
	if len(table) == 0 {
		delete(repos, repo.String())
	}
	doc["repos"] = repos
	if len(repos) == 0 {
		delete(doc, "repos")
	}
	var b bytes.Buffer
	if err := toml.NewEncoder(&b).Encode(doc); err != nil {
		return err
	}
	c, err := parse(home, b.String())
	if err == nil {
		err = c.Validate()
	}
	if err != nil {
		return err
	}
	return writeAtomic(path, b.Bytes())
}

func writeAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "config.toml.*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
