package server

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	anysyncsdk "github.com/anyproto/any-sync-sdk"
	"github.com/anyproto/any-sync-sdk/auth"
	"github.com/anyproto/any-sync/app/logger"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
	"github.com/anyproto/any/internal/config"
)

func newOfflineUnauthorizedDeps(t *testing.T) *deps {
	t.Helper()
	cfg := config.Defaults()
	cfg.DataDir = t.TempDir()
	cfg.Index.Enabled = false
	cfg.Network.Nodeconf = string(config.NodeconfPlaceholder())
	cfg.P2P.Enabled = new(false)
	d := &deps{
		startedAt: time.Now().UTC(),
		shutdown:  make(chan struct{}, 1),
		root:      cfg.DataDir,
		cfg:       cfg,
		runCtx:    context.Background(),
		firstSync: func(context.Context, *anysyncsdk.SDK) error { return nil },
	}
	t.Cleanup(func() { d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown) })
	return d
}

func doJSONWithHost(t *testing.T, e *echo.Echo, method, path, host, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if host != "" {
		req.Host = host
	} else {
		req.Host = "127.0.0.1:2046"
	}
	if body != "" {
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func TestAuthDerive_HandlerSecurityAndClient(t *testing.T) {
	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	wantID1, rawKey1, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)
	wantSeed1 := base64.StdEncoding.EncodeToString(rawKey1[:ed25519.SeedSize])

	wantID0, rawKey0, err := auth.DeriveAccount(m, 0)
	require.NoError(t, err)
	wantSeed0 := base64.StdEncoding.EncodeToString(rawKey0[:ed25519.SeedSize])

	d := newOfflineUnauthorizedDeps(t)
	e := buildEcho(d)

	// Default index (1) and explicit index (0).
	rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth/derive", "127.0.0.1:2046",
		`{"mnemonic":"`+m+`"}`, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out api.AuthDeriveResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	assert.Equal(t, wantID1, out.AccountId)
	assert.Equal(t, wantSeed1, out.AccountKey)

	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth/derive", "localhost:2046",
		`{"mnemonic":"`+m+`","index":0}`, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	assert.Equal(t, wantID0, out.AccountId)
	assert.Equal(t, wantSeed0, out.AccountKey)

	// Validation errors.
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth/derive", "", `{}`, nil)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "request.missing_field", errCode(t, rec.Body.Bytes()))

	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth/derive", "", `{"mnemonic":"bad phrase"}`, nil)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "auth.bad_mnemonic", errCode(t, rec.Body.Bytes()))

	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth/derive", "", `{"mnemonic":"`+m+`","extra":1}`, nil)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "request.unknown_field", errCode(t, rec.Body.Bytes()))

	// Unconditional requireLocalHost even when RequireTokens is false.
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth/derive", "evil.example", `{"mnemonic":"`+m+`"}`, nil)
	require.Equal(t, http.StatusForbidden, rec.Code)
	assert.Equal(t, "request.foreign_host", errCode(t, rec.Body.Bytes()))

	// Non-owner app token is rejected on accessControl route.
	appTok := d.tokens.issue(&apiToken{})
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth/derive", "", `{"mnemonic":"`+m+`"}`,
		map[string]string{echo.HeaderAuthorization: "Bearer " + appTok})
	require.Equal(t, http.StatusForbidden, rec.Code)
	assert.Equal(t, "token.forbidden", errCode(t, rec.Body.Bytes()))

	// Managed mode enforces X-Any-Control-Token.
	md := newOfflineUnauthorizedDeps(t)
	md.cfg.Mode = config.ModeManaged
	md.controlToken = "secret-ctl"
	me := buildEcho(md)

	rec = doJSONWithHost(t, me, http.MethodPost, "/v1/auth/derive", "", `{"mnemonic":"`+m+`"}`, nil)
	require.Equal(t, http.StatusForbidden, rec.Code)
	assert.Equal(t, "control.forbidden", errCode(t, rec.Body.Bytes()))

	rec = doJSONWithHost(t, me, http.MethodPost, "/v1/auth/derive", "", `{"mnemonic":"`+m+`"}`,
		map[string]string{api.ControlTokenHeader: "secret-ctl"})
	require.Equal(t, http.StatusOK, rec.Code)

	// Client round-trip.
	srv := httptest.NewServer(me)
	defer srv.Close()
	cl := client.New(srv.Listener.Addr().String(), 5*time.Second).WithControlToken("secret-ctl")
	idx0 := uint32(0)
	got, err := cl.AuthDerive(context.Background(), api.AuthDeriveRequest{Mnemonic: m, Index: &idx0})
	require.NoError(t, err)
	assert.Equal(t, wantID0, got.AccountId)
	assert.Equal(t, wantSeed0, got.AccountKey)
}

func TestAuth_AccountKeyValidationStandaloneUpgradeAndManagedReplace(t *testing.T) {
	m1, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id1, raw1, err := auth.DeriveAccount(m1, auth.DefaultAccountIndex)
	require.NoError(t, err)
	seed1B64 := base64.StdEncoding.EncodeToString(raw1[:ed25519.SeedSize])

	m2, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id2, raw2, err := auth.DeriveAccount(m2, auth.DefaultAccountIndex)
	require.NoError(t, err)
	seed2B64 := base64.StdEncoding.EncodeToString(raw2[:ed25519.SeedSize])

	t.Run("validation", func(t *testing.T) {
		d := newOfflineUnauthorizedDeps(t)
		e := buildEcho(d)
		for _, tc := range []struct {
			body, code string
			status     int
		}{
			{`{"mnemonic":"` + m1 + `","accountKey":"` + seed1B64 + `"}`, "request.invalid_field", http.StatusBadRequest},
			{`{"accountKey":"` + seed1B64 + `","accountId":"` + id1 + `"}`, "request.invalid_field", http.StatusBadRequest},
			{`{"accountKey":"` + seed1B64 + `","index":1}`, "request.invalid_field", http.StatusBadRequest},
			{`{"accountKey":"!!!not-base64"}`, "auth.bad_account_key", http.StatusBadRequest},
			{`{"accountKey":"` + base64.StdEncoding.EncodeToString(raw1[:16]) + `"}`, "auth.bad_account_key", http.StatusBadRequest},
			{`{"accountKey":"` + base64.StdEncoding.EncodeToString(raw1) + `"}`, "auth.bad_account_key", http.StatusBadRequest},
		} {
			rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", tc.body, nil)
			require.Equal(t, tc.status, rec.Code, tc.body)
			assert.Equal(t, tc.code, errCode(t, rec.Body.Bytes()), tc.body)
		}
	})

	t.Run("standalone_seed_login_and_in_place_phrase_upgrade", func(t *testing.T) {
		d := newOfflineUnauthorizedDeps(t)
		e := buildEcho(d)

		rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seed1B64+`"}`, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var resp api.AuthResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.Equal(t, id1, resp.AccountId)
		assert.True(t, resp.Created)
		assert.Empty(t, resp.Mnemonic)

		require.Eventually(t, func() bool {
			return d.accountID() == id1
		}, 5*time.Second, 20*time.Millisecond)
		firstPeerID := d.sdk.PeerId()
		require.NotEmpty(t, firstPeerID)

		// Verify wallet.key is seed-only (Mnemonic() == "").
		walletPath := config.WalletPath(config.Config{}, config.AccountDir(d.root, id1))
		fp, err := auth.NewFileProvider(auth.FileProviderConfig{Path: walletPath})
		require.NoError(t, err)
		assert.Empty(t, fp.Mnemonic())

		// Re-posting same accountKey is alreadyAuthorized.
		rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seed1B64+`"}`, nil)
		require.Equal(t, http.StatusOK, rec.Code)
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.True(t, resp.AlreadyAuthorized)

		// Tear down and log in with the matching mnemonic: upgrades wallet.key in place keeping device key.
		d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
		rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m1+`"}`, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Eventually(t, func() bool {
			return d.accountID() == id1
		}, 5*time.Second, 20*time.Millisecond)
		assert.Equal(t, firstPeerID, d.sdk.PeerId())

		fpUpgraded, err := auth.NewFileProvider(auth.FileProviderConfig{Path: walletPath})
		require.NoError(t, err)
		assert.Equal(t, m1, fpUpgraded.Mnemonic())
	})

	t.Run("explicit_wallet_seed_mismatch_returns_409", func(t *testing.T) {
		d := newOfflineUnauthorizedDeps(t)
		d.cfg.Auth.WalletPath = filepath.Join(d.root, "custom.key")
		_, err := auth.NewFileProvider(auth.FileProviderConfig{
			Path:        d.cfg.Auth.WalletPath,
			AccountSeed: raw1[:ed25519.SeedSize],
		})
		require.NoError(t, err)
		e := buildEcho(d)

		rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seed2B64+`"}`, nil)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		assert.Equal(t, "auth.account_key_mismatch", errCode(t, rec.Body.Bytes()))
	})

	t.Run("managed_accountKey_and_replace", func(t *testing.T) {
		d := newOfflineUnauthorizedDeps(t)
		d.cfg.Mode = config.ModeManaged
		d.controlToken = "ctl"
		e := buildEcho(d)
		hdrs := map[string]string{api.ControlTokenHeader: "ctl"}

		rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seed1B64+`"}`, hdrs)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Eventually(t, func() bool { return d.accountID() == id1 }, 5*time.Second, 20*time.Millisecond)

		rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seed2B64+`","replace":true}`, hdrs)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Eventually(t, func() bool { return d.accountID() == id2 }, 5*time.Second, 20*time.Millisecond)
	})
}

func TestRegisterDevice_SeedsIdentityDeviceName(t *testing.T) {
	d := newOfflineUnauthorizedDeps(t)
	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)

	identity, open, _ := d.credentialFor(context.Background(), id, m, raw, auth.DefaultAccountIndex)
	identity.DeviceName = "Paired Linux Box"
	eng, err := d.bootAccount(identity, open)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		devices, err := eng.sdk.Spaces().ListDevices(context.Background())
		if err != nil {
			return false
		}
		for _, dev := range devices {
			if dev.PeerId == eng.sdk.PeerId() && dev.Name == "Paired Linux Box" {
				return true
			}
		}
		return false
	}, 5*time.Second, 50*time.Millisecond)
}
