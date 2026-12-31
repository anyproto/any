//go:build windows

package server

import (
	"errors"
	"io"
	"os"
)

func readRegularFileNoFollow(path string) ([]byte, bool) {
	lfi, err := os.Lstat(path)
	if err != nil || !lfi.Mode().IsRegular() {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(lfi, fi) {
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
		lfi, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			outcome, createErr := createMissingWalletAtomic(target, saved)
			if errors.Is(createErr, os.ErrExist) {
				continue
			}
			return outcome, createErr
		}
		if err != nil || !lfi.Mode().IsRegular() {
			return tornRestoreSkipped, nil
		}
		f, err := os.OpenFile(target, os.O_RDWR, 0)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if errors.Is(err, os.ErrPermission) {
				return inspectReadOnlyTargetWindows(target, lfi, saved, err)
			}
			return tornRestoreFailed, err
		}
		fi, statErr := f.Stat()
		if statErr != nil || !fi.Mode().IsRegular() || !os.SameFile(lfi, fi) {
			_ = f.Close()
			return tornRestoreSkipped, nil
		}
		return inspectAndRewriteOpenFile(f, saved)
	}
	return tornRestoreSkipped, nil
}

func inspectReadOnlyTargetWindows(target string, lfi os.FileInfo, saved []byte, writeErr error) (tornRestoreOutcome, error) {
	f, err := os.Open(target)
	if err != nil {
		return tornRestoreSkipped, nil
	}
	defer f.Close()
	fi, statErr := f.Stat()
	if statErr != nil || !fi.Mode().IsRegular() || !os.SameFile(lfi, fi) {
		return tornRestoreSkipped, nil
	}
	return classifyReadOnlyOpenFile(f, saved, writeErr)
}
