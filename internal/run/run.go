// Package run executes external commands with a deadline.
package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

var ErrTimeout = errors.New("timed out")

// Cmd runs name in dir, with Env, and returns stdout. Errors carry the command line and stderr.
// The command runs in its own process group, and the deadline or a cancelled ctx kills the whole group.
// After that it waits at most 5s more for the output pipes to close.
// Every run is logged: DEBUG on success, WARN with stderr and stdout excerpts on failure. A failure's
// error also carries the stdout excerpt, since some tools print their reason there.
func Cmd(ctx context.Context, timeout time.Duration, dir string, stdin io.Reader, name string, args ...string) ([]byte, error) {
	return CmdEnv(ctx, timeout, dir, nil, stdin, name, args...)
}

// CmdEnv is Cmd with extra appended to the environment, where it overrides a variable of the same name.
func CmdEnv(ctx context.Context, timeout time.Duration, dir string, extra []string, stdin io.Reader, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.Dir, c.Env = dir, append(Env(), extra...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	c.WaitDelay = 5 * time.Second
	c.Stdin = stdin
	var stderr bytes.Buffer
	c.Stderr = &stderr
	var stdout bytes.Buffer
	c.Stdout = &stdout
	start := time.Now()
	err := c.Start()
	if err == nil {
		groups.Store(c.Process.Pid, struct{}{})
		err = c.Wait()
		groups.Delete(c.Process.Pid)
	}
	out := stdout.Bytes()
	exit := -1
	if c.ProcessState != nil {
		exit = c.ProcessState.ExitCode()
	}
	attrs := []any{"argv", append([]string{name}, args...), "dir", dir, "duration_ms", time.Since(start).Milliseconds(), "exit", exit}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		slog.WarnContext(ctx, "exec timed out", append(attrs, "stderr", tail(stderr.String()))...)
		return out, fmt.Errorf("%s %s: %w after %s", name, strings.Join(args, " "), ErrTimeout, timeout)
	}
	if err != nil {
		slog.WarnContext(ctx, "exec failed", append(attrs, "stderr", tail(stderr.String()), "stdout", tail(string(out)))...)
		err = fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		if s := tail(string(out)); s != "" {
			err = fmt.Errorf("%w\nstdout: %s", err, s)
		}
		return out, err
	}
	slog.DebugContext(ctx, "exec", attrs...)
	return out, nil
}

// groups holds the process group of every command still running.
var groups sync.Map

// KillOnSignal makes SIGINT, SIGTERM and SIGHUP kill every running command's process group, then this
// process: commands run in their own groups, so a terminal's Ctrl-C no longer reaches them directly.
func KillOnSignal() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		sig := <-ch
		groups.Range(func(pgid, _ any) bool {
			syscall.Kill(-pgid.(int), syscall.SIGKILL)
			return true
		})
		signal.Reset()
		syscall.Kill(os.Getpid(), sig.(syscall.Signal))
	}()
}

// repoLocal is what `git rev-parse --local-env-vars` prints: the variables that pin git to one repository.
var repoLocal = []string{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT",
	"GIT_OBJECT_DIRECTORY", "GIT_DIR", "GIT_WORK_TREE", "GIT_IMPLICIT_WORK_TREE", "GIT_GRAFT_FILE",
	"GIT_INDEX_FILE", "GIT_NO_REPLACE_OBJECTS", "GIT_REPLACE_REF_BASE", "GIT_PREFIX", "GIT_SHALLOW_FILE",
	"GIT_COMMON_DIR",
}

// Env is this process's environment without git's repo-local variables, so a child acts on the
// directory it runs in even when vouch runs from inside a git hook.
func Env() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(repoLocal, name)
	})
}

// tail keeps the first and last 2 KB of s: tools print their reason first and their stack last.
func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 4096 {
		return s[:2048] + "\n...\n" + s[len(s)-2048:]
	}
	return s
}
