package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"

	"github.com/anyproto/any-sync-sdk/auth"
	"github.com/anyproto/any-sync/util/crypto"

	"github.com/anyproto/any/internal/config"
)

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

// credential opens the keys an engine boots with: the provider the
// SDK signs with, and whether this call minted local state (a wallet
// file or a device key) that a failed boot must remove again. Invoked
// by bootEngine after the account dir's instance lock is held.
type credential func(ctx context.Context) (provider auth.Provider, created bool, err error)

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
	return len(d.tornWallets[path]) > 0
}

func (d *deps) takeTornWallet(path string) []byte {
	d.tornWalletsMu.Lock()
	defer d.tornWalletsMu.Unlock()
	saved := d.tornWallets[path]
	delete(d.tornWallets, path)
	return saved
}

func (d *deps) putTornWallet(path string, raw []byte) {
	d.tornWalletsMu.Lock()
	defer d.tornWalletsMu.Unlock()
	if d.tornWallets == nil {
		d.tornWallets = make(map[string][]byte)
	}
	clear(d.tornWallets[path])
	d.tornWallets[path] = raw
}

func (d *deps) deleteTornWallet(path string) {
	d.tornWalletsMu.Lock()
	defer d.tornWalletsMu.Unlock()
	if saved, ok := d.tornWallets[path]; ok {
		clear(saved)
		delete(d.tornWallets, path)
	}
}

func (d *deps) flushAndClearTornWallets() {
	d.tornWalletsMu.Lock()
	defer d.tornWalletsMu.Unlock()
	for path, saved := range d.tornWallets {
		if len(saved) > 0 {
			if disk, readErr := os.ReadFile(path); readErr == nil && !json.Valid(disk) {
				_ = restoreWalletInPlace(path, saved)
			}
		}
		clear(saved)
		delete(d.tornWallets, path)
	}
}

// openStandaloneWalletWithRecovery restores a wallet torn by an earlier
// in-process seed-to-phrase upgrade write and captures pre-upgrade bytes only
// while a phrase upgrade write is in flight.
func (d *deps) openStandaloneWalletWithRecovery(path, passkey string, seed walletSeed) (provider *auth.FileProvider, firstRun bool, err error) {
	if saved := d.takeTornWallet(path); len(saved) > 0 {
		disk, readErr := os.ReadFile(path)
		if errors.Is(readErr, os.ErrNotExist) || (readErr == nil && !json.Valid(disk)) {
			if restoreErr := restoreWalletInPlace(path, saved); restoreErr != nil {
				d.putTornWallet(path, saved)
				return nil, false, fmt.Errorf("restore torn wallet: %w", restoreErr)
			}
		}
		clear(saved)
	}

	var prev []byte
	if seed.mnemonic != "" {
		if raw, readErr := os.ReadFile(path); readErr == nil && json.Valid(raw) {
			prev = raw
			defer clear(prev)
		}
	}

	p, created, err := openWalletWithSeed(path, passkey, seed)
	if err != nil && len(prev) > 0 {
		if after, readErr := os.ReadFile(path); readErr == nil && !bytes.Equal(after, prev) && !json.Valid(after) {
			if restoreErr := restoreWalletInPlace(path, prev); restoreErr != nil {
				d.putTornWallet(path, slices.Clone(prev))
			}
		}
	}
	return p, created, err
}

func restoreWalletInPlace(path string, body []byte) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil && cerr != nil {
			err = cerr
		}
	}()
	if runtime.GOOS != "windows" {
		if err := f.Chmod(0o600); err != nil {
			return err
		}
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err = f.Write(body)
	return err
}
