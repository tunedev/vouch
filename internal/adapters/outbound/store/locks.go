package store

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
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

// Lock takes the exclusive flock on key's lock file and returns the held file; ok is false when
// another open file description already holds it. The lock lasts until every descriptor of the
// returned file is closed, so a child that inherits it keeps the key locked. Lock files are never deleted.
func (s Store) Lock(key string, at time.Time) (*os.File, bool, error) {
	if err := os.MkdirAll(filepath.Dir(s.lockPath(key)), 0o755); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(s.lockPath(key), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if err := s.SetLockPID(f, os.Getpid(), at); err != nil {
		f.Close()
		return nil, false, err
	}
	return f, true, nil
}

// SetLockPID records pid and start time as the holder, inside the held lock file f.
func (s Store) SetLockPID(f *os.File, pid int, at time.Time) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err := f.WriteAt(fmt.Appendf(nil, "%d %s\n", pid, at.Format(time.RFC3339)), 0)
	return err
}

// Running reports the holder recorded in key's lock file while the flock on it is held.
func (s Store) Running(key string) (Lock, bool) {
	f, err := os.Open(s.lockPath(key))
	if err != nil {
		return Lock{}, false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err == nil {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return Lock{}, false
	}
	var l Lock
	var at string
	b, _ := io.ReadAll(f)
	fmt.Sscanf(string(b), "%d %s", &l.PID, &at)
	l.Started, _ = time.Parse(time.RFC3339, at)
	return l, true
}

func (s Store) repoLockPath(r review.RepoID) string {
	return filepath.Join(s.Home, "running", r.Host+"__"+r.Alias()+".repo.lock")
}

// LockRepo blocks until it holds the exclusive flock on r's review lock, calling waiting first when another
// run holds it. The lock lasts until the returned file is closed.
func (s Store) LockRepo(r review.RepoID, waiting func()) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(s.repoLockPath(r)), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(s.repoLockPath(r), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		waiting()
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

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
