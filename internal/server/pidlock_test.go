package server

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/config"
)

func TestAcquire_CreatesAndReleases(t *testing.T) {
	dir := t.TempDir()

	lock, err := Acquire(dir)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if _, err := os.Stat(config.LockPath(dir)); err != nil {
		t.Fatalf("lock file missing after acquire: %v", err)
	}
	if _, err := os.Stat(config.PIDPath(dir)); err != nil {
		t.Fatalf("pid file missing after acquire: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
}

// A second Acquire of a held dir must fail. The OS lock conflicts across
// distinct open file descriptions even inside one process — flock(2) on
// unix, byte-range locks on Windows — so one process proves it.
func TestAcquire_SecondAcquireBlocked(t *testing.T) {
	dir := t.TempDir()

	lock, err := Acquire(dir)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	defer func() { _ = lock.Release() }()

	_, err = Acquire(dir)
	var locked *ErrLocked
	if !errors.As(err, &locked) {
		t.Fatalf("expected ErrLocked, got %v", err)
	}
	if locked.PID != os.Getpid() {
		t.Fatalf("expected holder PID %d, got %d", os.Getpid(), locked.PID)
	}
}

func TestAcquire_ReleaseAllowsReacquire(t *testing.T) {
	dir := t.TempDir()

	lock, err := Acquire(dir)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}

	again, err := Acquire(dir)
	if err != nil {
		t.Fatalf("reacquire after release: %v", err)
	}
	_ = again.Release()
}

// Release must never unlink: under an OS lock a removed file lets the
// next process create a fresh inode and lock THAT, so both would hold
// "the" lock.
func TestAcquire_ReleaseKeepsFiles(t *testing.T) {
	dir := t.TempDir()

	lock, err := Acquire(dir)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	for _, path := range []string{config.LockPath(dir), config.PIDPath(dir)} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s must survive release: %v", filepath.Base(path), err)
		}
	}
}

// The pid is advisory: losing it costs the holder's name in the error,
// never the refusal itself.
func TestAcquire_MissingPIDFileTolerated(t *testing.T) {
	dir := t.TempDir()

	lock, err := Acquire(dir)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer func() { _ = lock.Release() }()

	if err := os.Remove(config.PIDPath(dir)); err != nil {
		t.Fatal(err)
	}

	_, err = Acquire(dir)
	var locked *ErrLocked
	if !errors.As(err, &locked) {
		t.Fatalf("expected ErrLocked, got %v", err)
	}
	if locked.PID != 0 {
		t.Fatalf("expected PID 0 with no pid file, got %d", locked.PID)
	}
	if locked.Error() == "" {
		t.Fatal("ErrLocked.Error() must render without a pid")
	}
}

// A stale pid file — left by a crashed holder — must not block: the
// kernel released the lock when that process died.
func TestAcquire_StalePIDFileDoesNotBlock(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(config.PIDPath(dir), []byte("4194303"), 0o600); err != nil {
		t.Fatal(err)
	}

	lock, err := Acquire(dir)
	if err != nil {
		t.Fatalf("a stale pid file must not block acquisition: %v", err)
	}
	defer func() { _ = lock.Release() }()

	if got := readHolderPID(config.PIDPath(dir)); got != os.Getpid() {
		t.Fatalf("expected pid file rewritten to %d, got %d", os.Getpid(), got)
	}
}

func TestAcquire_ReadOnlyLockFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows O_CREATE refuses read-only files")
	}
	dir := t.TempDir()
	lockPath := config.LockPath(dir)
	require.NoError(t, os.WriteFile(lockPath, nil, 0o400))
	t.Cleanup(func() { _ = os.Chmod(lockPath, 0o600) })

	lock, err := Acquire(dir)
	require.NoError(t, err, "Acquire on 0400 server.lock must succeed")
	require.NoError(t, lock.Release())
}

// Acquire verifies the locked inode matches server.lock after TryLock, so a
// peer unlinking server.lock before Release cannot leave two live winners.
func TestAcquire_UnlinkedUnderHolderSerializes(t *testing.T) {
	if runtime.GOOS != "windows" {
		dir := t.TempDir()
		lockPath := config.LockPath(dir)
		unlinked := false
		prev := testOnTryLock
		testOnTryLock = func(attempt int) {
			if attempt == 0 && !unlinked {
				unlinked = true
				_ = os.Remove(lockPath)
			}
		}
		t.Cleanup(func() { testOnTryLock = prev })

		lock, err := Acquire(dir)
		require.NoError(t, err)
		defer func() { _ = lock.Release() }()
		assert.True(t, unlinked, "hook must fire on first TryLock")
		_, statErr := os.Stat(lockPath)
		assert.NoError(t, statErr, "Acquire must retry and recreate live server.lock after unlink")

		second, serr := Acquire(dir)
		if second != nil {
			_ = second.Release()
		}
		var locked *ErrLocked
		assert.ErrorAs(t, serr, &locked, "winner must hold the live server.lock inode and block another Acquire")
	}

	for range 5 {
		dir := t.TempDir()
		first, err := Acquire(dir)
		require.NoError(t, err)

		var ready sync.WaitGroup
		ready.Add(2)
		done := make(chan *Lock, 2)
		for range 2 {
			go func() {
				ready.Done()
				l, err := Acquire(dir)
				if err == nil {
					done <- l
					return
				}
				done <- nil
			}()
		}
		ready.Wait()
		time.Sleep(time.Millisecond)
		_ = os.Remove(config.LockPath(dir))
		_ = first.Release()

		var winners []*Lock
		for range 2 {
			if l := <-done; l != nil {
				winners = append(winners, l)
			}
		}
		for _, w := range winners {
			_ = w.Release()
		}
		assert.LessOrEqual(t, len(winners), 1, "expected at most 1 lock winner after unlink+release")
	}
}

func TestLockedFileMatchesPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not allow unlinking an open lock file")
	}
	dir := t.TempDir()
	lockPath := config.LockPath(dir)
	fl := flock.New(lockPath)
	ok, err := fl.TryLock()
	require.NoError(t, err)
	require.True(t, ok)
	defer func() { _ = fl.Unlock() }()

	assert.True(t, lockedFileMatchesPath(fl, lockPath))

	require.NoError(t, os.Remove(lockPath))
	assert.False(t, lockedFileMatchesPath(fl, lockPath), "unlinked lock path must not match open inode")

	require.NoError(t, os.WriteFile(lockPath, nil, 0o600))
	assert.False(t, lockedFileMatchesPath(fl, lockPath), "recreated file at lock path must not match old inode")
}
