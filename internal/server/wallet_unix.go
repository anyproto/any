//go:build !windows

package server

import (
	"errors"
	"io"
	"os"
	"syscall"
)

func readRegularFileNoFollow(path string) ([]byte, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, false
	}
	return raw, true
}

func restoreRegularFileAtomic(target string, saved []byte) (tornRestoreOutcome, error) {
	for range 2 {
		f, err := os.OpenFile(target, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err == nil {
			return inspectAndRewriteOpenFile(f, saved)
		}
		if errors.Is(err, os.ErrNotExist) {
			outcome, createErr := createMissingWalletAtomic(target, saved)
			if errors.Is(createErr, os.ErrExist) {
				continue
			}
			return outcome, createErr
		}
		if isNonFollowableError(err) {
			return tornRestoreSkipped, nil
		}
		if errors.Is(err, os.ErrPermission) {
			return inspectReadOnlyTargetUnix(target, saved, err)
		}
		return tornRestoreFailed, err
	}
	return tornRestoreSkipped, nil
}

func inspectReadOnlyTargetUnix(target string, saved []byte, writeErr error) (tornRestoreOutcome, error) {
	f, err := os.OpenFile(target, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return tornRestoreSkipped, nil
	}
	defer f.Close()
	return classifyReadOnlyOpenFile(f, saved, writeErr)
}

func isNonFollowableError(err error) bool {
	return errors.Is(err, syscall.ELOOP) ||
		errors.Is(err, syscall.EISDIR) ||
		errors.Is(err, syscall.ENXIO) ||
		errors.Is(err, syscall.EOPNOTSUPP) ||
		errors.Is(err, syscall.ENOTDIR)
}
