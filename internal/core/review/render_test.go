package review

import (
	"strings"
	"testing"
)

func TestRenderListsObservationsApartFromFindings(t *testing.T) {
	out := Render(Meta{}, Result{Verdict: "ok", Observations: []Observation{
		{Path: "a.go", Line: 5, Body: "watch the retry", Evidence: "read a.go"}}})
	for _, want := range []string{"No findings.", "### Observations", "a.go:5", "watch the retry", "read a.go"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(Render(Meta{}, Result{Verdict: "ok"}), "### Observations") {
		t.Error("a review without observations must not render the section")
	}
}
