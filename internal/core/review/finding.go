package review

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
)

//go:embed schema.json
var Schema []byte

type Severity string

const (
	Nit     Severity = "nit"
	Minor   Severity = "minor"
	Major   Severity = "major"
	Blocker Severity = "blocker"
)

var rank = map[Severity]int{Nit: 0, Minor: 1, Major: 2, Blocker: 3}

func ParseSeverity(s string) (Severity, error) {
	if _, ok := rank[Severity(s)]; !ok {
		return "", fmt.Errorf("unknown severity %q", s)
	}
	return Severity(s), nil
}

func (s Severity) AtLeast(o Severity) bool { return rank[s] >= rank[o] }

type Finding struct {
	Path     string   `json:"path"`
	Line     int      `json:"line"`
	Severity Severity `json:"severity"`
	Body     string   `json:"body"`
	Evidence string   `json:"evidence"`
}

// Observation is a point worth watching that needs no code change; it never gates.
type Observation struct {
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Body     string `json:"body"`
	Evidence string `json:"evidence"`
}

type Result struct {
	Verdict      string        `json:"verdict"`
	Findings     []Finding     `json:"findings"`
	Observations []Observation `json:"observations"`
}

// ParseResult decodes reviewer output and rejects anything outside the schema.
func ParseResult(raw []byte) (Result, error) {
	var r Result
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return r, fmt.Errorf("reviewer output is not valid json: %w", err)
	}

	var check struct {
		Findings json.RawMessage `json:"findings"`
	}
	if err := json.Unmarshal(raw, &check); err != nil {
		return r, fmt.Errorf("reviewer output is not valid json: %w", err)
	}
	if len(check.Findings) == 0 || string(check.Findings) == "null" {
		return r, errors.New("findings is missing or null")
	}

	var errs []error
	if r.Verdict == "" {
		errs = append(errs, errors.New("verdict is empty"))
	}
	for i, f := range r.Findings {
		if _, err := ParseSeverity(string(f.Severity)); err != nil {
			errs = append(errs, fmt.Errorf("finding %d: severity: %w", i, err))
		}
		if f.Path == "" {
			errs = append(errs, fmt.Errorf("finding %d: path is empty", i))
		}
		if f.Line < 1 {
			errs = append(errs, fmt.Errorf("finding %d: line must be >= 1", i))
		}
	}
	for i, o := range r.Observations {
		if o.Path == "" {
			errs = append(errs, fmt.Errorf("observation %d: path is empty", i))
		}
		if o.Line < 1 {
			errs = append(errs, fmt.Errorf("observation %d: line must be >= 1", i))
		}
	}
	return r, errors.Join(errs...)
}

func (r Result) AtOrAbove(min Severity) []Finding {
	var out []Finding
	for _, f := range r.Findings {
		if f.Severity.AtLeast(min) {
			out = append(out, f)
		}
	}
	return out
}

// Postable reports whether r has anything to post: a finding or an observation.
func (r Result) Postable() bool { return len(r.Findings)+len(r.Observations) > 0 }
