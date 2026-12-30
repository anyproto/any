package server

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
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

		// Posting the matching mnemonic on the running standalone server upgrades wallet.key in place.
		rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m1+`"}`, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.True(t, resp.AlreadyAuthorized)
		assert.Equal(t, firstPeerID, d.sdk.PeerId())

		fpUpgraded, err := auth.NewFileProvider(auth.FileProviderConfig{Path: walletPath})
		require.NoError(t, err)
		assert.Equal(t, m1, fpUpgraded.Mnemonic())

		// Restarting preserves the upgraded phrase wallet and device key.
		d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
		rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountId":"`+id1+`"}`, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Eventually(t, func() bool {
			return d.accountID() == id1
		}, 5*time.Second, 20*time.Millisecond)
		assert.Equal(t, firstPeerID, d.sdk.PeerId())
	})

	t.Run("wallet_seed_mismatch_returns_409", func(t *testing.T) {
		d := newOfflineUnauthorizedDeps(t)
		walletPath := filepath.Join(d.root, id2, "wallet.key")
		require.NoError(t, os.MkdirAll(filepath.Dir(walletPath), 0o700))
		_, err := auth.NewFileProvider(auth.FileProviderConfig{
			Path:        walletPath,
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

func TestAuth_EmptyFieldsZeroSeedAndBadIndexRejected(t *testing.T) {
	d := newOfflineUnauthorizedDeps(t)
	e := buildEcho(d)
	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)

	zeroSeed := base64.StdEncoding.EncodeToString(make([]byte, ed25519.SeedSize))
	for _, tc := range []struct {
		path string
		body string
		code string
	}{
		{"/v1/auth", `{"accountKey":""}`, "request.invalid_field"},
		{"/v1/auth", `{"mnemonic":""}`, "request.invalid_field"},
		{"/v1/auth", `{"accountId":""}`, "request.invalid_field"},
		{"/v1/auth", `{"accountKey":"` + zeroSeed + `"}`, "auth.bad_account_key"},
		{"/v1/auth", `{"mnemonic":"` + m + `","index":2147483648}`, "request.invalid_field"},
		{"/v1/auth/derive", `{"mnemonic":"` + m + `","index":2147483648}`, "request.invalid_field"},
	} {
		rec := doJSONWithHost(t, e, http.MethodPost, tc.path, "", tc.body, nil)
		require.Equal(t, http.StatusBadRequest, rec.Code, "%s %s: %s", tc.path, tc.body, rec.Body.String())
		assert.Equal(t, tc.code, errCode(t, rec.Body.Bytes()), "%s %s", tc.path, tc.body)
	}
	assert.Empty(t, d.accountID(), "rejected requests must not create or boot an account")
}

func TestAuthAccountKey_PendingLoginAndDeviceNameSurvivesRestart(t *testing.T) {
	d := newOfflineUnauthorizedDeps(t)
	unblockSync := make(chan struct{})
	d.firstSync = func(ctx context.Context, _ *anysyncsdk.SDK) error {
		select {
		case <-unblockSync:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	e := buildEcho(d)

	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)
	seed := raw[:ed25519.SeedSize]

	// Boot with accountKey and a seeded device name while firstSync is gated.
	identity, open, _ := d.credentialForSeed(context.Background(), id, append([]byte(nil), seed...), raw)
	identity.DeviceName = "Mid-Login Laptop"
	open = loginCredential(identity.Dir, identity.keyPath(), open)
	_, err = d.bootAccount(identity, open)
	require.NoError(t, err)

	// While firstSync has not completed, GET /v1/auth reports login_pending.
	rec := doJSONWithHost(t, e, http.MethodGet, "/v1/auth", "", "", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var st api.AuthStatusResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &st))
	assert.False(t, st.Authorized)
	require.NotNil(t, st.Login)
	assert.Equal(t, id, st.Login.AccountId)
	assert.Equal(t, "Mid-Login Laptop", recordedLoginDeviceName(identity.Dir))

	// Restart before firstSync completes; reopening without DeviceName restores the persisted name.
	d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
	close(unblockSync)
	identity2 := d.identityForAccountID(context.Background(), id)
	eng, err := d.bootAccount(identity2, fileCredential(d.cfg, identity2.WalletPath, walletSeed{}))
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return d.accountID() == id
	}, 5*time.Second, 20*time.Millisecond)
	require.Eventually(t, func() bool {
		devices, err := eng.sdk.Spaces().ListDevices(context.Background())
		if err != nil {
			return false
		}
		for _, dev := range devices {
			if dev.PeerId == eng.sdk.PeerId() && dev.Name == "Mid-Login Laptop" {
				return true
			}
		}
		return false
	}, 5*time.Second, 50*time.Millisecond)
}

func TestAuthAccountKey_FailedFirstLoginCleansNewDir(t *testing.T) {
	d := newOfflineUnauthorizedDeps(t)
	d.cfg.Network.Nodeconf = "not: [valid yaml"
	e := buildEcho(d)

	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)
	seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])

	rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
	require.GreaterOrEqual(t, rec.Code, 400)
	_, statErr := os.Stat(config.AccountDir(d.root, id))
	assert.True(t, os.IsNotExist(statErr), "failed first login must not leave an empty account dir")
}

func TestAuth_PreExistingDirPreservedOnFailedBootPinMismatchAndCancelledBoot(t *testing.T) {
	t.Run("failed_boot_keeps_preexisting_dir_and_files", func(t *testing.T) {
		d := newOfflineUnauthorizedDeps(t)
		d.cfg.Network.Nodeconf = "not: [valid yaml"
		e := buildEcho(d)

		m, err := auth.GenerateMnemonic()
		require.NoError(t, err)
		id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
		require.NoError(t, err)
		dir := config.AccountDir(d.root, id)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		sentinel := filepath.Join(dir, "keep.txt")
		require.NoError(t, os.WriteFile(sentinel, []byte("preserve"), 0o600))

		seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])
		rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
		require.GreaterOrEqual(t, rec.Code, 400)

		got, err := os.ReadFile(sentinel)
		require.NoError(t, err)
		assert.Equal(t, "preserve", string(got))
	})

	t.Run("network_pin_mismatch_keeps_dir_and_pin", func(t *testing.T) {
		d := newOfflineUnauthorizedDeps(t)
		e := buildEcho(d)

		m, err := auth.GenerateMnemonic()
		require.NoError(t, err)
		id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
		require.NoError(t, err)
		dir := config.AccountDir(d.root, id)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		pinPath := filepath.Join(dir, "network.json")
		require.NoError(t, os.WriteFile(pinPath, []byte(`{"version":1,"networkId":"N_FOREIGN_NET"}`), 0o600))

		seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])
		rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		assert.Equal(t, "auth.network_mismatch", errCode(t, rec.Body.Bytes()))

		gotPin, err := os.ReadFile(pinPath)
		require.NoError(t, err)
		assert.Contains(t, string(gotPin), "N_FOREIGN_NET")
	})

	t.Run("cancelled_seed_boot_removes_created_wallet_keeps_preexisting_files", func(t *testing.T) {
		d := newOfflineUnauthorizedDeps(t)
		m, err := auth.GenerateMnemonic()
		require.NoError(t, err)
		id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
		require.NoError(t, err)
		dir := config.AccountDir(d.root, id)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		sentinel := filepath.Join(dir, "keep.txt")
		require.NoError(t, os.WriteFile(sentinel, []byte("keep-me"), 0o600))

		seedCopy := append([]byte(nil), raw[:ed25519.SeedSize]...)
		identity, open, _ := d.credentialForSeed(context.Background(), id, seedCopy, raw)
		_, err = d.bootAccountWithCommit(context.Background(), identity, open, bootCommitHooks{
			prePublish: func(*engine) error { return context.Canceled },
		})
		require.ErrorIs(t, err, context.Canceled)

		_, walletErr := os.Stat(identity.WalletPath)
		assert.True(t, os.IsNotExist(walletErr), "aborted boot must remove wallet.key it created")
		got, err := os.ReadFile(sentinel)
		require.NoError(t, err)
		assert.Equal(t, "keep-me", string(got))
	})
}

func TestAuth_CompanionEmptyFieldsAndDuplicateNull(t *testing.T) {
	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	wantID, _, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)

	// Companion empty string ignored when one non-empty credential is supplied.
	d1 := newOfflineUnauthorizedDeps(t)
	e1 := buildEcho(d1)
	rec := doJSONWithHost(t, e1, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`","accountKey":""}`, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp api.AuthResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, wantID, resp.AccountId)

	// Companion empty string with missing accountId reaches 404 auth.account_not_found.
	d2 := newOfflineUnauthorizedDeps(t)
	e2 := buildEcho(d2)
	rec = doJSONWithHost(t, e2, http.MethodPost, "/v1/auth", "", `{"mnemonic":"","accountId":"A_NO_SUCH_LOCAL"}`, nil)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.Equal(t, "auth.account_not_found", errCode(t, rec.Body.Bytes()))

	// Duplicate key whose final value is null behaves as absent (mints a fresh account).
	d3 := newOfflineUnauthorizedDeps(t)
	e3 := buildEcho(d3)
	rec = doJSONWithHost(t, e3, http.MethodPost, "/v1/auth", "", `{"mnemonic":"","mnemonic":null}`, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var minted api.AuthResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &minted))
	assert.NotEmpty(t, minted.Mnemonic)
}

func TestAuth_SyncRunningStandaloneWalletRepairCacheShutdownAndErrors(t *testing.T) {
	d := newOfflineUnauthorizedDeps(t)
	e := buildEcho(d)

	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	otherM, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)
	seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])

	// Boot standalone with seed-only accountKey.
	rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Eventually(t, func() bool { return d.accountID() == id }, 5*time.Second, 20*time.Millisecond)
	origPeer := d.eng.sdk.PeerId()
	walletPath := config.WalletPath(d.cfg, config.AccountDir(d.root, id))

	// Missing wallet.key + wrong mnemonic restores walletRaw (seed-only) and returns 403/409.
	require.NoError(t, os.Remove(walletPath))
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+otherM+`"}`, nil)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	// Missing wallet.key + matching mnemonic upgrades and preserves peerId.
	require.NoError(t, os.WriteFile(walletPath, []byte(`{"accountSeed":`), 0o600))
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var upResp api.AuthResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &upResp))
	assert.True(t, upResp.AlreadyAuthorized)
	assert.Equal(t, origPeer, d.eng.sdk.PeerId())
	upgradedBytes, err := os.ReadFile(walletPath)
	require.NoError(t, err)
	assert.Contains(t, string(upgradedBytes), `"mnemonic"`)

	// Repeat matching mnemonic uses cached upgradedWallet without re-deriving.
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	// Foreign valid JSON on disk must never be overwritten when re-posting matching mnemonic.
	foreignJSON := `{"foreign":true}`
	require.NoError(t, os.WriteFile(walletPath, []byte(foreignJSON), 0o600))
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
	require.GreaterOrEqual(t, rec.Code, 400, rec.Body.String())
	stillForeign, err := os.ReadFile(walletPath)
	require.NoError(t, err)
	assert.Equal(t, foreignJSON, string(stillForeign))

	// Permission failure writing wallet returns path-free 500 internal.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		require.NoError(t, os.WriteFile(walletPath, []byte(`{"truncated":`), 0o600))
		require.NoError(t, os.Chmod(walletPath, 0o400))
		t.Cleanup(func() { _ = os.Chmod(walletPath, 0o600) })
		rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
		require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
		assert.Equal(t, "internal", errCode(t, rec.Body.Bytes()))
		assert.NotContains(t, rec.Body.String(), walletPath)
		require.NoError(t, os.Chmod(walletPath, 0o600))
	}

	// Shutting down server returns 503 server.shutting_down on POST /v1/auth.
	d.beginShutdown()
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	assert.Equal(t, "server.shutting_down", errCode(t, rec.Body.Bytes()))
}

func TestAuth_LoginDeviceNameSanitizedAndClearedAfterRegistration(t *testing.T) {
	d := newOfflineUnauthorizedDeps(t)
	unblock := make(chan struct{})
	d.firstSync = func(ctx context.Context, _ *anysyncsdk.SDK) error {
		select {
		case <-unblock:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)
	seed := append([]byte(nil), raw[:ed25519.SeedSize]...)

	identity, open, _ := d.credentialForSeed(context.Background(), id, seed, raw)
	identity.DeviceName = "Desk\x00\u202e \nBox"
	open = loginCredential(identity.Dir, identity.keyPath(), open)
	eng, err := d.bootAccount(identity, open)
	require.NoError(t, err)

	// While pending, login.json holds the sanitized deviceName.
	assert.Equal(t, "Desk Box", recordedLoginDeviceName(identity.Dir))

	// Unblock firstSync; once registerDevice finishes, device appears in registry and login.json clears deviceName.
	close(unblock)
	require.Eventually(t, func() bool {
		devices, err := eng.sdk.Spaces().ListDevices(context.Background())
		if err != nil {
			return false
		}
		for _, dev := range devices {
			if dev.PeerId == eng.sdk.PeerId() && dev.Name == "Desk Box" {
				return true
			}
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)
	require.Eventually(t, func() bool {
		return recordedLoginDeviceName(identity.Dir) == ""
	}, 5*time.Second, 25*time.Millisecond)
}
