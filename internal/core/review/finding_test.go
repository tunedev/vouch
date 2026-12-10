package review

import (
	"strings"
	"testing"
)

func TestParseResultValidates(t *testing.T) {
	ok := `{"verdict":"ship","findings":[{"path":"a.go","line":3,"severity":"major","body":"b","evidence":"e"}],` +
		`"observations":[{"path":"b.go","line":2,"body":"watch the retry","evidence":"e"}]}`
	r, err := ParseResult([]byte(ok))
	if err != nil || len(r.Findings) != 1 || len(r.Observations) != 1 || r.Observations[0].Body != "watch the retry" {
		t.Fatalf("got %v %v", r, err)
	}
	emptyOk := `{"verdict":"ship","findings":[]}`
	r, err = ParseResult([]byte(emptyOk))
	if err != nil || len(r.Findings) != 0 {
		t.Fatalf("empty findings should be valid: got %v %v", r, err)
	}
	bad := map[string]string{
		"severity":            `{"verdict":"x","findings":[{"path":"a.go","line":3,"severity":"huge","body":"b","evidence":"e"}]}`,
		"line":                `{"verdict":"x","findings":[{"path":"a.go","line":0,"severity":"nit","body":"b","evidence":"e"}]}`,
		"path":                `{"verdict":"x","findings":[{"path":"","line":1,"severity":"nit","body":"b","evidence":"e"}]}`,
		"verdict":             `{"verdict":"","findings":[]}`,
		"findings":            `{"verdict":"x"}`,
		"json":                `not json`,
		"observation 0: line": `{"verdict":"x","findings":[],"observations":[{"path":"a.go","line":0,"body":"b","evidence":"e"}]}`,
		"observation 0: path": `{"verdict":"x","findings":[],"observations":[{"path":"","line":1,"body":"b","evidence":"e"}]}`,
	}
	for want, raw := range bad {
		if _, err := ParseResult([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want error mentioning %q, got %v", raw, want, err)
		}
	}
	nullFindingsRaw := `{"verdict":"x","findings":null}`
	if _, err := ParseResult([]byte(nullFindingsRaw)); err == nil || !strings.Contains(err.Error(), "findings") {
		t.Errorf("null findings should fail: got error %v", err)
	}
}

func TestAtOrAbove(t *testing.T) {
	r := Result{Findings: []Finding{{Severity: Nit}, {Severity: Blocker}, {Severity: Major}}}
	if n := len(r.AtOrAbove(Major)); n != 2 {
		t.Fatalf("want 2, got %d", n)
	}
}

func TestSlug(t *testing.T) {
	cases := map[string]Target{
		"pr893":                 {Kind: KindPR, PR: 893},
		"branch-feat-x":         {Kind: KindBranch, Label: "feat/x"},
		"local-feat-x":          {Kind: KindLocal, Label: "feat/x"},
		"range-abc1234-def5678": {Kind: KindRange, BaseSHA: "abc1234ffff", HeadSHA: "def5678ffff"},
	}
	for want, tg := range cases {
		if got := tg.Slug(); got != want {
			t.Errorf("want %s got %s", want, got)
		}
	}
}
