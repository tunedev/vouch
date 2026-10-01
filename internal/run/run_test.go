package run

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The bound is the 1s timeout, the 5s wait delay and a 2s margin.
func TestTimeoutBoundsWaitWhenAChildHoldsStdout(t *testing.T) {
	start := time.Now()
	_, err := Cmd(context.Background(), time.Second, "", nil, "sh", "-c", "sleep 30 & sleep 30")
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("want ErrTimeout, got %v", err)
	}
	if d := time.Since(start); d > 8*time.Second {
		t.Fatalf("returned after %s", d)
	}
}
