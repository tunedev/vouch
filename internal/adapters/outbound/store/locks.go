package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Lock is a background review in progress: the process holding it and when it started.
type Lock struct {
	PID     int
	Started time.Time
}

func (s Store) lockPath(key string) string   { return filepath.Join(s.Home, "running", key+".lock") }
func (s Store) failedPath(key string) string { return filepath.Join(s.Home, "failed", key) }

// LogPath is where a detached review of key writes its raw output.
func (s Store) LogPath(key string) string { return filepath.Join(s.Home, "logs", key+".log") }

// Lock claims key for pid. It fails while a live process holds the key; a lock held by a dead PID is replaced.
func (s Store) Lock(key string, pid int, at time.Time) (bool, error) {
	if _, ok := s.Running(key); ok {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(s.lockPath(key)), 0o755); err != nil {
		return false, err
	}
	if err := os.Remove(s.lockPath(key)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	f, err := os.OpenFile(s.lockPath(key), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%d %s\n", pid, at.Format(time.RFC3339))
	return err == nil, err
}

// SetLockPID records pid as the holder of key.
func (s Store) SetLockPID(key string, pid int, at time.Time) error {
	return os.WriteFile(s.lockPath(key), fmt.Appendf(nil, "%d %s\n", pid, at.Format(time.RFC3339)), 0o644)
}

// Running reports the lock on key when its holder is alive.
func (s Store) Running(key string) (Lock, bool) {
	b, err := os.ReadFile(s.lockPath(key))
	if err != nil {
		return Lock{}, false
	}
	var l Lock
	var at string
	if _, err := fmt.Sscanf(string(b), "%d %s", &l.PID, &at); err != nil {
		return Lock{}, false
	}
	l.Started, _ = time.Parse(time.RFC3339, at)
	err = syscall.Kill(l.PID, 0)
	return l, err == nil || errors.Is(err, syscall.EPERM)
}

func (s Store) Unlock(key string) error { return removeIfExists(s.lockPath(key)) }

// MarkFailed records that the detached review of key failed, and where its output is.
func (s Store) MarkFailed(key, log string) error {
	if err := os.MkdirAll(filepath.Dir(s.failedPath(key)), 0o755); err != nil {
		return err
	}
	return os.WriteFile(s.failedPath(key), []byte(log+"\n"), 0o644)
}

// Failed returns the log path of a failed detached review of key.
func (s Store) Failed(key string) (string, bool) {
	b, err := os.ReadFile(s.failedPath(key))
	return strings.TrimSpace(string(b)), err == nil
}

func (s Store) ClearFailed(key string) error { return removeIfExists(s.failedPath(key)) }

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
