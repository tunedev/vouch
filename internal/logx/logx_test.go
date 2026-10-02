package logx

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

func decode(t *testing.T, line string) map[string]any {
	t.Helper()
	var rec map[string]any
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		t.Fatalf("not a JSON line: %v\n%s", err, line)
	}
	return rec
}

func TestContextAttrsReachEveryRecord(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(NewHandler(&buf, slog.LevelInfo))
	ctx := With(With(context.Background(), "cmd", "review"), "key", "k1")
	log.InfoContext(ctx, "step done", "step", "index")
	log.DebugContext(ctx, "below level")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("want one line, got %d:\n%s", len(lines), buf.String())
	}
	rec := decode(t, lines[0])
	for k, v := range map[string]any{"msg": "step done", "cmd": "review", "key": "k1", "step": "index", "level": "INFO"} {
		if rec[k] != v {
			t.Errorf("%s = %v, want %v", k, rec[k], v)
		}
	}
}

func TestWithDoesNotLeakBetweenSiblings(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(NewHandler(&buf, slog.LevelInfo))
	base := With(With(context.Background(), "a", 1), "b", 2)
	x := With(base, "x", 1)
	y := With(base, "y", 1)
	log.InfoContext(x, "x")
	log.InfoContext(y, "y")
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if rec := decode(t, lines[0]); rec["y"] != nil {
		t.Errorf("x record carries y: %v", rec)
	}
	if rec := decode(t, lines[1]); rec["x"] != nil {
		t.Errorf("y record carries x: %v", rec)
	}
}

func TestWithReplacesACarriedKey(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(NewHandler(&buf, slog.LevelInfo))
	log.InfoContext(With(With(context.Background(), "key", "k1", "a", 1), "key", "k2"), "m")
	if rec := decode(t, buf.String()); rec["key"] != "k2" || rec["a"] != float64(1) || strings.Count(buf.String(), `"key"`) != 1 {
		t.Fatalf("record: %s", buf.String())
	}
}
