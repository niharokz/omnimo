package filelock

import (
	"path/filepath"
	"testing"
	"time"
)

func TestLockTimesOutWhileHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")

	unlock1, err := Lock(path, time.Second)
	if err != nil {
		t.Fatalf("first Lock: %v", err)
	}
	defer unlock1()

	start := time.Now()
	_, err = Lock(path, 200*time.Millisecond)
	if err == nil {
		t.Fatal("expected second Lock to time out while the first is held")
	}
	if elapsed := time.Since(start); elapsed < 150*time.Millisecond {
		t.Errorf("Lock returned too quickly (%v) — doesn't look like it actually retried", elapsed)
	}
}

func TestLockSucceedsAfterRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")

	unlock1, err := Lock(path, time.Second)
	if err != nil {
		t.Fatalf("first Lock: %v", err)
	}
	unlock1()

	unlock2, err := Lock(path, time.Second)
	if err != nil {
		t.Fatalf("second Lock after release: %v", err)
	}
	unlock2()
}
