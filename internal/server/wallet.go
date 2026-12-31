package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/anyproto/any-sync-sdk/auth"
	"github.com/anyproto/any-sync/util/crypto"
	"go.uber.org/zap"

	"github.com/anyproto/any/internal/config"
)

const (
	plainWalletEnvelopePrefix = "{\n  \"version\": 1,\n  \"payload\": {"
	cryptWalletEnvelopePrefix = "{\n  \"version\": 1,\n  \"crypt\": {"
	minTornInspectLimit       = 64 << 10
)

type tornWalletEntry struct {
	targetPath string
	raw        []byte
}

type tornRestoreOutcome uint8

const (
	tornRestoreRestored tornRestoreOutcome = iota
	tornRestoreAlreadySaved
	tornRestoreSkipped
	tornRestoreFailed
)

// credential opens the keys an engine boots with: the provider the
// SDK signs with, and whether this call minted local state (a wallet
// file or a device key) that a failed boot must remove again. Invoked
// by bootEngine after the account dir's instance lock is held.
type credential func(ctx context.Context) (provider auth.Provider, created bool, err error)

// OpenWallet loads or creates the file-backed wallet at path. A
// non-empty mnemonic seeds creation (restore / second-device path; the
// device key is always fresh) and must match an already-existing
// wallet; index is the account-derivation index applied on creation —
// fresh generation included — and read back from the file otherwise.
// On first generation the returned firstRun flag is true, and the
// caller is expected to display Mnemonic() once.
func OpenWallet(path, passkey, mnemonic string, index uint32) (provider *auth.FileProvider, firstRun bool, err error) {
	return openWalletWithSeed(path, passkey, walletSeed{mnemonic: mnemonic, index: index})
}

func openWalletWithSeed(path, passkey string, seed walletSeed) (provider *auth.FileProvider, firstRun bool, err error) {
	if fi, err := os.Stat(path); err == nil && !fi.Mode().IsRegular() {
		return nil, false, fmt.Errorf("open wallet: wallet path is not a regular file")
	}
	p, err := auth.NewFileProvider(auth.FileProviderConfig{
		Path:        path,
		Passkey:     passkey,
		Mnemonic:    seed.mnemonic,
		AccountSeed: seed.accountSeed,
		Index:       seed.index,
	})
	if err != nil {
		return nil, false, fmt.Errorf("open wallet: %w", err)
	}
	return p, p.Created(), nil
}

// AccountID returns the anytype account identifier derived from the
// provider's account key — the string health exposes as "account".
func AccountID(ctx context.Context, p auth.Provider) (string, error) {
	priv, err := accountKey(ctx, p)
	if err != nil {
		return "", err
	}
	return priv.GetPublic().Account(), nil
}

// accountKey returns the provider's account signing key — what the
// engine keeps to sign on the account's behalf (access codes).
func accountKey(ctx context.Context, p auth.Provider) (crypto.PrivKey, error) {
	raw, err := p.AccountKey(ctx)
	if err != nil {
		return nil, err
	}
	priv, err := crypto.UnmarshalEd25519PrivateKey(raw)
	if err != nil {
		return nil, fmt.Errorf("unmarshal account key: %w", err)
	}
	return priv, nil
}

// fileCredential is the standalone custody: the wallet file at path
// (created from seed when absent), unlocked with the configured
// passkey. Both keys live in the file.
func fileCredential(cfg config.Config, path string, seed walletSeed) credential {
	return func(context.Context) (auth.Provider, bool, error) {
		defer clear(seed.accountSeed)
		passkey, err := config.ResolvePasskey(cfg, false)
		if err != nil {
			return nil, false, err
		}
		return openWalletWithSeed(path, passkey, seed)
	}
}

func (d *deps) fileCredentialWithRecovery(path string, seed walletSeed) credential {
	return func(context.Context) (auth.Provider, bool, error) {
		defer clear(seed.accountSeed)
		passkey, err := config.ResolvePasskey(d.cfg, false)
		if err != nil {
			return nil, false, err
		}
		return d.openStandaloneWalletWithRecovery(path, passkey, seed)
	}
}

func (d *deps) hasTornWallet(path string) bool {
	d.tornWalletsMu.Lock()
	defer d.tornWalletsMu.Unlock()
	return len(d.tornWallets[path].raw) > 0
}

func (d *deps) peekTornWallet(path string) tornWalletEntry {
	d.tornWalletsMu.Lock()
	defer d.tornWalletsMu.Unlock()
	e := d.tornWallets[path]
	return tornWalletEntry{targetPath: e.targetPath, raw: slices.Clone(e.raw)}
}

func (d *deps) putTornWallet(path string, raw []byte) {
	d.putTornWalletEntry(path, path, raw)
}

func (d *deps) putTornWalletEntry(path, targetPath string, raw []byte) {
	d.tornWalletsMu.Lock()
	defer d.tornWalletsMu.Unlock()
	if d.tornWallets == nil {
		d.tornWallets = make(map[string]tornWalletEntry)
	}
	clear(d.tornWallets[path].raw)
	if targetPath == "" {
		targetPath = path
	}
	d.tornWallets[path] = tornWalletEntry{targetPath: targetPath, raw: raw}
}

func (d *deps) deleteTornWallet(path string) {
	d.tornWalletsMu.Lock()
	defer d.tornWalletsMu.Unlock()
	if saved, ok := d.tornWallets[path]; ok {
		clear(saved.raw)
		delete(d.tornWallets, path)
	}
}

func (d *deps) flushAndClearTornWallets() {
	d.tornWalletsMu.Lock()
	defer d.tornWalletsMu.Unlock()
	for path, entry := range d.tornWallets {
		if len(entry.raw) > 0 {
			outcome, err := restoreTornWallet(path, entry)
			switch outcome {
			case tornRestoreFailed:
				authLog.Warn("restore torn wallet on shutdown failed", zap.String("path", path), zap.Error(err))
			case tornRestoreSkipped:
				authLog.Warn("torn wallet backup discarded on shutdown: target was replaced or is not restorable", zap.String("path", path))
			}
		}
		clear(entry.raw)
		delete(d.tornWallets, path)
	}
}

// maybeRestoreTornWallet restores a saved pre-upgrade wallet copy when the
// target is missing or torn, keeping the backup until the boot or sync completes.
func (d *deps) maybeRestoreTornWallet(path string) error {
	entry := d.peekTornWallet(path)
	if len(entry.raw) == 0 {
		return nil
	}
	defer clear(entry.raw)
	outcome, err := restoreTornWallet(path, entry)
	if outcome == tornRestoreFailed && err != nil {
		return fmt.Errorf("restore torn wallet: %w", err)
	}
	return nil
}

// openStandaloneWalletWithRecovery restores a wallet torn by an earlier
// in-process seed-to-phrase upgrade write and captures pre-upgrade bytes only
// while a phrase upgrade write is in flight.
func (d *deps) openStandaloneWalletWithRecovery(path, passkey string, seed walletSeed) (provider *auth.FileProvider, firstRun bool, err error) {
	if err := d.maybeRestoreTornWallet(path); err != nil {
		return nil, false, err
	}
	if seed.mnemonic == "" && len(seed.accountSeed) == 0 {
		if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
			return nil, false, errAccountNotFound
		}
	}

	var (
		prev       []byte
		prevTarget string
	)
	if seed.mnemonic != "" {
		if raw, target, ok := capturePreUpgradeWallet(path); ok {
			prev, prevTarget = raw, target
			defer clear(prev)
		}
	}

	p, created, err := openWalletWithSeed(path, passkey, seed)
	if err == nil {
		return p, created, nil
	}
	if len(prev) > 0 {
		entry := tornWalletEntry{targetPath: prevTarget, raw: prev}
		if after, ok := readTornTarget(path, prevTarget); ok && !bytes.Equal(after, prev) && isTornWalletForSaved(after, prev) {
			if outcome, _ := restoreTornWallet(path, entry); outcome != tornRestoreRestored && outcome != tornRestoreAlreadySaved {
				d.putTornWalletEntry(path, prevTarget, slices.Clone(prev))
			}
		}
	}
	return nil, false, err
}

func capturePreUpgradeWallet(path string) (raw []byte, targetPath string, ok bool) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, "", false
	}
	target := path
	if fi.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, "", false
		}
		target = resolved
	} else if !fi.Mode().IsRegular() {
		return nil, "", false
	}
	body, ok := readRegularFileNoFollow(target)
	if !ok || !json.Valid(body) {
		return nil, "", false
	}
	return body, target, true
}

func readTornTarget(path, targetPath string) ([]byte, bool) {
	if targetPath != path && !symlinkMatchesTarget(path, targetPath) {
		return nil, false
	}
	return readRegularFileNoFollow(targetPath)
}

// restoreTornWallet atomically repairs a missing or torn wallet target without
// following newly introduced symlinks or overwriting non-wallet files.
func restoreTornWallet(path string, entry tornWalletEntry) (tornRestoreOutcome, error) {
	target := entry.targetPath
	if target == "" {
		target = path
	}
	if target != path && !symlinkMatchesTarget(path, target) {
		return tornRestoreSkipped, nil
	}
	return restoreRegularFileAtomic(target, entry.raw)
}

func symlinkMatchesTarget(linkPath, expectedTarget string) bool {
	fi, err := os.Lstat(linkPath)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(linkPath); err == nil {
		return resolved == expectedTarget
	} else if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	dest, err := os.Readlink(linkPath)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(dest) {
		dest = filepath.Join(filepath.Dir(linkPath), dest)
	}
	dirResolved, err := filepath.EvalSymlinks(filepath.Dir(dest))
	if err != nil {
		return false
	}
	return filepath.Join(dirResolved, filepath.Base(dest)) == expectedTarget
}

func createMissingWalletAtomic(target string, saved []byte) (outcome tornRestoreOutcome, err error) {
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return tornRestoreSkipped, nil
		}
		return tornRestoreFailed, err
	}
	_, err = f.Write(saved)
	if cerr := f.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err != nil {
		return tornRestoreFailed, err
	}
	return tornRestoreRestored, nil
}

func inspectAndRewriteOpenFile(f *os.File, saved []byte) (outcome tornRestoreOutcome, err error) {
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()
	fi, err := f.Stat()
	if err != nil {
		return tornRestoreFailed, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > tornInspectMaxBytes(saved) {
		return tornRestoreSkipped, nil
	}
	disk, err := io.ReadAll(f)
	if err != nil {
		return tornRestoreFailed, err
	}
	if bytes.Equal(disk, saved) {
		return tornRestoreAlreadySaved, nil
	}
	if !isTornWalletForSaved(disk, saved) {
		return tornRestoreSkipped, nil
	}
	if runtime.GOOS != "windows" {
		if err := f.Chmod(0o600); err != nil {
			return tornRestoreFailed, err
		}
	}
	if err := f.Truncate(0); err != nil {
		return tornRestoreFailed, err
	}
	if _, err := f.WriteAt(saved, 0); err != nil {
		return tornRestoreFailed, err
	}
	err = f.Close()
	f = nil
	if err != nil {
		return tornRestoreFailed, err
	}
	return tornRestoreRestored, nil
}

func classifyReadOnlyOpenFile(f *os.File, saved []byte, writeErr error) (tornRestoreOutcome, error) {
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > tornInspectMaxBytes(saved) {
		return tornRestoreSkipped, nil
	}
	disk, err := io.ReadAll(f)
	if err != nil {
		return tornRestoreSkipped, nil
	}
	if bytes.Equal(disk, saved) {
		return tornRestoreAlreadySaved, nil
	}
	if isTornWalletForSaved(disk, saved) {
		return tornRestoreFailed, writeErr
	}
	return tornRestoreSkipped, nil
}

func tornInspectMaxBytes(saved []byte) int64 {
	return max(int64(len(saved))*8, minTornInspectLimit)
}

func isTornWalletForSaved(disk, saved []byte) bool {
	if len(disk) == 0 {
		return true
	}
	if json.Valid(disk) {
		return false
	}
	if !matchesWalletEnvelopePrefix(disk, saved) {
		return false
	}
	if jsonStringFieldConflicts(disk, saved, `"accountSeed": "`) ||
		jsonStringFieldConflicts(disk, saved, `"deviceKey": "`) {
		return false
	}
	return true
}

func matchesWalletEnvelopePrefix(disk, saved []byte) bool {
	var prefix []byte
	switch {
	case bytes.HasPrefix(saved, []byte(plainWalletEnvelopePrefix)):
		prefix = []byte(plainWalletEnvelopePrefix)
	case bytes.HasPrefix(saved, []byte(cryptWalletEnvelopePrefix)):
		prefix = []byte(cryptWalletEnvelopePrefix)
	default:
		if len(disk) <= len(saved) {
			return bytes.HasPrefix(saved, disk)
		}
		return bytes.HasPrefix(disk, saved)
	}
	if len(disk) < len(prefix) {
		return bytes.HasPrefix(prefix, disk)
	}
	return bytes.HasPrefix(disk, prefix)
}

func jsonStringFieldConflicts(disk, saved []byte, key string) bool {
	_, savedRest, ok := bytes.Cut(saved, []byte(key))
	if !ok {
		return false
	}
	savedVal, _, ok := bytes.Cut(savedRest, []byte{'"'})
	if !ok {
		return false
	}
	_, diskRest, ok := bytes.Cut(disk, []byte(key))
	if !ok {
		return false
	}
	if diskVal, _, closed := bytes.Cut(diskRest, []byte{'"'}); closed {
		return !bytes.Equal(diskVal, savedVal)
	}
	return !bytes.HasPrefix(savedVal, diskRest)
}
