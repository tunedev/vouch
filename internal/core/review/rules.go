package review

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ErrNoRules means the repo has no rules.md.
var ErrNoRules = errors.New("no review rules")

//go:embed rules_schema.json
var RulesSchema []byte

// RulesDraft is a reviewer's proposed rules.md and its account of what it did.
type RulesDraft struct {
	Markdown string `json:"markdown"`
	Summary  string `json:"summary"`
}

// ParseRulesDraft decodes reviewer output and rejects anything outside the rules schema or an empty draft.
func ParseRulesDraft(raw []byte) (RulesDraft, error) {
	var d RulesDraft
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return d, fmt.Errorf("rules draft is not valid json: %w", err)
	}
	var present map[string]json.RawMessage
	json.Unmarshal(raw, &present)
	for _, k := range []string{"markdown", "summary"} {
		if _, ok := present[k]; !ok {
			return d, fmt.Errorf("rules draft has no %s", k)
		}
	}
	if strings.TrimSpace(d.Markdown) == "" {
		return d, errors.New("rules draft is empty")
	}
	return d, nil
}

// RulesHash identifies the rules.md a review was written under.
func RulesHash(rules string) string {
	sum := sha256.Sum256([]byte(rules))
	return hex.EncodeToString(sum[:])
}
