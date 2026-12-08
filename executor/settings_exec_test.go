package main

import (
	"testing"
	"time"
)

// A settings tool run under dbus-run-session can leave a bus-activated
// daemon (gvfsd-fuse on Arch) alive after the tool exits, holding the
// inherited stdout pipe open. Reading that pipe to EOF deadlocked the whole
// apply on odin 2026-12-07, generation lock held, every later apply queued
// behind it. The command's output therefore travels through a file: Run()
// only needs the direct child, a lingering grandchild is harmless.
func TestRunUserSettingsSurvivesLingeringPipeHolder(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		done <- runUserSettings([]userSetting{{
			Writer:   "dconf",
			Dbus:     true,
			Tolerant: true,
			Argv:     []string{"sh", "-c", "(sleep 10 &); echo hi"},
		}})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runUserSettings: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runUserSettings hung on a child that leaves a process holding its output pipe")
	}
}

// A hung apply must not silently queue every later apply behind an exclusive
// flock: the second run fails with a clear error instead.
func TestGenerationLockFailsInsteadOfQueuing(t *testing.T) {
	genRoot := t.TempDir()
	unlock, err := generationLock(genRoot)
	if err != nil {
		t.Fatalf("first generationLock: %v", err)
	}
	defer unlock()

	done := make(chan error, 1)
	go func() {
		_, err := generationLock(genRoot)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("second generationLock succeeded while the first still held it")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("generationLock queued behind the holder instead of failing")
	}
}
