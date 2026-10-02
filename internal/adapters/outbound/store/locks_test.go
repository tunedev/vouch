package store

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestLockIsExclusiveWhileHolderLives(t *testing.T) {
	s := Store{Home: t.TempDir()}
	now := time.Now().Truncate(time.Second)
	if ok, err := s.Lock("k", os.Getpid(), now); !ok || err != nil {
		t.Fatalf("first lock: %v %v", ok, err)
	}
	if ok, _ := s.Lock("k", os.Getpid(), now); ok {
		t.Fatal("second lock must fail while the holder lives")
	}
	l, ok := s.Running("k")
	if !ok || l.PID != os.Getpid() || !l.Started.Equal(now) {
		t.Fatalf("Running: %+v %v", l, ok)
	}
	s.Unlock("k")
	if _, ok := s.Running("k"); ok {
		t.Fatal("unlocked key still running")
	}
}

func TestLockHeldByDeadPIDIsReplaced(t *testing.T) {
	s := Store{Home: t.TempDir()}
	dead := exec.Command("true")
	dead.Run()
	s.Lock("k", dead.Process.Pid, time.Now())
	if _, ok := s.Running("k"); ok {
		t.Fatal("a dead PID must not count as running")
	}
	if ok, err := s.Lock("k", os.Getpid(), time.Now()); !ok || err != nil {
		t.Fatalf("stale lock must be replaced: %v %v", ok, err)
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
