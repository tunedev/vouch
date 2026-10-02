package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/tunedev/vouch/internal/logx"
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

func TestFailureLogsStderrTailWithContextAttrs(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(logx.NewHandler(&buf, slog.LevelDebug)))
	defer slog.SetDefault(prev)

	ctx := logx.With(context.Background(), "key", "k1")
	Cmd(ctx, time.Minute, "", nil, "sh", "-c", "echo boom >&2; exit 3")

	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
		t.Fatalf("want one JSON line: %v\n%s", err, buf.String())
	}
	if rec["level"] != "WARN" || rec["msg"] != "exec failed" || rec["exit"] != float64(3) || rec["key"] != "k1" ||
		!strings.Contains(rec["stderr"].(string), "boom") {
		t.Fatalf("record: %v", rec)
	}
}
