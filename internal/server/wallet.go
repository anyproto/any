package server

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/anyproto/any-sync-sdk/auth"
	"github.com/anyproto/any-sync/util/crypto"

	"github.com/anyproto/any/internal/config"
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

func (d *deps) standaloneCredential(path string, seed walletSeed) credential {
	return func(context.Context) (auth.Provider, bool, error) {
		defer clear(seed.accountSeed)
		passkey, err := config.ResolvePasskey(d.cfg, false)
		if err != nil {
			return nil, false, err
		}
		return openExistingOrSeededWallet(path, passkey, seed)
	}
}

// openExistingOrSeededWallet opens the wallet at path; without a seed a
// missing file returns errAccountNotFound rather than minting a new wallet.
func openExistingOrSeededWallet(path, passkey string, seed walletSeed) (provider *auth.FileProvider, firstRun bool, err error) {
	if seed.mnemonic == "" && len(seed.accountSeed) == 0 {
		if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
			return nil, false, errAccountNotFound
		}
	}
	return openWalletWithSeed(path, passkey, seed)
}
