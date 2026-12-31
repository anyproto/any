//go:build !mobile

package server

import (
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/anyproto/any-sync-sdk/auth"
	"github.com/gofrs/flock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/config"
)

// TestAcquirePIDLock_HostHoldsLock proves the !mobile shim delegates to the
// real Acquire: a second acquire of the same path fails while the first is
// held (the lock is real on desktop/server builds). The mobile counterpart
// (TestAcquirePIDLock_MobileNoOp, pidlock_acquire_mobile_test.go) asserts
// the opposite — that under -tags mobile the lock is bypassed.
func TestAcquirePIDLock_HostHoldsLock(t *testing.T) {
	dir := t.TempDir()
	lock, err := acquirePIDLock(dir)
	if err != nil {
		t.Fatalf("first acquirePIDLock: %v", err)
	}
	if lock == nil {
		t.Fatal("host acquirePIDLock returned nil lock; expected a real lock")
	}
	defer func() { _ = lock.Release() }()

	if _, err := acquirePIDLock(dir); err == nil {
		t.Fatal("second acquirePIDLock on a held path must fail on the host build")
	}
}

// TestBootEngine_CleanupFinishesBeforeInstanceLockRelease spins tightly on
// flock.TryLock with zero sleep so any artifact removed after lock.Release is
// observed immediately by the next contender.
func TestBootEngine_CleanupFinishesBeforeInstanceLockRelease(t *testing.T) {
	d := newOfflineUnauthorizedDeps(t)
	d.cfg.Index.Enabled = true
	d.cfg.Index.Embedder = "none"
	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)
	dir := config.AccountDir(d.root, id)
	require.NoError(t, os.MkdirAll(dir, 0o700))

	started := make(chan struct{})
	type seenArtifacts struct {
		wallet bool
		sdk    bool
		index  bool
	}
	seenCh := make(chan seenArtifacts, 1)
	go func() {
		<-started
		lockPath := config.LockPath(dir)
		for {
			fl := flock.New(lockPath)
			ok, err := fl.TryLock()
			if err != nil || !ok {
				_ = fl.Close()
				continue
			}
			stL, errL := fl.Stat()
			stP, errP := os.Stat(lockPath)
			if errL != nil || errP != nil || !os.SameFile(stL, stP) {
				_ = fl.Unlock()
				continue
			}
			_, wErr := os.Lstat(config.WalletPath(d.cfg, dir))
			_, sErr := os.Lstat(sdkDataDir(dir))
			_, iErr := os.Lstat(filepath.Join(dir, "index"))
			seenCh <- seenArtifacts{
				wallet: !errors.Is(wErr, os.ErrNotExist),
				sdk:    !errors.Is(sErr, os.ErrNotExist),
				index:  !errors.Is(iErr, os.ErrNotExist),
			}
			_ = fl.Unlock()
			return
		}
	}()

	identity, open, _ := d.credentialForSeed(context.Background(), id, append([]byte(nil), raw[:ed25519.SeedSize]...), raw)
	_, err = d.bootAccountWithCommit(context.Background(), identity, loginCredential(identity.Dir, identity.keyPath(), open), bootCommitHooks{
		prePublish: func(*engine) error {
			close(started)
			return context.Canceled
		},
	})
	require.ErrorIs(t, err, context.Canceled)
	seen := <-seenCh
	assert.False(t, seen.wallet, "next lock holder must never observe wallet.key cleaned after lock release")
	assert.False(t, seen.sdk, "next lock holder must never observe sdk/ cleaned after lock release")
	assert.False(t, seen.index, "next lock holder must never observe index/ cleaned after lock release")
}
