//go:build !windows

package server

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/anyproto/any-sync-sdk/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
)

func TestAuth_NonRegularFIFOAndReadOnlyUpgrade(t *testing.T) {
	t.Run("fifo_at_wallet_path_does_not_block_auth", func(t *testing.T) {
		for _, running := range []bool{false, true} {
			name := "idle"
			if running {
				name = "running"
			}
			t.Run(name, func(t *testing.T) {
				d := newOfflineUnauthorizedDeps(t)
				e := buildEcho(d)
				m, err := auth.GenerateMnemonic()
				require.NoError(t, err)
				id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
				require.NoError(t, err)
				seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])
				wp := config.WalletPath(d.cfg, config.AccountDir(d.root, id))

				if running {
					rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
					require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
					require.NoError(t, os.Remove(wp))
				} else {
					require.NoError(t, os.MkdirAll(filepath.Dir(wp), 0o700))
				}
				require.NoError(t, syscall.Mkfifo(wp, 0o600))
				unblock := func() {
					if f, err := os.OpenFile(wp, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
						_, _ = f.WriteString("x")
						_ = f.Close()
					}
				}
				t.Cleanup(unblock)

				done := make(chan int, 1)
				go func() {
					rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
					done <- rec.Code
				}()
				select {
				case code := <-done:
					assert.Equal(t, http.StatusInternalServerError, code)
				case <-time.After(2 * time.Second):
					unblock()
					require.FailNow(t, "POST /v1/auth blocked on FIFO at wallet.key")
				}
			})
		}
	})

	t.Run("read_only_seed_wallet_upgrade_preserves_device_key_and_recovers_after_chmod", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses 0400 file mode")
		}
		d := newOfflineUnauthorizedDeps(t)
		e := buildEcho(d)
		m, err := auth.GenerateMnemonic()
		require.NoError(t, err)
		id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
		require.NoError(t, err)
		seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])

		rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		wp := config.WalletPath(d.cfg, config.AccountDir(d.root, id))
		prov0, err := auth.NewFileProvider(auth.FileProviderConfig{Path: wp})
		require.NoError(t, err)
		dev0, err := prov0.DeviceKey(context.Background())
		require.NoError(t, err)
		origBytes, err := os.ReadFile(wp)
		require.NoError(t, err)

		require.NoError(t, os.Chmod(wp, 0o400))
		t.Cleanup(func() { _ = os.Chmod(wp, 0o600) })

		rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
		assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
		afterFail, err := os.ReadFile(wp)
		require.NoError(t, err)
		assert.Equal(t, origBytes, afterFail)

		require.NoError(t, os.Chmod(wp, 0o600))
		rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		prov1, err := auth.NewFileProvider(auth.FileProviderConfig{Path: wp})
		require.NoError(t, err)
		dev1, err := prov1.DeviceKey(context.Background())
		require.NoError(t, err)
		assert.Equal(t, dev0, dev1)
		assert.Equal(t, m, prov1.Mnemonic())
	})
}

func TestAuth_SymlinkedWalletUpgradeTightensModeAndPreservesLink(t *testing.T) {
	for _, running := range []bool{false, true} {
		name := "idle"
		if running {
			name = "running"
		}
		t.Run(name, func(t *testing.T) {
			d := newOfflineUnauthorizedDeps(t)
			e := buildEcho(d)
			m, err := auth.GenerateMnemonic()
			require.NoError(t, err)
			id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
			require.NoError(t, err)

			wp := config.WalletPath(d.cfg, config.AccountDir(d.root, id))
			realPath := filepath.Join(t.TempDir(), "real.key")
			p0, _, err := openWalletWithSeed(realPath, "", walletSeed{accountSeed: slices.Clone(raw[:ed25519.SeedSize])})
			require.NoError(t, err)
			dev0, err := p0.DeviceKey(t.Context())
			require.NoError(t, err)
			require.NoError(t, os.Chmod(realPath, 0o644))
			require.NoError(t, os.MkdirAll(filepath.Dir(wp), 0o700))
			require.NoError(t, os.Symlink(realPath, wp))

			if running {
				rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountId":"`+id+`"}`, nil)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			}

			rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			li, err := os.Lstat(wp)
			require.NoError(t, err)
			assert.NotZero(t, li.Mode()&os.ModeSymlink, "upgrade must preserve symlink")

			fi, err := os.Stat(wp)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "upgrade must tighten permissions to 0600")

			p1, _, err := OpenWallet(realPath, "", "", 0)
			require.NoError(t, err)
			dev1, err := p1.DeviceKey(t.Context())
			require.NoError(t, err)
			assert.Equal(t, m, p1.Mnemonic())
			assert.Equal(t, dev0, dev1)
		})
	}
}

func TestAuth_RunningRefusedUpgradeReportsIntactWallet(t *testing.T) {
	if os.Getenv("ANY_TEST_RLIMIT_CHILD") == "1" {
		d := newOfflineUnauthorizedDeps(t)
		e := buildEcho(d)
		m, err := auth.GenerateMnemonic()
		require.NoError(t, err)
		id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
		require.NoError(t, err)
		seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])

		rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		wp := config.WalletPath(d.cfg, config.AccountDir(d.root, id))
		prov0, err := auth.NewFileProvider(auth.FileProviderConfig{Path: wp})
		require.NoError(t, err)
		dev0, err := prov0.DeviceKey(context.Background())
		require.NoError(t, err)
		origBytes, err := os.ReadFile(wp)
		require.NoError(t, err)

		signal.Ignore(syscall.SIGXFSZ)
		defer signal.Reset(syscall.SIGXFSZ)
		var oldLim syscall.Rlimit
		require.NoError(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &oldLim))
		require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 100, Max: oldLim.Max}))
		rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
		require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &oldLim))

		assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
		var env api.ErrorEnvelope
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
		assert.Equal(t, "internal", env.Error.Code)
		assert.Equal(t, "wallet for the running account could not be upgraded on disk; existing wallet is intact", env.Error.Message)
		assert.NotContains(t, env.Error.Message, "damaged")

		afterFail, err := os.ReadFile(wp)
		require.NoError(t, err)
		assert.Equal(t, origBytes, afterFail)

		rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		prov1, err := auth.NewFileProvider(auth.FileProviderConfig{Path: wp})
		require.NoError(t, err)
		dev1, err := prov1.DeviceKey(context.Background())
		require.NoError(t, err)
		assert.Equal(t, dev0, dev1)
		assert.Equal(t, m, prov1.Mnemonic())
		return
	}

	// Run the RLIMIT_FSIZE case in a child test process without -test.testlogfile
	// so lowering the process-wide limit never breaks go test's test log.
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout=30s")
	cmd.Env = append(os.Environ(), "ANY_TEST_RLIMIT_CHILD=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	require.Contains(t, string(out), "--- PASS: "+t.Name(), string(out))

	// A write that succeeded before Close failed reports close failure without calling the wallet damaged.
	mClose := classifyBootError(&runningWalletError{err: errors.New("close failed"), state: runningWalletIntactUpgraded})
	assert.Equal(t, http.StatusInternalServerError, mClose.status)
	assert.Equal(t, "internal", mClose.code)
	assert.Equal(t, "wallet update for the running account failed on close; wallet on disk is intact", mClose.message)

	// A genuinely truncated wallet on disk still reports unreadable or damaged.
	d := newOfflineUnauthorizedDeps(t)
	e := buildEcho(d)
	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)
	seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])

	rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	wp := config.WalletPath(d.cfg, config.AccountDir(d.root, id))
	require.NoError(t, os.Truncate(wp, 10))

	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	var env api.ErrorEnvelope
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
	assert.Equal(t, "wallet for the running account is unreadable or damaged", env.Error.Message)
}
