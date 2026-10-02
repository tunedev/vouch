package internal

import (
	"os/exec"
	"strings"
	"testing"
)

// TestCoreImportsNoDriver fails when anything under internal/core depends on an adapter or os/exec.
func TestCoreImportsNoDriver(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "github.com/tunedev/vouch/internal/core/...").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, dep := range strings.Fields(string(out)) {
		if strings.Contains(dep, "/internal/adapters/") || dep == "os/exec" {
			t.Errorf("core depends on %s", dep)
		}
	}
}

// TestCoreReachesNoOSThroughOurPackages fails when a vouch package that internal/core depends on imports os.
func TestCoreReachesNoOSThroughOurPackages(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", `{{if not .Standard}}{{.ImportPath}} {{join .Imports " "}}{{end}}`,
		"github.com/tunedev/vouch/internal/core/...").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		for _, imp := range fields[1:] {
			if imp == "os" || imp == "os/exec" {
				t.Errorf("%s imports %s", fields[0], imp)
			}
		}
	}
}
