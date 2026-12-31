//go:build !windows

package server

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/anyproto/any-sync-sdk/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
