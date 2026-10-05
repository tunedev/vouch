package review

import "testing"

func TestParseRulesDraft(t *testing.T) {
	d, err := ParseRulesDraft([]byte(`{"markdown":"# Rules\n- one (source: a.go:1)\n","summary":"read a.go"}`))
	if err != nil || d.Summary != "read a.go" || d.Markdown == "" {
		t.Fatalf("valid draft: %+v %v", d, err)
	}
	for name, raw := range map[string]string{
		"empty markdown": `{"markdown":"  \n","summary":"s"}`,
		"missing field":  `{"markdown":"x"}`,
		"extra field":    `{"markdown":"x","summary":"s","rules":[]}`,
		"not json":       `rules: x`,
	} {
		if _, err := ParseRulesDraft([]byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
