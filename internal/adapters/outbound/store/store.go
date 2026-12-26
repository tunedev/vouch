// Package store keeps vouch state on the filesystem under the vouch home.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/tunedev/vouch/internal/core/review"
)

type Store struct{ Home string }

type RepoState struct {
	Checkout      string `toml:"checkout"`
	DefaultBranch string `toml:"default_branch"`
	IndexPath     string `toml:"index_path"`
	IndexedCommit string `toml:"indexed_commit"`
	Mode          string `toml:"mode,omitempty"`
}

func (s Store) RepoDir(r review.RepoID) string    { return filepath.Join(s.Home, "repos", r.Path()) }
func (s Store) RulesPath(r review.RepoID) string  { return filepath.Join(s.RepoDir(r), "rules.md") }
func (s Store) MirrorDir(r review.RepoID) string  { return filepath.Join(s.RepoDir(r), "mirror") }
func (s Store) reviewsDir(r review.RepoID) string { return filepath.Join(s.RepoDir(r), "reviews") }

// ObservationsPath is the repo's running list of reviewer observations.
func (s Store) ObservationsPath(r review.RepoID) string {
	return filepath.Join(s.RepoDir(r), "observations.md")
}

func (s Store) Rules(r review.RepoID) (string, error) {
	b, err := os.ReadFile(s.RulesPath(r))
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w for %s: create %s", review.ErrNoRules, r, s.RulesPath(r))
	}
	return string(b), err
}

func (s Store) Save(rv review.Review) (string, error) {
	dir, err := s.newDir(rv.Meta)
	if err != nil {
		return "", err
	}
	result, _ := json.MarshalIndent(rv.Result, "", "  ")
	if err := writeAll(dir, map[string][]byte{
		"review.json": result,
		"review.md":   []byte(rv.Markdown),
		"prompt.md":   []byte(rv.Prompt),
		"meta.json":   mustJSON(rv.Meta),
	}); err != nil {
		return dir, err
	}
	return dir, s.appendObservations(rv)
}

// appendObservations adds rv's observations, if any, to the repo's running list.
func (s Store) appendObservations(rv review.Review) error {
	if len(rv.Result.Observations) == 0 {
		return nil
	}
	f, err := os.OpenFile(s.ObservationsPath(rv.Meta.Repo), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n## %s %s %.8s\n", rv.Meta.ID, rv.Meta.Slug, rv.Meta.HeadSHA)
	for _, o := range rv.Result.Observations {
		fmt.Fprintf(&b, "\n- `%s:%d`: %s\n  *Evidence:* %s\n", o.Path, o.Line, o.Body, o.Evidence)
	}
	_, err = f.WriteString(b.String())
	return errors.Join(err, f.Close())
}

func (s Store) SaveInvalid(m review.Meta, prompt string, raw []byte) (string, error) {
	dir, err := s.newDir(m)
	if err != nil {
		return "", err
	}
	return dir, writeAll(dir, map[string][]byte{
		"prompt.md": []byte(prompt), "meta.json": mustJSON(m), "raw-output.txt": raw,
	})
}

func (s Store) newDir(m review.Meta) (string, error) {
	dir := filepath.Join(s.reviewsDir(m.Repo), m.ID)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", err
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", fmt.Errorf("review %s: %w", m.ID, err)
	}
	return dir, nil
}

func writeAll(dir string, files map[string][]byte) error {
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func mustJSON(v any) []byte {
	b, _ := json.MarshalIndent(v, "", "  ")
	return b
}

// Load reads review id, refusing an id that is not a review id.
func (s Store) Load(id string) (review.Review, error) {
	if !review.ValidID(id) {
		return review.Review{}, fmt.Errorf("%q is not a review id", id)
	}
	matches, _ := filepath.Glob(filepath.Join(s.Home, "repos", "*", "*", "*", "reviews", id))
	if len(matches) != 1 {
		return review.Review{}, fmt.Errorf("review %s not found", id)
	}
	return loadDir(matches[0])
}

func loadDir(dir string) (review.Review, error) {
	var rv review.Review
	if err := readJSON(filepath.Join(dir, "meta.json"), &rv.Meta); err != nil {
		return rv, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "review.json"))
	if err != nil {
		return rv, fmt.Errorf("review %s has no valid result: %w", rv.Meta.ID, err)
	}
	if err := json.Unmarshal(raw, &rv.Result); err != nil {
		return rv, err
	}
	md, _ := os.ReadFile(filepath.Join(dir, "review.md"))
	prompt, _ := os.ReadFile(filepath.Join(dir, "prompt.md"))
	rv.Markdown, rv.Prompt = string(md), string(prompt)
	var a ack
	if readJSON(filepath.Join(dir, "ack.json"), &a) == nil {
		rv.AckedAt = a.AckedAt
	}
	return rv, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// all returns every valid review for repo, newest first. Invalid-output runs are skipped.
func (s Store) all(r review.RepoID) ([]review.Review, error) {
	entries, err := os.ReadDir(s.reviewsDir(r))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []review.Review
	for _, e := range entries {
		rv, err := loadDir(filepath.Join(s.reviewsDir(r), e.Name()))
		if err == nil {
			out = append(out, rv)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Meta.StartedAt.After(out[j].Meta.StartedAt) })
	return out, nil
}

// ForKey returns the newest valid review of the code identified by key.
func (s Store) ForKey(r review.RepoID, key string) (review.Review, bool, error) {
	all, err := s.all(r)
	for _, rv := range all {
		if rv.Meta.Key == key {
			return rv, true, nil
		}
	}
	return review.Review{}, false, err
}

// Current returns the newest review of the code identified by key that was written under the repo's
// current rules.md.
func (s Store) Current(r review.RepoID, key string) (review.Review, bool, error) {
	rv, ok, err := s.ForKey(r, key)
	if err != nil || !ok {
		return rv, ok, err
	}
	rules, err := s.Rules(r)
	if err != nil || rv.Meta.RulesHash != review.RulesHash(rules) {
		return review.Review{}, false, err
	}
	return rv, true, nil
}

func (s Store) Previous(r review.RepoID, slug, excludeHead string) (review.Review, bool, error) {
	all, err := s.all(r)
	for _, rv := range all {
		if rv.Meta.Slug == slug && rv.Meta.HeadSHA != excludeHead {
			return rv, true, nil
		}
	}
	return review.Review{}, false, err
}

func (s Store) List(r review.RepoID) ([]review.Meta, error) {
	all, err := s.all(r)
	metas := make([]review.Meta, len(all))
	for i, rv := range all {
		metas[i] = rv.Meta
	}
	return metas, err
}

// Repos lists the repos with a directory under the home's repos/.
func (s Store) Repos() ([]review.RepoID, error) {
	dirs, err := filepath.Glob(filepath.Join(s.Home, "repos", "*", "*", "*"))
	repos := make([]review.RepoID, 0, len(dirs))
	for _, d := range dirs {
		parts := strings.Split(filepath.ToSlash(d), "/")
		n := len(parts)
		repos = append(repos, review.RepoID{Host: parts[n-3], Owner: parts[n-2], Name: parts[n-1]})
	}
	return repos, err
}

func (s Store) SetPostedURL(id, url string) error {
	rv, err := s.Load(id)
	if err != nil {
		return err
	}
	rv.Meta.PostedURL = url
	return os.WriteFile(filepath.Join(s.reviewsDir(rv.Meta.Repo), id, "meta.json"), mustJSON(rv.Meta), 0o644)
}

// Ack records that a person has seen review id's findings.
func (s Store) Ack(id string, at time.Time) error {
	rv, err := s.Load(id)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.reviewsDir(rv.Meta.Repo), id, "ack.json"), mustJSON(ack{AckedAt: at}), 0o644)
}

type ack struct {
	AckedAt time.Time `json:"acked_at"`
}

func (s Store) ReadState(r review.RepoID) (RepoState, error) {
	var st RepoState
	_, err := toml.DecodeFile(filepath.Join(s.RepoDir(r), "repo.toml"), &st)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	return st, err
}

func (s Store) WriteState(r review.RepoID, st RepoState) error {
	if err := os.MkdirAll(s.RepoDir(r), 0o755); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(s.RepoDir(r), "repo.toml"))
	if err != nil {
		return err
	}
	defer f.Close()
	return toml.NewEncoder(f).Encode(st)
}

// Mode is the repo's ack policy; a repo with no state, or no mode, is Standard.
// State that exists but cannot be read is Signed.
func (s Store) Mode(r review.RepoID) review.Mode {
	st, err := s.ReadState(r)
	if err != nil {
		return review.Signed
	}
	return review.ParseMode(st.Mode)
}

func (s Store) SetMode(r review.RepoID, m review.Mode) error {
	st, err := s.ReadState(r)
	if err != nil {
		return err
	}
	st.Mode = string(m)
	return s.WriteState(r, st)
}

// WriteIndex records the commit the GitNexus index was built from, keeping the rest of the state.
func (s Store) WriteIndex(r review.RepoID, checkout, defaultBranch, indexPath, commit string) error {
	st, err := s.ReadState(r)
	if err != nil {
		return err
	}
	st.Checkout, st.DefaultBranch, st.IndexPath, st.IndexedCommit = checkout, defaultBranch, indexPath, commit
	return s.WriteState(r, st)
}

func (s Store) DraftPath(r review.RepoID) string { return s.RulesPath(r) + ".draft" }

// Draft returns the pending rules draft, if there is one.
func (s Store) Draft(r review.RepoID) (string, bool, error) {
	b, err := os.ReadFile(s.DraftPath(r))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	return string(b), err == nil, err
}

func (s Store) WriteDraft(r review.RepoID, md string) (string, error) {
	if err := os.MkdirAll(s.RepoDir(r), 0o755); err != nil {
		return "", err
	}
	return s.DraftPath(r), os.WriteFile(s.DraftPath(r), []byte(md), 0o644)
}

// WriteRulesRaw keeps reviewer output that failed the rules schema, for inspection.
func (s Store) WriteRulesRaw(r review.RepoID, raw []byte) (string, error) {
	path := filepath.Join(s.RepoDir(r), "rules.raw.txt")
	if err := os.MkdirAll(s.RepoDir(r), 0o755); err != nil {
		return path, err
	}
	return path, os.WriteFile(path, raw, 0o644)
}

// AcceptDraft makes the pending draft the repo's rules.
func (s Store) AcceptDraft(r review.RepoID) error {
	err := os.Rename(s.DraftPath(r), s.RulesPath(r))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no pending draft for %s: run vouch init or vouch rules amend", r)
	}
	return err
}
