package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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

// A tool that respawns itself (gitnexus analyze) must not leave its child running after the deadline.
func TestTimeoutKillsTheWholeProcessTree(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	Cmd(context.Background(), time.Second, "", nil, "sh", "-c", `sleep 30 & echo $! > "$1"; wait`, "sh", pidFile)
	waitGone(t, waitPid(t, pidFile))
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

func TestFailureLogKeepsStderrHeadAndTail(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(logx.NewHandler(&buf, slog.LevelDebug)))
	defer slog.SetDefault(prev)

	Cmd(context.Background(), time.Minute, "", nil, "sh", "-c",
		`echo "Analysis failed: the real reason" >&2; i=0; while [ $i -lt 400 ]; do echo "    at frame $i" >&2; i=$((i+1)); done; exit 1`)

	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
		t.Fatalf("want one JSON line: %v\n%s", err, buf.String())
	}
	s := rec["stderr"].(string)
	if !strings.Contains(s, "Analysis failed: the real reason") || !strings.Contains(s, "at frame 399") || len(s) > 4200 {
		t.Fatalf("stderr excerpt (%d bytes) must keep the first and last lines:\n%s", len(s), s)
	}
}

func TestFailureKeepsReasonPrintedOnStdout(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(logx.NewHandler(&buf, slog.LevelDebug)))
	defer slog.SetDefault(prev)

	_, err := Cmd(context.Background(), time.Minute, "", nil, "sh", "-c",
		`r=real; echo "warning: noise" >&2; echo "LadybugDB: the $r reason"; exit 1`)

	if err == nil || !strings.Contains(err.Error(), "LadybugDB: the real reason") {
		t.Fatalf("error must carry the stdout reason: %v", err)
	}
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
		t.Fatalf("want one JSON line: %v\n%s", err, buf.String())
	}
	if s, _ := rec["stdout"].(string); !strings.Contains(s, "LadybugDB: the real reason") {
		t.Fatalf("record must carry the stdout excerpt: %v", rec)
	}
}

// A signal that kills vouch must take the tools it started with it, though they run in their own groups.
func TestSignalKillsTheToolsStarted(t *testing.T) {
	if pidFile := os.Getenv("RUN_SIGNAL_HELPER"); pidFile != "" {
		KillOnSignal()
		Cmd(context.Background(), time.Minute, "", nil, "sh", "-c", `sleep 30 & echo $! > "$1"; wait`, "sh", pidFile)
		return
	}
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	helper := exec.Command(os.Args[0], "-test.run=^TestSignalKillsTheToolsStarted$")
	helper.Env = append(os.Environ(), "RUN_SIGNAL_HELPER="+pidFile)
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	pid := waitPid(t, pidFile)
	helper.Process.Signal(syscall.SIGINT)
	helper.Wait()
	waitGone(t, pid)
}

func waitPid(t *testing.T, pidFile string) int {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if raw, err := os.ReadFile(pidFile); err == nil && len(raw) > 0 {
			pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
			return pid
		}
	}
	t.Fatal("helper never started its child")
	return 0
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("child %d outlived its parent tool", pid)
		}
	}
}
