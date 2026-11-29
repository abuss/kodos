package main

import (
	"errors"
	"testing"
	"time"
)

func TestMountRetry(t *testing.T) {
	// Same backoff loop as mountRetry, injected with a fake mount: the
	// #29 flake is transient, so attempt 3 succeeding must return nil.
	calls := 0
	start := time.Now()
	err := retryAttempts(func() error {
		calls++
		if calls < 3 {
			return errors.New("move_mount() failed: No space left on device")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("transient failure must recover, got %v", err)
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
	if d := time.Since(start); d < 200*time.Millisecond {
		t.Fatalf("no backoff slept (%v)", d)
	}
	calls = 0
	if err := retryAttempts(func() error {
		calls++
		return errors.New("nope")
	}); err == nil || calls != 5 {
		t.Fatalf("persistent failure: err=%v calls=%d, want err + 5 attempts", err, calls)
	}
}
