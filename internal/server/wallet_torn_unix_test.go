//go:build !windows

package server

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/anyproto/any-sync-sdk/auth"
	"github.com/anyproto/any-sync/app/logger"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/anyproto/any/internal/config"
)

const tornWalletSubprocessEnv = "ANY_TEST_TORN_WALLET_SUBPROCESS"

// TestAuth_RealTornSeedUpgradeRecovery exercises real RLIMIT_FSIZE-induced
// torn wallet writes in an isolated subprocess so process-wide rlimits never
// interfere with sibling tests.
func TestAuth_RealTornSeedUpgradeRecovery(t *testing.T) {
	if os.Getenv(tornWalletSubprocessEnv) != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAuth_RealTornSeedUpgradeRecovery$", "-test.v")
		cmd.Env = append(os.Environ(), tornWalletSubprocessEnv+"=1")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "subprocess failed:\n%s", string(out))
		return
	}

	signal.Ignore(syscall.SIGXFSZ)

	t.Run("real_torn_upgrade_keeps_entry_across_refused_posts_and_recovers", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			off  func(t *testing.T, wp string)
			back func(t *testing.T, wp string)
		}{
			{
				name: "temporarily_unreadable_0000",
				off: func(t *testing.T, wp string) {
					if os.Geteuid() == 0 {
						t.Skip("root bypasses 0000 file mode")
					}
					require.NoError(t, os.Chmod(wp, 0o000))
					t.Cleanup(func() { _ = os.Chmod(wp, 0o600) })
				},
				back: func(t *testing.T, wp string) { require.NoError(t, os.Chmod(wp, 0o600)) },
			},
			{
				name: "temporarily_foreign_wallet",
				off: func(t *testing.T, wp string) {
					require.NoError(t, os.Remove(wp))
					other, err := auth.GenerateMnemonic()
					require.NoError(t, err)
					_, _, err = OpenWallet(wp, "", other, auth.DefaultAccountIndex)
					require.NoError(t, err)
				},
				back: func(t *testing.T, wp string) { require.NoError(t, os.Remove(wp)) },
			},
			{
				name: "temporarily_renamed_account_dir",
				off: func(t *testing.T, wp string) {
					dir := filepath.Dir(wp)
					require.NoError(t, os.Rename(dir, dir+"-moved"))
				},
				back: func(t *testing.T, wp string) {
					dir := filepath.Dir(wp)
					require.NoError(t, os.Rename(dir+"-moved", dir))
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := tearSeedWalletWithRLimit(t)
				require.True(t, f.d.hasTornWallet(f.wp), "real torn upgrade must store in-memory backup")

				tc.off(t, f.wp)
				rec := doJSONWithHost(t, f.e, http.MethodPost, "/v1/auth", "", `{"accountId":"`+f.d.accountID()+`"}`, nil)
				require.GreaterOrEqual(t, rec.Code, 400, rec.Body.String())
				if tc.name == "temporarily_renamed_account_dir" {
					assert.Equal(t, http.StatusNotFound, rec.Code)
					_, statErr := os.Lstat(filepath.Dir(f.wp))
					assert.True(t, os.IsNotExist(statErr), "refused accountId POST must not recreate renamed account dir")
				}
				assert.True(t, f.d.hasTornWallet(f.wp), "refused accountId POST must keep torn wallet backup")

				rec = doJSONWithHost(t, f.e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+f.seedB64+`"}`, nil)
				require.GreaterOrEqual(t, rec.Code, 400, rec.Body.String())
				assert.True(t, f.d.hasTornWallet(f.wp), "refused accountKey POST must keep torn wallet backup")

				tc.back(t, f.wp)
				rec = doJSONWithHost(t, f.e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+f.mnemonic+`"}`, nil)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assert.False(t, f.d.hasTornWallet(f.wp))

				prov, err := auth.NewFileProvider(auth.FileProviderConfig{Path: f.wp})
				require.NoError(t, err)
				dev1, err := prov.DeviceKey(context.Background())
				require.NoError(t, err)
				assert.Equal(t, f.dev0, dev1)
				assert.Equal(t, f.mnemonic, prov.Mnemonic())
			})
		}
	})

	t.Run("torn_then_deleted_then_clean_stop_restores_device_key", func(t *testing.T) {
		f := tearSeedWalletWithRLimit(t)
		require.True(t, f.d.hasTornWallet(f.wp))
		require.NoError(t, os.Remove(f.wp))

		f.d.beginShutdown()
		assert.False(t, f.d.hasTornWallet(f.wp))

		prov, err := auth.NewFileProvider(auth.FileProviderConfig{Path: f.wp})
		require.NoError(t, err)
		dev1, err := prov.DeviceKey(context.Background())
		require.NoError(t, err)
		assert.Equal(t, f.dev0, dev1)
	})

	t.Run("non_torn_targets_symlinks_and_fifo_are_never_overwritten_or_blocked", func(t *testing.T) {
		extDir := t.TempDir()

		t.Run("plain_text_note", func(t *testing.T) {
			f := tearSeedWalletWithRLimit(t)
			note := []byte("moved wallet to vault\n")
			require.NoError(t, os.WriteFile(f.wp, note, 0o644))

			rec := doJSONWithHost(t, f.e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+f.seedB64+`"}`, nil)
			assert.Equal(t, http.StatusInternalServerError, rec.Code)
			assert.True(t, f.d.hasTornWallet(f.wp))

			f.d.beginShutdown()
			got, err := os.ReadFile(f.wp)
			require.NoError(t, err)
			assert.Equal(t, note, got)
		})

		t.Run("valid_foreign_wallet_preserved_on_stop", func(t *testing.T) {
			f := tearSeedWalletWithRLimit(t)
			require.NoError(t, os.Remove(f.wp))
			other, err := auth.GenerateMnemonic()
			require.NoError(t, err)
			_, _, err = OpenWallet(f.wp, "", other, auth.DefaultAccountIndex)
			require.NoError(t, err)
			foreignBytes, err := os.ReadFile(f.wp)
			require.NoError(t, err)

			f.d.beginShutdown()
			got, err := os.ReadFile(f.wp)
			require.NoError(t, err)
			assert.Equal(t, foreignBytes, got)
		})

		t.Run("symlink_to_text_file_and_dangling_symlink", func(t *testing.T) {
			f := tearSeedWalletWithRLimit(t)
			target := filepath.Join(extDir, "notes.txt")
			require.NoError(t, os.WriteFile(target, []byte("my notes\n"), 0o644))
			require.NoError(t, os.Remove(f.wp))
			require.NoError(t, os.Symlink(target, f.wp))

			f.d.beginShutdown()
			got, err := os.ReadFile(target)
			require.NoError(t, err)
			assert.Equal(t, "my notes\n", string(got))
			st, err := os.Stat(target)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o644), st.Mode().Perm())

			f2 := tearSeedWalletWithRLimit(t)
			danglingTarget := filepath.Join(extDir, "does-not-exist.key")
			require.NoError(t, os.Remove(f2.wp))
			require.NoError(t, os.Symlink(danglingTarget, f2.wp))
			f2.d.beginShutdown()
			_, err = os.Lstat(danglingTarget)
			assert.True(t, os.IsNotExist(err), "dangling symlink target must not be created")
		})

		t.Run("zero_and_one_byte_torn_files_recover", func(t *testing.T) {
			for _, tc := range []struct {
				name string
				data []byte
			}{
				{"zero_bytes", nil},
				{"one_byte_brace", []byte("{")},
			} {
				t.Run(tc.name, func(t *testing.T) {
					f := tearSeedWalletWithRLimit(t)
					require.NoError(t, os.WriteFile(f.wp, tc.data, 0o600))

					f.d.beginShutdown()
					assert.False(t, f.d.hasTornWallet(f.wp))

					prov, err := auth.NewFileProvider(auth.FileProviderConfig{Path: f.wp})
					require.NoError(t, err)
					dev1, err := prov.DeviceKey(context.Background())
					require.NoError(t, err)
					assert.Equal(t, f.dev0, dev1)
				})
			}
		})

		t.Run("preexisting_symlinked_wallet_repairs_target_and_preserves_link", func(t *testing.T) {
			for _, stopOnly := range []bool{false, true} {
				name := "repeat_post"
				if stopOnly {
					name = "clean_stop"
				}
				t.Run(name, func(t *testing.T) {
					target := filepath.Join(t.TempDir(), "real-wallet.key")
					f := tearSeedWalletWithRLimitAt(t, target)
					require.True(t, f.d.hasTornWallet(f.wp))

					if stopOnly {
						f.d.beginShutdown()
						assert.False(t, f.d.hasTornWallet(f.wp))
					} else {
						rec := doJSONWithHost(t, f.e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+f.mnemonic+`"}`, nil)
						require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
						assert.False(t, f.d.hasTornWallet(f.wp))
					}

					lfi, err := os.Lstat(f.wp)
					require.NoError(t, err)
					assert.NotZero(t, lfi.Mode()&os.ModeSymlink, "pre-existing symlink must be preserved")
					prov, err := auth.NewFileProvider(auth.FileProviderConfig{Path: f.wp})
					require.NoError(t, err)
					dev1, err := prov.DeviceKey(context.Background())
					require.NoError(t, err)
					assert.Equal(t, f.dev0, dev1)
				})
			}
		})

		t.Run("failed_boot_after_restore_keeps_device_key_backup", func(t *testing.T) {
			d := newOfflineUnauthorizedDeps(t)
			e := buildEcho(d)
			m, err := auth.GenerateMnemonic()
			require.NoError(t, err)
			id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
			require.NoError(t, err)
			wp := config.WalletPath(d.cfg, config.AccountDir(d.root, id))
			require.NoError(t, os.MkdirAll(filepath.Dir(wp), 0o700))
			prov0, err := auth.NewFileProvider(auth.FileProviderConfig{Path: wp, AccountSeed: raw[:ed25519.SeedSize]})
			require.NoError(t, err)
			dev0, err := prov0.DeviceKey(context.Background())
			require.NoError(t, err)
			origBytes, err := os.ReadFile(wp)
			require.NoError(t, err)

			var origLimit syscall.Rlimit
			require.NoError(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &origLimit))
			small := syscall.Rlimit{Cur: uint64(len(origBytes) - 40), Max: origLimit.Max}
			require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &small))
			func() {
				defer func() { _ = syscall.Setrlimit(syscall.RLIMIT_FSIZE, &origLimit) }()
				rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
				require.Equal(t, http.StatusInternalServerError, rec.Code)
			}()
			require.True(t, d.hasTornWallet(wp))

			// Operator deletes torn wallet.key; next boot restores it, then fails in OpenSDK.
			require.NoError(t, os.Remove(wp))
			sdkPath := sdkDataDir(filepath.Dir(wp))
			require.NoError(t, os.WriteFile(sdkPath, nil, 0o600))
			rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
			require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
			assert.True(t, d.hasTornWallet(wp), "failed boot after restore must keep backup in memory")

			// Clearing the SDK blocker allows the next boot to recover the original device key.
			require.NoError(t, os.Remove(sdkPath))
			rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.False(t, d.hasTornWallet(wp))

			prov1, err := auth.NewFileProvider(auth.FileProviderConfig{Path: wp})
			require.NoError(t, err)
			dev1, err := prov1.DeviceKey(context.Background())
			require.NoError(t, err)
			assert.Equal(t, dev0, dev1)
		})

		t.Run("brace_note_and_foreign_torn_wallet_preserved_with_shutdown_warn", func(t *testing.T) {
			for _, tc := range []struct {
				name  string
				setup func(t *testing.T, wp string) []byte
			}{
				{
					name: "note_starting_with_brace",
					setup: func(t *testing.T, wp string) []byte {
						b := []byte("{moved to vault, ask Bob}\n")
						require.NoError(t, os.WriteFile(wp, b, 0o600))
						return b
					},
				},
				{
					name: "foreign_torn_wallet",
					setup: func(t *testing.T, wp string) []byte {
						require.NoError(t, os.Remove(wp))
						other, err := auth.GenerateMnemonic()
						require.NoError(t, err)
						_, otherRaw, err := auth.DeriveAccount(other, auth.DefaultAccountIndex)
						require.NoError(t, err)
						_, err = auth.NewFileProvider(auth.FileProviderConfig{Path: wp, AccountSeed: otherRaw[:ed25519.SeedSize]})
						require.NoError(t, err)
						require.NoError(t, os.Truncate(wp, 120))
						b, err := os.ReadFile(wp)
						require.NoError(t, err)
						return b
					},
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					f := tearSeedWalletWithRLimit(t)
					want := tc.setup(t, f.wp)

					core, logs := observer.New(zapcore.WarnLevel)
					prev := authLog
					authLog = logger.CtxLogger{Logger: zap.New(core)}
					t.Cleanup(func() { authLog = prev })

					f.d.beginShutdown()
					got, err := os.ReadFile(f.wp)
					require.NoError(t, err)
					assert.Equal(t, want, got)
					assert.GreaterOrEqual(t, logs.Len(), 1, "discarded torn wallet copy must log a warning on shutdown")
				})
			}
		})

		t.Run("fifo_does_not_block_auth_or_shutdown", func(t *testing.T) {
			f := tearSeedWalletWithRLimit(t)
			require.NoError(t, os.Remove(f.wp))
			require.NoError(t, syscall.Mkfifo(f.wp, 0o600))
			unblockFIFO := func() {
				if fd, err := os.OpenFile(f.wp, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
					_, _ = fd.WriteString("x")
					_ = fd.Close()
				}
			}
			t.Cleanup(unblockFIFO)

			postDone := make(chan int, 1)
			go func() {
				rec := doJSONWithHost(t, f.e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+f.seedB64+`"}`, nil)
				postDone <- rec.Code
			}()
			select {
			case code := <-postDone:
				assert.Equal(t, http.StatusInternalServerError, code)
			case <-time.After(2 * time.Second):
				unblockFIFO()
				require.FailNow(t, "POST /v1/auth blocked on FIFO at wallet.key")
			}

			core, logs := observer.New(zapcore.WarnLevel)
			prev := authLog
			authLog = logger.CtxLogger{Logger: zap.New(core)}
			t.Cleanup(func() { authLog = prev })

			done := make(chan struct{})
			go func() {
				defer close(done)
				f.d.beginShutdown()
			}()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				unblockFIFO()
				require.FailNow(t, "beginShutdown blocked on FIFO at wallet.key")
			}
			assert.GreaterOrEqual(t, logs.Len(), 1, "FIFO target must log a warning on shutdown")
		})

		t.Run("unwritable_torn_file_logs_warning_on_shutdown", func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("root bypasses 0400 file mode")
			}
			f := tearSeedWalletWithRLimit(t)
			require.NoError(t, os.Chmod(f.wp, 0o400))
			t.Cleanup(func() { _ = os.Chmod(f.wp, 0o600) })

			core, logs := observer.New(zapcore.WarnLevel)
			prev := authLog
			authLog = logger.CtxLogger{Logger: zap.New(core)}
			t.Cleanup(func() { authLog = prev })

			f.d.beginShutdown()
			assert.GreaterOrEqual(t, logs.FilterMessage("restore torn wallet on shutdown failed").Len(), 1)
		})
	})
}

type tornWalletFixture struct {
	d        *deps
	e        *echo.Echo
	wp       string
	mnemonic string
	seedB64  string
	dev0     []byte
}

func tearSeedWalletWithRLimit(t *testing.T) tornWalletFixture {
	t.Helper()
	return tearSeedWalletWithRLimitAt(t, "")
}

func tearSeedWalletWithRLimitAt(t *testing.T, symlinkTarget string) tornWalletFixture {
	t.Helper()
	d := newOfflineUnauthorizedDeps(t)
	echoSrv := buildEcho(d)

	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)
	seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])

	rec := doJSONWithHost(t, echoSrv, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Eventually(t, func() bool { return d.accountID() == id }, 5*time.Second, 20*time.Millisecond)

	wp := config.WalletPath(d.cfg, config.AccountDir(d.root, id))
	prov0, err := auth.NewFileProvider(auth.FileProviderConfig{Path: wp})
	require.NoError(t, err)
	dev0, err := prov0.DeviceKey(context.Background())
	require.NoError(t, err)
	origBytes, err := os.ReadFile(wp)
	require.NoError(t, err)
	require.Greater(t, len(origBytes), 64)

	if symlinkTarget != "" {
		require.NoError(t, os.Rename(wp, symlinkTarget))
		require.NoError(t, os.Symlink(symlinkTarget, wp))
	}

	var origLimit syscall.Rlimit
	require.NoError(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &origLimit))
	small := syscall.Rlimit{Cur: uint64(len(origBytes) - 40), Max: origLimit.Max}
	require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &small))
	func() {
		defer func() { _ = syscall.Setrlimit(syscall.RLIMIT_FSIZE, &origLimit) }()
		rec = doJSONWithHost(t, echoSrv, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
	}()
	require.Equal(t, http.StatusInternalServerError, rec.Code, "expected EFBIG tear error, got %d %s", rec.Code, rec.Body.String())

	tornBytes, err := os.ReadFile(wp)
	require.NoError(t, err)
	require.True(t, isTornWalletForSaved(tornBytes, origBytes), "wallet must be torn on disk after RLIMIT_FSIZE failure")
	return tornWalletFixture{
		d:        d,
		e:        echoSrv,
		wp:       wp,
		mnemonic: m,
		seedB64:  seedB64,
		dev0:     dev0,
	}
}
