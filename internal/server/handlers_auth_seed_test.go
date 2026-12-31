package server

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	anysyncsdk "github.com/anyproto/any-sync-sdk"
	"github.com/anyproto/any-sync-sdk/auth"
	"github.com/anyproto/any-sync/app/logger"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tmc/go-iroh/relayserver"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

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
		{"/v1/auth", `{"ACCOUNTKEY":""}`, "request.invalid_field"},
		{"/v1/auth", `{"mnemonic":""}`, "request.invalid_field"},
		{"/v1/auth", `{"Mnemonic":""}`, "request.invalid_field"},
		{"/v1/auth", `{"accountId":""}`, "request.invalid_field"},
		{"/v1/auth", `{"accountid":""}`, "request.invalid_field"},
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

	// Companion empty string or null ignored when one non-empty credential is supplied.
	d1 := newOfflineUnauthorizedDeps(t)
	e1 := buildEcho(d1)
	rec := doJSONWithHost(t, e1, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`","accountKey":"","accountId":null,"index":null}`, nil)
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

	// Explicit null or duplicate-to-null credential fields must be rejected, never minting an account.
	for _, managed := range []bool{false, true} {
		for _, body := range []string{
			`{"mnemonic":null}`,
			`{"accountKey":null}`,
			`{"accountId":null}`,
			`{"ACCOUNTKEY":null}`,
			`{"Mnemonic":null}`,
			`{"mnemonic":"","mnemonic":null}`,
			`{"accountKey":"","accountKey":null}`,
			`{"accountKey":null,"accountKey":""}`,
		} {
			d := newOfflineUnauthorizedDeps(t)
			var hdrs map[string]string
			if managed {
				d.cfg.Mode = config.ModeManaged
				d.controlToken = "ctl-null-test"
				hdrs = map[string]string{api.ControlTokenHeader: d.controlToken}
			}
			rec := doJSONWithHost(t, buildEcho(d), http.MethodPost, "/v1/auth", "", body, hdrs)
			require.Equal(t, http.StatusBadRequest, rec.Code, "managed=%v body=%s resp=%s", managed, body, rec.Body.String())
			assert.Equal(t, "request.invalid_field", errCode(t, rec.Body.Bytes()), "managed=%v body=%s", managed, body)
		}
	}
}

func TestAuth_RunningStandaloneWalletUpgradePreservesOnDiskDeviceKey(t *testing.T) {
	d := newOfflineUnauthorizedDeps(t)
	e := buildEcho(d)

	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)
	seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])

	// Boot standalone with seed-only accountKey.
	rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Eventually(t, func() bool { return d.accountID() == id }, 5*time.Second, 20*time.Millisecond)
	walletPath := config.WalletPath(d.cfg, config.AccountDir(d.root, id))

	provBefore, err := auth.NewFileProvider(auth.FileProviderConfig{Path: walletPath})
	require.NoError(t, err)
	devBefore, err := provBefore.DeviceKey(context.Background())
	require.NoError(t, err)

	// Same-account mnemonic post upgrades wallet.key in place while keeping the on-disk device key.
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var upResp api.AuthResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &upResp))
	assert.True(t, upResp.AlreadyAuthorized)

	provAfter, err := auth.NewFileProvider(auth.FileProviderConfig{Path: walletPath})
	require.NoError(t, err)
	devAfter, err := provAfter.DeviceKey(context.Background())
	require.NoError(t, err)
	assert.Equal(t, devBefore, devAfter, "in-place upgrade must preserve on-disk device key")
	assert.Equal(t, m, provAfter.Mnemonic())
}

func TestAuth_RunningStandaloneWalletRefusesMissingCorruptAndForeignFiles(t *testing.T) {
	d := newOfflineUnauthorizedDeps(t)
	e := buildEcho(d)

	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	otherM, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)
	_, otherRaw, err := auth.DeriveAccount(otherM, auth.DefaultAccountIndex)
	require.NoError(t, err)
	seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])

	rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Eventually(t, func() bool { return d.accountID() == id }, 5*time.Second, 20*time.Millisecond)
	walletPath := config.WalletPath(d.cfg, config.AccountDir(d.root, id))

	// Missing wallet.key is refused with an accurate running-wallet message and never silently recreated.
	require.NoError(t, os.Remove(walletPath))
	for _, tc := range []struct {
		body    string
		want    int
		wantSub string
	}{
		{`{"mnemonic":"` + m + `"}`, http.StatusInternalServerError, "running account is missing"},
		{`{"accountKey":"` + seedB64 + `"}`, http.StatusInternalServerError, "running account is missing"},
		{`{"accountId":"` + id + `"}`, http.StatusNotFound, "no local wallet"},
	} {
		rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", tc.body, nil)
		require.Equal(t, tc.want, rec.Code, tc.body+": "+rec.Body.String())
		assert.Contains(t, rec.Body.String(), tc.wantSub, tc.body)
		assert.NotContains(t, rec.Body.String(), "account boot failed", tc.body)
		assert.NotContains(t, rec.Body.String(), walletPath)
		_, statErr := os.Stat(walletPath)
		assert.True(t, errors.Is(statErr, os.ErrNotExist), "missing wallet must not be recreated for %s", tc.body)
	}

	// Plain-text or truncated file is refused with a running-wallet message and left untouched.
	for _, content := range []string{"moved to vault\n", `{"truncated":`, `{"foreign":true}`} {
		require.NoError(t, os.WriteFile(walletPath, []byte(content), 0o600))
		for _, body := range []string{`{"mnemonic":"` + m + `"}`, `{"accountKey":"` + seedB64 + `"}`, `{"accountId":"` + id + `"}`} {
			rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", body, nil)
			require.Equal(t, http.StatusInternalServerError, rec.Code, content+" / "+body+": "+rec.Body.String())
			assert.Contains(t, rec.Body.String(), "unreadable or damaged", content+" / "+body)
			assert.NotContains(t, rec.Body.String(), "account boot failed", content+" / "+body)
			got, readErr := os.ReadFile(walletPath)
			require.NoError(t, readErr)
			assert.Equal(t, content, string(got), "must not overwrite %q on %s", content, body)
		}
	}

	// Another account's wallet on disk is refused with mismatch (including accountId) and never overwritten.
	require.NoError(t, os.Remove(walletPath))
	_, err = auth.NewFileProvider(auth.FileProviderConfig{Path: walletPath, AccountSeed: otherRaw[:ed25519.SeedSize]})
	require.NoError(t, err)
	otherBytes, err := os.ReadFile(walletPath)
	require.NoError(t, err)

	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Equal(t, "auth.account_key_mismatch", errCode(t, rec.Body.Bytes()))
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountId":"`+id+`"}`, nil)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Equal(t, "auth.account_key_mismatch", errCode(t, rec.Body.Bytes()))
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Equal(t, "auth.mnemonic_mismatch", errCode(t, rec.Body.Bytes()))
	gotAfter, err := os.ReadFile(walletPath)
	require.NoError(t, err)
	assert.Equal(t, otherBytes, gotAfter)

	// Shutting down server returns 503 server.shutting_down on POST /v1/auth.
	d.beginShutdown()
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	assert.Equal(t, "server.shutting_down", errCode(t, rec.Body.Bytes()))
}

func TestAuth_RunningStandaloneWalletEnforcesPasskeyAndReadOnlyPermissions(t *testing.T) {
	t.Setenv("ANY_WALLET_PASSKEY", "secret-pass")
	d := newOfflineUnauthorizedDeps(t)
	e := buildEcho(d)

	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)
	seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])

	rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Eventually(t, func() bool { return d.accountID() == id }, 5*time.Second, 20*time.Millisecond)
	walletPath := config.WalletPath(d.cfg, config.AccountDir(d.root, id))

	// Wrong passkey refuses mnemonic upgrade with 400 auth.passkey_required.
	t.Setenv("ANY_WALLET_PASSKEY", "wrong-pass")
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Equal(t, "auth.passkey_required", errCode(t, rec.Body.Bytes()))

	// Read-only wallet file refuses mnemonic upgrade without leaking path.
	t.Setenv("ANY_WALLET_PASSKEY", "secret-pass")
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		require.NoError(t, os.Chmod(walletPath, 0o400))
		t.Cleanup(func() { _ = os.Chmod(walletPath, 0o600) })
		rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
		require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
		assert.Equal(t, "internal", errCode(t, rec.Body.Bytes()))
		assert.NotContains(t, rec.Body.String(), walletPath)
		require.NoError(t, os.Chmod(walletPath, 0o600))
	}

	// Correct passkey upgrades encrypted seed-only wallet in place.
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	prov, err := auth.NewFileProvider(auth.FileProviderConfig{Path: walletPath, Passkey: "secret-pass"})
	require.NoError(t, err)
	assert.Equal(t, m, prov.Mnemonic())
}

func TestAuth_RunningManagedSameAccountSkipsDiskWalletSync(t *testing.T) {
	d := newOfflineUnauthorizedDeps(t)
	d.cfg.Mode = config.ModeManaged
	d.controlToken = "test-control-token"
	e := buildEcho(d)

	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)
	seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])
	hdrs := map[string]string{api.ControlTokenHeader: d.controlToken}

	rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, hdrs)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Eventually(t, func() bool { return d.accountID() == id }, 5*time.Second, 20*time.Millisecond)

	// Same-account mnemonic post in managed mode succeeds without creating wallet.key on disk.
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, hdrs)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	_, err = os.Stat(config.WalletPath(d.cfg, config.AccountDir(d.root, id)))
	assert.True(t, errors.Is(err, os.ErrNotExist), "managed mode must never write wallet.key")

	// During shutdown, same-account POST /v1/auth in managed mode returns 503 server.shutting_down.
	d.beginShutdown()
	rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"mnemonic":"`+m+`"}`, hdrs)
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

func TestBootEngine_PreservesBrokenSymlinksOnFailedBoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}
	for _, entry := range []string{"sdk", "wallet.key", "login.json"} {
		t.Run(entry, func(t *testing.T) {
			d := newOfflineUnauthorizedDeps(t)
			m, err := auth.GenerateMnemonic()
			require.NoError(t, err)
			id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
			require.NoError(t, err)
			dir := config.AccountDir(d.root, id)
			require.NoError(t, os.MkdirAll(dir, 0o700))

			missingTarget := filepath.Join(t.TempDir(), "unmounted", entry)
			linkPath := filepath.Join(dir, entry)
			require.NoError(t, os.Symlink(missingTarget, linkPath))

			identity, open, _ := d.credentialForSeed(context.Background(), id, append([]byte(nil), raw[:ed25519.SeedSize]...), raw)
			_, bootErr := d.bootAccountWithCommit(context.Background(), identity, loginCredential(identity.Dir, identity.keyPath(), open), bootCommitHooks{
				prePublish: func(*engine) error { return context.Canceled },
			})
			require.Error(t, bootErr)

			fi, lstatErr := os.Lstat(linkPath)
			require.NoError(t, lstatErr, "failed boot must not remove broken symlink %s", entry)
			assert.NotZero(t, fi.Mode()&os.ModeSymlink)
		})
	}

	// Non-ErrNotExist stat errors count as pre-existing so cleanup never deletes unreadable paths.
	if os.Geteuid() != 0 {
		noAccess := filepath.Join(t.TempDir(), "locked")
		require.NoError(t, os.Mkdir(noAccess, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(noAccess, "entry"), []byte("x"), 0o600))
		require.NoError(t, os.Chmod(noAccess, 0o000))
		t.Cleanup(func() { _ = os.Chmod(noAccess, 0o700) })
		assert.True(t, pathEntryExists(filepath.Join(noAccess, "entry")), "permission error must be treated as existing")
	}
}

func TestBootEngine_CleansFreshArtifactsOnAbortedBoot(t *testing.T) {
	t.Run("existing_dir_keeps_preexisting_files_and_cleans_fresh_index", func(t *testing.T) {
		d1 := newOfflineUnauthorizedDeps(t)
		d1.cfg.Index.Enabled = true
		d1.cfg.Index.Embedder = "none"
		m1, err := auth.GenerateMnemonic()
		require.NoError(t, err)
		id1, raw1, err := auth.DeriveAccount(m1, auth.DefaultAccountIndex)
		require.NoError(t, err)
		dir1 := config.AccountDir(d1.root, id1)
		require.NoError(t, os.MkdirAll(dir1, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir1, "keep.txt"), []byte("ok"), 0o600))
		_, netID, err := configuredNetwork(d1.cfg.Network)
		require.NoError(t, err)
		require.NoError(t, writeNetworkPin(dir1, netID))

		ident1, open1, _ := d1.credentialForSeed(context.Background(), id1, append([]byte(nil), raw1[:ed25519.SeedSize]...), raw1)
		_, err = d1.bootAccountWithCommit(context.Background(), ident1, loginCredential(ident1.Dir, ident1.keyPath(), open1), bootCommitHooks{
			prePublish: func(*engine) error { return context.Canceled },
		})
		require.ErrorIs(t, err, context.Canceled)
		_, idxErr := os.Lstat(filepath.Join(dir1, "index"))
		assert.True(t, errors.Is(idxErr, os.ErrNotExist), "aborted boot must clean freshly created index/")
		_, pinErr := os.Lstat(networkPinPath(dir1))
		assert.NoError(t, pinErr, "pre-existing network.json must survive aborted boot")
		keepBytes, err := os.ReadFile(filepath.Join(dir1, "keep.txt"))
		require.NoError(t, err)
		assert.Equal(t, "ok", string(keepBytes))
	})

	t.Run("existing_device_key_and_index_survive_aborted_boot", func(t *testing.T) {
		d := newOfflineUnauthorizedDeps(t)
		d.cfg.Mode = config.ModeManaged
		d.cfg.Index.Enabled = true
		d.cfg.Index.Embedder = "none"
		m, err := auth.GenerateMnemonic()
		require.NoError(t, err)
		id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
		require.NoError(t, err)
		dir := config.AccountDir(d.root, id)
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "index"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "index", "keep"), []byte("idx"), 0o600))
		_, _, err = loadOrCreateDeviceKey(context.Background(), dir)
		require.NoError(t, err)
		devBytes, err := os.ReadFile(deviceKeyPath(dir))
		require.NoError(t, err)

		ident, open, _ := d.credentialForSeed(context.Background(), id, append([]byte(nil), raw[:ed25519.SeedSize]...), raw)
		_, err = d.bootAccountWithCommit(context.Background(), ident, loginCredential(ident.Dir, ident.keyPath(), open), bootCommitHooks{
			prePublish: func(*engine) error { return context.Canceled },
		})
		require.ErrorIs(t, err, context.Canceled)
		gotDev, err := os.ReadFile(deviceKeyPath(dir))
		require.NoError(t, err)
		assert.Equal(t, devBytes, gotDev, "pre-existing device.key must survive aborted boot")
		gotIdx, err := os.ReadFile(filepath.Join(dir, "index", "keep"))
		require.NoError(t, err)
		assert.Equal(t, "idx", string(gotIdx), "pre-existing index/ must survive aborted boot")
	})

	t.Run("new_dir_and_context_cancel_clean_up_orphan_dir", func(t *testing.T) {
		d2 := newOfflineUnauthorizedDeps(t)
		m2, err := auth.GenerateMnemonic()
		require.NoError(t, err)
		id2, raw2, err := auth.DeriveAccount(m2, auth.DefaultAccountIndex)
		require.NoError(t, err)
		bootCtx, cancelBoot := context.WithCancel(context.Background())
		ident2, open2, _ := d2.credentialForSeed(bootCtx, id2, append([]byte(nil), raw2[:ed25519.SeedSize]...), raw2)
		wrappedOpen := func(ctx context.Context) (auth.Provider, bool, error) {
			p, created, err := loginCredential(ident2.Dir, ident2.keyPath(), open2)(ctx)
			cancelBoot()
			return p, created, err
		}
		_, err = d2.bootAccountWithCommit(bootCtx, ident2, wrappedOpen, bootCommitHooks{})
		require.ErrorIs(t, err, context.Canceled)
		_, dirErr := os.Lstat(ident2.Dir)
		assert.True(t, errors.Is(dirErr, os.ErrNotExist), "context-cancelled first login must remove orphan dir with lock/pid files")
	})

	t.Run("aborted_boot_does_not_overwrite_existing_login_device_name", func(t *testing.T) {
		d := newOfflineUnauthorizedDeps(t)
		m, err := auth.GenerateMnemonic()
		require.NoError(t, err)
		id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
		require.NoError(t, err)
		dir := config.AccountDir(d.root, id)
		require.NoError(t, MarkLoginPending(dir, config.WalletPath(d.cfg, dir)))

		identity, open, _ := d.credentialForSeed(context.Background(), id, append([]byte(nil), raw[:ed25519.SeedSize]...), raw)
		identity.DeviceName = "Aborted Device"
		_, err = d.bootAccountWithCommit(context.Background(), identity, loginCredential(identity.Dir, identity.keyPath(), open), bootCommitHooks{
			prePublish: func(*engine) error { return context.Canceled },
		})
		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, recordedLoginDeviceName(dir), "aborted boot must not mutate existing login.json")
	})
}

func TestAuth_DirectoryAtWalletPathFailsWithoutBlocking(t *testing.T) {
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
			require.NoError(t, os.Mkdir(wp, 0o700))

			rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
			assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
			assert.NotContains(t, rec.Body.String(), d.root)
		})
	}
}

func TestAuth_TrailingGarbageAfterEmptyCredentialDoesNotMint(t *testing.T) {
	for _, body := range []string{`{"mnemonic":""}xx`, `{"accountKey":""}xx`, `{"accountId":""}xx`} {
		t.Run(body, func(t *testing.T) {
			d := newOfflineUnauthorizedDeps(t)
			e := buildEcho(d)
			rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", body, nil)
			assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			assert.Empty(t, d.accountID())
			dirs, err := filepath.Glob(filepath.Join(d.root, "A*"))
			require.NoError(t, err)
			assert.Empty(t, dirs)
		})
	}
}

func TestAuth_SyncRunningAccountRefusesShutdownTeardown(t *testing.T) {
	for _, managed := range []bool{false, true} {
		name := "standalone"
		if managed {
			name = "managed"
		}
		t.Run(name, func(t *testing.T) {
			d := newOfflineUnauthorizedDeps(t)
			if managed {
				d.cfg.Mode = config.ModeManaged
				d.controlToken = "test-control-token"
			}
			m, err := auth.GenerateMnemonic()
			require.NoError(t, err)
			id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
			require.NoError(t, err)
			seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])

			e := buildEcho(d)
			hdrs := map[string]string{}
			if managed {
				hdrs[api.ControlTokenHeader] = d.controlToken
			}
			rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, hdrs)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			d.beginShutdown()
			handled, err := d.syncRunningAccount(context.Background(), id, parsedAuthRequest{accountId: id, target: id})
			assert.False(t, handled)
			assert.ErrorIs(t, err, errServerShuttingDown)

			// Same-account POST during shutdown must return 503, never a false 200.
			rec = doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, hdrs)
			assert.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
			assert.Equal(t, "server.shutting_down", errCode(t, rec.Body.Bytes()))
		})
	}

	t.Run("standalone_concurrent_teardown_reports_unhandled", func(t *testing.T) {
		d := newOfflineUnauthorizedDeps(t)
		m, err := auth.GenerateMnemonic()
		require.NoError(t, err)
		id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
		require.NoError(t, err)
		seedB64 := base64.StdEncoding.EncodeToString(raw[:ed25519.SeedSize])

		e := buildEcho(d)
		rec := doJSONWithHost(t, e, http.MethodPost, "/v1/auth", "", `{"accountKey":"`+seedB64+`"}`, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedDeauthorized)
		handled, err := d.syncRunningStandaloneWallet(context.Background(), id, parsedAuthRequest{accountId: id, target: id})
		assert.False(t, handled)
		assert.NoError(t, err)
	})
}

type postBootCancelCtx struct {
	context.Context
	err   error
	calls int
}

func (c *postBootCancelCtx) Err() error {
	pc, _, _, ok := runtime.Caller(1)
	if ok && strings.HasSuffix(runtime.FuncForPC(pc).Name(), "bootAccountLockedWithCommit") {
		c.calls++
		if c.calls > 1 {
			return c.err
		}
	}
	return nil
}

func TestBootEngine_AbortCleansOrphanDirAndArtifacts(t *testing.T) {
	t.Run("post_boot_cancel_skips_pre_publish_and_cleans_orphan_dir", func(t *testing.T) {
		d := newOfflineUnauthorizedDeps(t)
		m, err := auth.GenerateMnemonic()
		require.NoError(t, err)
		id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
		require.NoError(t, err)

		identity, open, _ := d.credentialForSeed(context.Background(), id, slices.Clone(raw[:ed25519.SeedSize]), raw)
		revBefore, _, _ := d.authWatch.current()
		var preCalled, postCalled int
		_, err = d.bootAccountWithCommit(
			&postBootCancelCtx{Context: context.Background(), err: context.Canceled},
			identity,
			loginCredential(identity.Dir, identity.keyPath(), open),
			bootCommitHooks{
				prePublish:  func(*engine) error { preCalled++; return nil },
				postPublish: func(*engine) { postCalled++ },
			},
		)
		require.ErrorIs(t, err, context.Canceled)
		assert.Zero(t, preCalled, "cancelled post-boot context must skip prePublish")
		assert.Zero(t, postCalled, "cancelled post-boot context must not publish")
		assert.Nil(t, d.eng)
		_, statErr := os.Lstat(identity.Dir)
		assert.True(t, errors.Is(statErr, os.ErrNotExist), "post-boot cancel must remove orphan account dir")
		revAfter, _, _ := d.authWatch.current()
		assert.NotEqual(t, revBefore, revAfter)

		_, openRetry, _ := d.credentialForSeed(context.Background(), id, slices.Clone(raw[:ed25519.SeedSize]), raw)
		_, err = d.bootAccount(identity, openRetry)
		require.NoError(t, err, "aborted post-boot must release account dir for retry")
	})

	t.Run("pre_publish_cancel_removes_orphan_dir", func(t *testing.T) {
		d := newOfflineUnauthorizedDeps(t)
		m, err := auth.GenerateMnemonic()
		require.NoError(t, err)
		id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
		require.NoError(t, err)

		identity, open, _ := d.credentialForSeed(context.Background(), id, append([]byte(nil), raw[:ed25519.SeedSize]...), raw)
		_, err = d.bootAccountWithCommit(context.Background(), identity, loginCredential(identity.Dir, identity.keyPath(), open), bootCommitHooks{
			prePublish: func(*engine) error { return context.Canceled },
		})
		require.ErrorIs(t, err, context.Canceled)
		_, statErr := os.Lstat(identity.Dir)
		assert.True(t, errors.Is(statErr, os.ErrNotExist), "prePublish cancellation must remove orphan account dir")
	})

	t.Run("mid_boot_cancel_removes_orphan_dir", func(t *testing.T) {
		d := newOfflineUnauthorizedDeps(t)
		m, err := auth.GenerateMnemonic()
		require.NoError(t, err)
		id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
		require.NoError(t, err)

		bootCtx, cancelBoot := context.WithCancel(context.Background())
		d.onDeviceState = func(*anysyncsdk.SDK, anysyncsdk.DeviceState, bool) {
			cancelBoot()
		}
		d.deviceStateSet = true

		identity, open, _ := d.credentialForSeed(bootCtx, id, append([]byte(nil), raw[:ed25519.SeedSize]...), raw)
		_, err = d.bootAccountWithCommit(bootCtx, identity, loginCredential(identity.Dir, identity.keyPath(), open), bootCommitHooks{})
		require.ErrorIs(t, err, context.Canceled)
		_, statErr := os.Lstat(identity.Dir)
		assert.True(t, errors.Is(statErr, os.ErrNotExist), "mid-boot context cancellation must remove orphan account dir")
	})

	t.Run("post_release_windows_helper_preserves_winner_pid", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "acct")
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.WriteFile(config.LockPath(dir), nil, 0o600))
		require.NoError(t, os.WriteFile(config.PIDPath(dir), []byte("99999"), 0o600))

		removeDirAfterReleaseWindows(dir)
		_, pidErr := os.Stat(config.PIDPath(dir))
		assert.NoError(t, pidErr, "post-release Windows cleanup must not remove a live holder's server.pid")
		_, lockErr := os.Stat(config.LockPath(dir))
		assert.NoError(t, lockErr, "post-release Windows cleanup must not remove server.lock when server.pid is present")

		require.NoError(t, os.Remove(config.PIDPath(dir)))
		removeDirAfterReleaseWindows(dir)
		_, dirErr := os.Lstat(dir)
		assert.True(t, errors.Is(dirErr, os.ErrNotExist), "post-release Windows cleanup removes orphan dir once only server.lock remains")
	})

	t.Run("unix_cleanup_removes_lock_before_release_and_post_release_is_noop", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Unix unlinks server.lock while the lock is held")
		}
		dir := filepath.Join(t.TempDir(), "acct")
		lock, err := Acquire(dir)
		require.NoError(t, err)

		artifacts := bootArtifacts{
			dir:               dir,
			removeDir:         true,
			walletExisted:     true,
			deviceKeyExisted:  true,
			loginStateExisted: true,
			networkPinExisted: true,
			sdkDirExisted:     true,
			indexDirExisted:   true,
		}
		artifacts.cleanup()
		_, statErr := os.Lstat(dir)
		assert.True(t, errors.Is(statErr, os.ErrNotExist), "Unix cleanup must remove orphan dir before lock.Release")
		require.NoError(t, lock.Release())

		// A fresh lock acquired after Release must never be touched by cleanupPostRelease on Unix.
		winner, err := Acquire(dir)
		require.NoError(t, err)
		defer func() { _ = winner.Release() }()
		artifacts.cleanupPostRelease()
		_, lockErr := os.Stat(config.LockPath(dir))
		assert.NoError(t, lockErr, "cleanupPostRelease must be a no-op on Unix")
		_, pidErr := os.Stat(config.PIDPath(dir))
		assert.NoError(t, pidErr, "cleanupPostRelease must not disturb winner server.pid on Unix")

		// Even a bare server.lock before server.pid is written must stay untouched on Unix.
		bareDir := filepath.Join(t.TempDir(), "bare")
		require.NoError(t, os.MkdirAll(bareDir, 0o700))
		require.NoError(t, os.WriteFile(config.LockPath(bareDir), nil, 0o600))
		bootArtifacts{dir: bareDir, removeDir: true}.cleanupPostRelease()
		_, bareLockErr := os.Stat(config.LockPath(bareDir))
		assert.NoError(t, bareLockErr, "cleanupPostRelease must leave bare server.lock untouched on Unix")
	})
}

func TestPair_BootRelayWarningsLoggedOnceAtBoot(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	const secret = "S3cr3tRelayPW"
	for _, tc := range []struct {
		name     string
		relays   []string
		wantWarn string
	}{
		{
			name:   "all_usable_no_warning",
			relays: []string{relaySrv.URL},
		},
		{
			name:     "mixed_skipped_logs_once",
			relays:   []string{relaySrv.URL, "http://user:" + secret + "@127.0.0.1:1"},
			wantWarn: pairSkippedRelaysWarn,
		},
		{
			name:     "filtered_only_logs_once",
			relays:   []string{"http://user:" + secret + "@127.0.0.1:1", "http://127.0.0.1:1?tok=" + secret},
			wantWarn: pairFilteredRelaysWarn,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core, logs := observer.New(zapcore.WarnLevel)
			prev := pairLog
			pairLog = logger.CtxLogger{Logger: zap.New(core)}
			t.Cleanup(func() { pairLog = prev })

			cfg := config.Defaults()
			cfg.DataDir = t.TempDir()
			cfg.Listen.Addr = "127.0.0.1:0"
			cfg.Network.Nodeconf = string(config.NodeconfPlaceholder())
			cfg.Index.Enabled = false
			cfg.P2P.Global.RelayUrls = tc.relays
			cfg.P2P.Global.InsecureRelay = true

			ctx, cancel := context.WithCancel(context.Background())
			ready := make(chan string, 1)
			runErr := make(chan error, 1)
			go func() {
				runErr <- RunWith(ctx, cfg, RunOptions{Ready: func(addr string) { ready <- addr }})
			}()
			var addr string
			select {
			case addr = <-ready:
			case err := <-runErr:
				require.NoError(t, err)
			case <-time.After(10 * time.Second):
				cancel()
				require.FailNow(t, "RunWith did not bind")
			}

			bootCount := logs.Len()
			if tc.wantWarn == "" {
				assert.Zero(t, bootCount)
			} else {
				require.Equal(t, 1, bootCount)
				assert.Equal(t, tc.wantWarn, logs.All()[0].Message)
				assert.NotContains(t, logs.All()[0].Message, secret)
			}

			// Pairing HTTP calls must not emit additional per-request warnings.
			resp, err := http.Post("http://"+addr+"/v1/auth/pair", "application/json", strings.NewReader(`{"mode":"display"}`))
			require.NoError(t, err)
			_ = resp.Body.Close()
			assert.Equal(t, bootCount, logs.Len(), "relay warning must be logged once at boot, not per request")

			cancel()
			require.NoError(t, <-runErr)
		})
	}
}
