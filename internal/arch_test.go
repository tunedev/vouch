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
