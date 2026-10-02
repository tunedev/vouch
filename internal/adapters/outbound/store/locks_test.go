package store

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLockIsExclusiveWhileHeld(t *testing.T) {
	s := Store{Home: t.TempDir()}
	now := time.Now().Truncate(time.Second)
	f, ok, err := s.Lock("k", now)
	if !ok || err != nil {
		t.Fatalf("first lock: %v %v", ok, err)
	}
	if _, ok, _ := s.Lock("k", now); ok {
		t.Fatal("second lock must fail while the first is held")
	}
	if err := s.SetLockPID(f, os.Getpid(), now); err != nil {
		t.Fatal(err)
	}
	l, ok := s.Running("k")
	if !ok || l.PID != os.Getpid() || !l.Started.Equal(now) {
		t.Fatalf("Running: %+v %v", l, ok)
	}
	f.Close()
	if _, ok := s.Running("k"); ok {
		t.Fatal("closed lock still running")
	}
	g, ok, err := s.Lock("k", now)
	if !ok || err != nil {
		t.Fatalf("lock after release: %v %v", ok, err)
	}
	g.Close()
}

func TestLockFileWithoutHolderIsNotRunning(t *testing.T) {
	s := Store{Home: t.TempDir()}
	os.MkdirAll(filepath.Join(s.Home, "running"), 0o755)
	os.WriteFile(s.lockPath("k"), []byte("999999 2020-01-01T00:00:00Z\n"), 0o644)
	if _, ok := s.Running("k"); ok {
		t.Fatal("a lock file nobody holds must not count as running")
	}
	f, ok, err := s.Lock("k", time.Now())
	if !ok || err != nil {
		t.Fatalf("stale file must be lockable: %v %v", ok, err)
	}
	f.Close()
}

func TestConcurrentLockHasOneWinner(t *testing.T) {
	s := Store{Home: t.TempDir()}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if f, ok, _ := s.Lock("k", time.Now()); ok {
				wins.Add(1)
				defer f.Close()
				time.Sleep(200 * time.Millisecond)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("winners: %d", wins.Load())
	}
}

func TestFailedMarker(t *testing.T) {
	s := Store{Home: t.TempDir()}
	if _, ok := s.Failed("k"); ok {
		t.Fatal("no marker yet")
	}
	s.MarkFailed("k", "/logs/k.log")
	if log, ok := s.Failed("k"); !ok || log != "/logs/k.log" {
		t.Fatalf("Failed: %q %v", log, ok)
	}
	s.ClearFailed("k")
	if _, ok := s.Failed("k"); ok {
		t.Fatal("cleared marker still present")
	}
}
