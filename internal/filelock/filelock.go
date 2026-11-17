// Package filelock is a tiny reusable cross-process exclusive lock, built
// on flock(2). internal/events uses it to coordinate the shared events
// file (`<events file>.lock`) between Omnimo, Kronos and Natlas v2 — this
// package is deliberately dependency-free so the same file can be copied
// as-is into Kronos and Natlas (see ARCHITECTURE.md's "Shared events file"
// section).
package filelock

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// pollInterval is how often a blocked Lock retries the non-blocking flock
// call while waiting for timeout.
const pollInterval = 100 * time.Millisecond

// ErrTimeout means another holder kept the lock for the whole timeout.
var ErrTimeout = errors.New("filelock: timed out waiting for lock")

// Lock takes an exclusive flock on path (creating it if missing) and
// returns a function that releases it. It retries non-blocking up to
// timeout; if the lock still can't be acquired by then, it returns an
// error and the file is left for the holder.
//
// Safe across processes (the normal case — Omnimo/Kronos/Natlas are
// separate processes) and across goroutines/separate os.File handles in
// the same process (each Lock call opens its own file descriptor, and
// Linux flock() locks are associated with the open file description, not
// the process — so a second Lock in the same process on the same path
// contends exactly like a second process would).
func Lock(path string, timeout time.Duration) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("filelock: opening %s: %w", path, err)
	}

	deadline := time.Now().Add(timeout)
	for {
		if flockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); flockErr == nil {
			break
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("%w on %s", ErrTimeout, path)
		}
		time.Sleep(pollInterval)
	}

	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
