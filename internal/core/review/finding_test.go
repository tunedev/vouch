package review

import (
	"strings"
	"testing"
)

func TestParseResultValidates(t *testing.T) {
	ok := `{"verdict":"ship","findings":[{"path":"a.go","line":3,"severity":"major","body":"b","evidence":"e"}]}`
	r, err := ParseResult([]byte(ok))
	if err != nil || len(*r.Findings) != 1 {
		t.Fatalf("got %v %v", r, err)
	}
	emptyOk := `{"verdict":"ship","findings":[]}`
	r, err = ParseResult([]byte(emptyOk))
	if err != nil || len(*r.Findings) != 0 {
		t.Fatalf("empty findings should be valid: got %v %v", r, err)
	}
	bad := map[string]string{
		"severity": `{"verdict":"x","findings":[{"path":"a.go","line":3,"severity":"huge","body":"b","evidence":"e"}]}`,
		"line":     `{"verdict":"x","findings":[{"path":"a.go","line":0,"severity":"nit","body":"b","evidence":"e"}]}`,
		"path":     `{"verdict":"x","findings":[{"path":"","line":1,"severity":"nit","body":"b","evidence":"e"}]}`,
		"verdict":  `{"verdict":"","findings":[]}`,
		"findings": `{"verdict":"x"}`,
		"json":     `not json`,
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
	findings := []Finding{{Severity: Nit}, {Severity: Blocker}, {Severity: Major}}
	r := Result{Findings: &findings}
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
