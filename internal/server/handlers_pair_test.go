package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anyproto/any-sync-sdk/auth"
	"github.com/anyproto/any-sync-sdk/pairing"
	"github.com/anyproto/any-sync/app/logger"
	"github.com/anyproto/any-sync/util/crypto"
	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
	"github.com/anyproto/any/internal/config"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tmc/go-iroh/relayserver"
)

func newPairTestDeps(t *testing.T, relayURL string, managed bool) *deps {
	t.Helper()
	d := newOfflineUnauthorizedDeps(t)
	if relayURL != "" {
		d.cfg.P2P.Enabled = nil
		d.cfg.P2P.LocalDiscovery = new(false)
		d.cfg.P2P.Global.RelayUrls = []string{relayURL}
		d.cfg.P2P.Global.InsecureRelay = true
		d.cfg.P2P.Global.Enabled = new(false) // pairing works without permanent global P2P
	}
	if managed {
		d.cfg.Mode = config.ModeManaged
		d.controlToken = "ctl-secret"
	}
	t.Cleanup(func() {
		d.beginShutdown()
		d.stopPairing()
		d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
	})
	return d
}

func bootTestAccount(t *testing.T, d *deps) string {
	t.Helper()
	m, err := auth.GenerateMnemonic()
	require.NoError(t, err)
	id, raw, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
	require.NoError(t, err)
	identity, open, _ := d.credentialFor(context.Background(), id, m, raw, auth.DefaultAccountIndex)
	_, err = d.bootAccount(identity, open)
	require.NoError(t, err)
	return id
}

func startPairHTTPServer(t *testing.T, d *deps) (*httptest.Server, *client.Client) {
	t.Helper()
	srv := httptest.NewServer(buildEcho(d))
	t.Cleanup(srv.Close)
	cl := client.New(srv.Listener.Addr().String(), 10*time.Second)
	if d.controlToken != "" {
		cl = cl.WithControlToken(d.controlToken)
	}
	return srv, cl
}

func TestPair_CapabilitiesAndSecurityGuards(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	// Disabled when no relays configured -> Capabilities.Pair == false and 409 pair.disabled.
	dOff := newPairTestDeps(t, "", false)
	eOff := buildEcho(dOff)

	rec := doJSONWithHost(t, eOff, http.MethodGet, "/v1/auth", "", "", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var st api.AuthStatusResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &st))
	assert.False(t, st.Capabilities.Pair)

	rec = doJSONWithHost(t, eOff, http.MethodPost, "/v1/auth/pair", "", `{"mode":"display"}`, nil)
	require.Equal(t, http.StatusConflict, rec.Code)
	assert.Equal(t, "pair.disabled", errCode(t, rec.Body.Bytes()))

	// Enabled when relays configured -> Capabilities.Pair == true.
	dOn := newPairTestDeps(t, relaySrv.URL, false)
	eOn := buildEcho(dOn)
	rec = doJSONWithHost(t, eOn, http.MethodGet, "/v1/auth", "", "", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &st))
	assert.True(t, st.Capabilities.Pair)

	// Unconditional requireLocalHost on every joiner route even with RequireTokens=false.
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/auth/pair", `{"mode":"display"}`},
		{http.MethodGet, "/v1/auth/pair/missing", ""},
		{http.MethodGet, "/v1/auth/pair/missing/subscribe", ""},
		{http.MethodPost, "/v1/auth/pair/missing/code", `{"code":"123456"}`},
		{http.MethodPost, "/v1/auth/pair/missing/confirm", ""},
		{http.MethodPost, "/v1/auth/pair/missing/claim", ""},
		{http.MethodDelete, "/v1/auth/pair/missing", ""},
	} {
		rec := doJSONWithHost(t, eOn, tc.method, tc.path, "evil.example", tc.body, nil)
		require.Equal(t, http.StatusForbidden, rec.Code, tc.method+" "+tc.path)
		assert.Equal(t, "request.foreign_host", errCode(t, rec.Body.Bytes()), tc.method+" "+tc.path)
	}

	// Non-owner app token rejected on accessControl pairing routes.
	appTok := dOn.tokens.issue(&apiToken{})
	rec = doJSONWithHost(t, eOn, http.MethodPost, "/v1/auth/pair", "", `{"mode":"display"}`,
		map[string]string{echo.HeaderAuthorization: "Bearer " + appTok})
	require.Equal(t, http.StatusForbidden, rec.Code)
	assert.Equal(t, "token.forbidden", errCode(t, rec.Body.Bytes()))

	// Holder routes require open account (401 auth.required while unauthorized).
	rec = doJSONWithHost(t, eOn, http.MethodPost, "/v1/devices/pair", "", `{"mode":"display"}`, nil)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, "auth.required", errCode(t, rec.Body.Bytes()))

	// Once authorized, holder routes enforce requireLocalHost and managed control token.
	dHolder := newPairTestDeps(t, relaySrv.URL, true)
	bootTestAccount(t, dHolder)
	eHolder := buildEcho(dHolder)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/devices/pair", `{"mode":"display"}`},
		{http.MethodGet, "/v1/devices/pair/missing", ""},
		{http.MethodGet, "/v1/devices/pair/missing/subscribe", ""},
		{http.MethodPost, "/v1/devices/pair/missing/confirm", ""},
		{http.MethodDelete, "/v1/devices/pair/missing", ""},
	} {
		// Missing control token -> 403 control.forbidden.
		rec := doJSONWithHost(t, eHolder, tc.method, tc.path, "", tc.body, nil)
		require.Equal(t, http.StatusForbidden, rec.Code, tc.method+" "+tc.path)
		assert.Equal(t, "control.forbidden", errCode(t, rec.Body.Bytes()), tc.method+" "+tc.path)

		// Foreign Host even with valid control token -> 403 request.foreign_host.
		rec = doJSONWithHost(t, eHolder, tc.method, tc.path, "evil.example", tc.body,
			map[string]string{api.ControlTokenHeader: dHolder.controlToken})
		require.Equal(t, http.StatusForbidden, rec.Code, tc.method+" "+tc.path)
		assert.Equal(t, "request.foreign_host", errCode(t, rec.Body.Bytes()), tc.method+" "+tc.path)
	}
}

func TestPair_StandaloneBothDirectionsSSEAndAutoBoot(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	for _, joinerDisplays := range []bool{true, false} {
		name := "holder_displays_joiner_scans"
		if joinerDisplays {
			name = "joiner_displays_holder_scans"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()

			dHolder := newPairTestDeps(t, relaySrv.URL, false)
			wantAccount := bootTestAccount(t, dHolder)
			_, clHolder := startPairHTTPServer(t, dHolder)

			dJoiner := newPairTestDeps(t, relaySrv.URL, false)
			_, clJoiner := startPairHTTPServer(t, dJoiner)

			var (
				jStart *api.PairStartResponse
				hStart *api.PairStartResponse
				err    error
			)
			if joinerDisplays {
				jStart, err = clJoiner.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "display", DeviceName: "Paired Box"})
				require.NoError(t, err)
				require.NotEmpty(t, jStart.Payload)

				hStart, err = clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "scan", Payload: jStart.Payload})
				require.NoError(t, err)
				assert.Empty(t, hStart.Payload)
			} else {
				hStart, err = clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
				require.NoError(t, err)
				require.NotEmpty(t, hStart.Payload)

				jStart, err = clJoiner.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "scan", Payload: hStart.Payload, DeviceName: "Paired Box"})
				require.NoError(t, err)
				assert.Empty(t, jStart.Payload)
			}

			// Subscribe to both SSE streams and verify secrets (payload, code) never appear on SSE.
			var (
				jFrames  []api.AuthPairSnapshot
				hFrames  []api.DevicePairSnapshot
				jClose   string
				hClose   string
				framesMu sync.Mutex
				sseWG    sync.WaitGroup
			)
			sseWG.Add(2)
			go func() {
				defer sseWG.Done()
				_ = clJoiner.StreamAuthPairSubscribe(ctx, jStart.PairingId, func(f client.SSEFrame) error {
					switch f.Event {
					case "snapshot":
						var snap api.AuthPairSnapshot
						require.NoError(t, json.Unmarshal(f.Data, &snap))
						assert.Empty(t, snap.Payload, "joiner SSE must never emit payload")
						framesMu.Lock()
						jFrames = append(jFrames, snap)
						framesMu.Unlock()
					case "closed":
						var cl api.SubscribeClosed
						require.NoError(t, json.Unmarshal(f.Data, &cl))
						framesMu.Lock()
						jClose = cl.Reason
						framesMu.Unlock()
					}
					return nil
				})
			}()
			go func() {
				defer sseWG.Done()
				_ = clHolder.StreamDevicePairSubscribe(ctx, hStart.PairingId, func(f client.SSEFrame) error {
					switch f.Event {
					case "snapshot":
						var snap api.DevicePairSnapshot
						require.NoError(t, json.Unmarshal(f.Data, &snap))
						assert.Empty(t, snap.Payload, "holder SSE must never emit payload")
						assert.Empty(t, snap.Code, "holder SSE must never emit verification code")
						framesMu.Lock()
						hFrames = append(hFrames, snap)
						framesMu.Unlock()
					case "closed":
						var cl api.SubscribeClosed
						require.NoError(t, json.Unmarshal(f.Data, &cl))
						framesMu.Lock()
						hClose = cl.Reason
						framesMu.Unlock()
					}
					return nil
				})
			}()

			// Wait for holder awaiting_approval and approve.
			require.Eventually(t, func() bool {
				snap, err := clHolder.DevicePairGet(ctx, hStart.PairingId)
				return err == nil && snap.State == string(pairing.HolderStateAwaitingApproval)
			}, 5*time.Second, 20*time.Millisecond)

			confirmResp, err := clHolder.DevicePairConfirm(ctx, hStart.PairingId)
			require.NoError(t, err)
			require.Len(t, confirmResp.Code, 6)

			// Wait for joiner awaiting_code and submit code.
			require.Eventually(t, func() bool {
				snap, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
				return err == nil && snap.State == string(pairing.JoinerStateAwaitingCode)
			}, 5*time.Second, 20*time.Millisecond)
			require.NoError(t, clJoiner.AuthPairSubmitCode(ctx, jStart.PairingId, confirmResp.Code))

			// Wait for joiner offered and confirm offer.
			require.Eventually(t, func() bool {
				snap, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
				return err == nil && snap.State == string(pairing.JoinerStateOffered)
			}, 5*time.Second, 20*time.Millisecond)

			// /claim must return 403 auth.not_managed on standalone servers.
			_, claimErr := clJoiner.AuthPairClaim(ctx, jStart.PairingId)
			require.Error(t, claimErr)
			var srvErr *client.ServerError
			require.ErrorAs(t, claimErr, &srvErr)
			assert.Equal(t, http.StatusForbidden, srvErr.Status)
			assert.Equal(t, "auth.not_managed", srvErr.API.Code)

			require.NoError(t, clJoiner.AuthPairConfirm(ctx, jStart.PairingId))

			// Standalone joiner boots automatically and both sides reach completed.
			sseWG.Wait()
			assert.Equal(t, api.SubscribeClosedSessionEnded, jClose)
			assert.Equal(t, api.SubscribeClosedSessionEnded, hClose)

			jFinal, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
			require.NoError(t, err)
			assert.Equal(t, string(pairing.JoinerStateCompleted), jFinal.State)
			assert.Equal(t, wantAccount, jFinal.AccountId)
			assert.NotEmpty(t, jFinal.PeerId)

			hFinal, err := clHolder.DevicePairGet(ctx, hStart.PairingId)
			require.NoError(t, err)
			assert.Equal(t, string(pairing.HolderStateCompleted), hFinal.State)
			assert.Equal(t, jFinal.PeerId, hFinal.PeerId)
			assert.True(t, hFinal.KeySent)

			// Standalone joiner now serves the paired account and rejects a second joiner pair.
			require.Eventually(t, func() bool { return dJoiner.accountID() == wantAccount }, 5*time.Second, 20*time.Millisecond)
			_, secondErr := clJoiner.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "display"})
			require.ErrorAs(t, secondErr, &srvErr)
			assert.Equal(t, http.StatusConflict, srvErr.Status)
			assert.Equal(t, "auth.already_authorized", srvErr.API.Code)
		})
	}
}

func TestPair_ManagedClaimBootAndAlreadyAuthorized(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	runManagedPair := func(t *testing.T, preBootSameAccount bool) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		dHolder := newPairTestDeps(t, relaySrv.URL, true)
		wantAccount := bootTestAccount(t, dHolder)
		_, clHolder := startPairHTTPServer(t, dHolder)

		dJoiner := newPairTestDeps(t, relaySrv.URL, true)
		_, clJoiner := startPairHTTPServer(t, dJoiner)

		hStart, err := clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
		require.NoError(t, err)
		jStart, err := clJoiner.AuthPairStart(ctx, api.AuthPairStartRequest{
			Mode:       "scan",
			Payload:    hStart.Payload,
			DeviceName: "Managed Tablet",
		})
		require.NoError(t, err)

		require.Eventually(t, func() bool {
			snap, err := clHolder.DevicePairGet(ctx, hStart.PairingId)
			return err == nil && snap.State == string(pairing.HolderStateAwaitingApproval)
		}, 5*time.Second, 20*time.Millisecond)
		confirmResp, err := clHolder.DevicePairConfirm(ctx, hStart.PairingId)
		require.NoError(t, err)

		require.Eventually(t, func() bool {
			snap, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
			return err == nil && snap.State == string(pairing.JoinerStateAwaitingCode)
		}, 5*time.Second, 20*time.Millisecond)
		require.NoError(t, clJoiner.AuthPairSubmitCode(ctx, jStart.PairingId, confirmResp.Code))

		require.Eventually(t, func() bool {
			snap, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
			return err == nil && snap.State == string(pairing.JoinerStateOffered)
		}, 5*time.Second, 20*time.Millisecond)
		require.NoError(t, clJoiner.AuthPairConfirm(ctx, jStart.PairingId))

		require.Eventually(t, func() bool {
			snap, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
			return err == nil && snap.State == string(pairing.JoinerStateGranted)
		}, 5*time.Second, 20*time.Millisecond)

		// Managed server stays unauthorized until the host claims and calls POST /v1/auth.
		assert.Empty(t, dJoiner.accountID())

		claimed, err := clJoiner.AuthPairClaim(ctx, jStart.PairingId)
		require.NoError(t, err)
		assert.Equal(t, wantAccount, claimed.AccountId)
		assert.NotEmpty(t, claimed.AccountKey)

		// Second claim returns 409 pair.already_claimed.
		_, err = clJoiner.AuthPairClaim(ctx, jStart.PairingId)
		var srvErr *client.ServerError
		require.ErrorAs(t, err, &srvErr)
		assert.Equal(t, http.StatusConflict, srvErr.Status)
		assert.Equal(t, "pair.already_claimed", srvErr.API.Code)

		if preBootSameAccount {
			// Boot the account BEFORE calling POST /v1/auth so the authorize call hits
			// the alreadyAuthorized path and still completes the pairing session.
			authResp1, err := clJoiner.Authorize(ctx, api.AuthRequest{AccountKey: claimed.AccountKey})
			require.NoError(t, err)
			assert.Equal(t, wantAccount, authResp1.AccountId)
			require.Eventually(t, func() bool { return dJoiner.accountID() == wantAccount }, 5*time.Second, 20*time.Millisecond)

			// Start a second managed pairing to the ALREADY running account and verify
			// POST /v1/auth {accountKey} (alreadyAuthorized=true) triggers notifyAccountBooted.
			hStart2, err := clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
			require.NoError(t, err)
			jStart2, err := clJoiner.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "scan", Payload: hStart2.Payload})
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				snap, err := clHolder.DevicePairGet(ctx, hStart2.PairingId)
				return err == nil && snap.State == string(pairing.HolderStateAwaitingApproval)
			}, 5*time.Second, 20*time.Millisecond)
			c2, err := clHolder.DevicePairConfirm(ctx, hStart2.PairingId)
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				snap, err := clJoiner.AuthPairGet(ctx, jStart2.PairingId)
				return err == nil && snap.State == string(pairing.JoinerStateAwaitingCode)
			}, 5*time.Second, 20*time.Millisecond)
			require.NoError(t, clJoiner.AuthPairSubmitCode(ctx, jStart2.PairingId, c2.Code))
			require.Eventually(t, func() bool {
				snap, err := clJoiner.AuthPairGet(ctx, jStart2.PairingId)
				return err == nil && snap.State == string(pairing.JoinerStateOffered)
			}, 5*time.Second, 20*time.Millisecond)
			require.NoError(t, clJoiner.AuthPairConfirm(ctx, jStart2.PairingId))
			require.Eventually(t, func() bool {
				snap, err := clJoiner.AuthPairGet(ctx, jStart2.PairingId)
				return err == nil && snap.State == string(pairing.JoinerStateGranted)
			}, 5*time.Second, 20*time.Millisecond)
			claimed2, err := clJoiner.AuthPairClaim(ctx, jStart2.PairingId)
			require.NoError(t, err)

			authResp2, err := clJoiner.Authorize(ctx, api.AuthRequest{AccountKey: claimed2.AccountKey})
			require.NoError(t, err)
			assert.True(t, authResp2.AlreadyAuthorized)

			require.Eventually(t, func() bool {
				hSnap, err := clHolder.DevicePairGet(ctx, hStart2.PairingId)
				return err == nil && hSnap.State == string(pairing.HolderStateCompleted)
			}, 5*time.Second, 20*time.Millisecond)
			return
		}

		// Fresh managed boot via POST /v1/auth {accountKey} seeds DeviceName and completes holder.
		authResp, err := clJoiner.Authorize(ctx, api.AuthRequest{AccountKey: claimed.AccountKey})
		require.NoError(t, err)
		assert.Equal(t, wantAccount, authResp.AccountId)
		assert.False(t, authResp.AlreadyAuthorized)

		require.Eventually(t, func() bool {
			hSnap, err := clHolder.DevicePairGet(ctx, hStart.PairingId)
			return err == nil && hSnap.State == string(pairing.HolderStateCompleted) && hSnap.PeerId != ""
		}, 5*time.Second, 20*time.Millisecond)

		require.Eventually(t, func() bool {
			if dJoiner.accountID() != wantAccount {
				return false
			}
			devs, err := dJoiner.sdk.Spaces().ListDevices(ctx)
			if err != nil {
				return false
			}
			for _, dev := range devs {
				if dev.PeerId == dJoiner.sdk.PeerId() && dev.Name == "Managed Tablet" {
					return true
				}
			}
			return false
		}, 5*time.Second, 50*time.Millisecond)
	}

	t.Run("fresh_boot", func(t *testing.T) { runManagedPair(t, false) })
	t.Run("already_authorized_boot", func(t *testing.T) { runManagedPair(t, true) })
}

func TestPair_ErrorsCooldownAndLogoutInvalidation(t *testing.T) {
	relay1 := httptest.NewServer(relayserver.New())
	defer relay1.Close()
	relay2 := httptest.NewServer(relayserver.New())
	defer relay2.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dHolder := newPairTestDeps(t, relay1.URL, true)
	bootTestAccount(t, dHolder)
	_, clHolder := startPairHTTPServer(t, dHolder)

	dJoiner := newPairTestDeps(t, relay1.URL, true)
	_, clJoiner := startPairHTTPServer(t, dJoiner)

	// Start holder display session; concurrent second start fails with 409 pair.busy.
	hStart, err := clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
	require.NoError(t, err)
	_, err = clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
	var srvErr *client.ServerError
	require.ErrorAs(t, err, &srvErr)
	assert.Equal(t, http.StatusConflict, srvErr.Status)
	assert.Equal(t, "pair.busy", srvErr.API.Code)

	// Wrong role: holder scanning a holder token returns 400 pair.wrong_role.
	require.NoError(t, clHolder.DevicePairCancel(ctx, hStart.PairingId))
	hDisp, err := clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
	require.NoError(t, err)
	dHolder2 := newPairTestDeps(t, relay1.URL, true)
	bootTestAccount(t, dHolder2)
	_, clHolder2 := startPairHTTPServer(t, dHolder2)
	_, err = clHolder2.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "scan", Payload: hDisp.Payload})
	require.ErrorAs(t, err, &srvErr)
	assert.Equal(t, http.StatusBadRequest, srvErr.Status)
	assert.Equal(t, "pair.wrong_role", srvErr.API.Code)

	// Unlisted scanner relay returns 400 pair.bad_payload.
	dOtherRelay := newPairTestDeps(t, relay2.URL, true)
	_, clOtherRelay := startPairHTTPServer(t, dOtherRelay)
	_, err = clOtherRelay.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "scan", Payload: hDisp.Payload})
	require.ErrorAs(t, err, &srvErr)
	assert.Equal(t, http.StatusBadRequest, srvErr.Status)
	assert.Equal(t, "pair.bad_payload", srvErr.API.Code)
	require.NoError(t, clHolder.DevicePairCancel(ctx, hDisp.PairingId))

	// 3-strike holder wrong-code cooldown -> 429 pair.cooldown on start (confirm on ended session stays 409).
	var lastFailedID string
	for range pairCooldownStrikes {
		hs, err := clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
		require.NoError(t, err)
		lastFailedID = hs.PairingId
		js, err := clJoiner.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "scan", Payload: hs.Payload})
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			snap, err := clHolder.DevicePairGet(ctx, hs.PairingId)
			return err == nil && snap.State == string(pairing.HolderStateAwaitingApproval)
		}, 5*time.Second, 20*time.Millisecond)
		c, err := clHolder.DevicePairConfirm(ctx, hs.PairingId)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			snap, err := clJoiner.AuthPairGet(ctx, js.PairingId)
			return err == nil && snap.State == string(pairing.JoinerStateAwaitingCode)
		}, 5*time.Second, 20*time.Millisecond)
		badCode := "000000"
		if c.Code == badCode {
			badCode = "000001"
		}
		require.NoError(t, clJoiner.AuthPairSubmitCode(ctx, js.PairingId, badCode))
		require.Eventually(t, func() bool {
			snap, err := clHolder.DevicePairGet(ctx, hs.PairingId)
			return err == nil && snap.State == string(pairing.HolderStateFailed)
		}, 5*time.Second, 20*time.Millisecond)
		require.Eventually(t, func() bool {
			snap, err := clJoiner.AuthPairGet(ctx, js.PairingId)
			return err == nil && snap.State == string(pairing.JoinerStateFailed)
		}, 5*time.Second, 20*time.Millisecond)
	}

	eHolder := buildEcho(dHolder)
	rec := doJSONWithHost(t, eHolder, http.MethodPost, "/v1/devices/pair", "", `{"mode":"display"}`,
		map[string]string{api.ControlTokenHeader: dHolder.controlToken})
	require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
	assert.Equal(t, "pair.cooldown", errCode(t, rec.Body.Bytes()))
	retryAfter, err := strconv.Atoi(rec.Header().Get(echo.HeaderRetryAfter))
	require.NoError(t, err)
	assert.GreaterOrEqual(t, retryAfter, 1)

	confirmRec := doJSONWithHost(t, eHolder, http.MethodPost, "/v1/devices/pair/"+lastFailedID+"/confirm", "", "",
		map[string]string{api.ControlTokenHeader: dHolder.controlToken})
	assert.Equal(t, http.StatusConflict, confirmRec.Code, confirmRec.Body.String())
	assert.Equal(t, "pair.invalid_state", errCode(t, confirmRec.Body.Bytes()))

	// Advance manager clock past cooldown, start a holder session, tear down engine,
	// re-boot, and verify old holder session returns 404 pair.not_found.
	future := time.Now().Add(2 * time.Minute)
	dHolder.pairingMgr().now = func() time.Time { return future }
	hs, err := clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
	require.NoError(t, err)
	dHolder.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedDeauthorized)
	bootTestAccount(t, dHolder)
	_, err = clHolder.DevicePairGet(ctx, hs.PairingId)
	require.ErrorAs(t, err, &srvErr)
	assert.Equal(t, http.StatusNotFound, srvErr.Status)
	assert.Equal(t, "pair.not_found", srvErr.API.Code)
}

type managedClaimSetup struct {
	dHolder    *deps
	dJoiner    *deps
	clHolder   *client.Client
	clJoiner   *client.Client
	deviceName string
}

type managedClaimResult struct {
	claimed *api.AuthPairClaimResponse
	states  *[]string
	mu      *sync.Mutex
	sseDone chan struct{}
	hID     string
	jID     string
}

func driveToManagedClaim(t *testing.T, ctx context.Context, cfg managedClaimSetup) managedClaimResult {
	t.Helper()
	hStart, err := cfg.clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
	require.NoError(t, err)
	jStart, err := cfg.clJoiner.AuthPairStart(ctx, api.AuthPairStartRequest{
		Mode:       "scan",
		Payload:    hStart.Payload,
		DeviceName: cfg.deviceName,
	})
	require.NoError(t, err)

	var (
		states []string
		mu     sync.Mutex
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = cfg.clJoiner.StreamAuthPairSubscribe(ctx, jStart.PairingId, func(f client.SSEFrame) error {
			if f.Event != "snapshot" {
				return nil
			}
			var snap api.AuthPairSnapshot
			if err := json.Unmarshal(f.Data, &snap); err == nil {
				mu.Lock()
				states = append(states, snap.State)
				mu.Unlock()
			}
			return nil
		})
	}()

	require.Eventually(t, func() bool {
		snap, err := cfg.clHolder.DevicePairGet(ctx, hStart.PairingId)
		return err == nil && snap.State == string(pairing.HolderStateAwaitingApproval)
	}, 5*time.Second, 20*time.Millisecond)
	c, err := cfg.clHolder.DevicePairConfirm(ctx, hStart.PairingId)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		snap, err := cfg.clJoiner.AuthPairGet(ctx, jStart.PairingId)
		return err == nil && snap.State == string(pairing.JoinerStateAwaitingCode)
	}, 5*time.Second, 20*time.Millisecond)
	require.NoError(t, cfg.clJoiner.AuthPairSubmitCode(ctx, jStart.PairingId, c.Code))

	require.Eventually(t, func() bool {
		snap, err := cfg.clJoiner.AuthPairGet(ctx, jStart.PairingId)
		return err == nil && snap.State == string(pairing.JoinerStateOffered)
	}, 5*time.Second, 20*time.Millisecond)
	require.NoError(t, cfg.clJoiner.AuthPairConfirm(ctx, jStart.PairingId))

	require.Eventually(t, func() bool {
		snap, err := cfg.clJoiner.AuthPairGet(ctx, jStart.PairingId)
		return err == nil && snap.State == string(pairing.JoinerStateGranted)
	}, 5*time.Second, 20*time.Millisecond)

	clm, err := cfg.clJoiner.AuthPairClaim(ctx, jStart.PairingId)
	require.NoError(t, err)
	return managedClaimResult{
		claimed: clm,
		states:  &states,
		mu:      &mu,
		sseDone: done,
		hID:     hStart.PairingId,
		jID:     jStart.PairingId,
	}
}

func TestPair_ManagedHolderDisconnectAfterClaimCompletesAndExpires(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	t.Run("completes_after_holder_disconnect", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		dHolder := newPairTestDeps(t, relaySrv.URL, true)
		wantAccount := bootTestAccount(t, dHolder)
		_, clHolder := startPairHTTPServer(t, dHolder)

		dJoiner := newPairTestDeps(t, relaySrv.URL, true)
		_, clJoiner := startPairHTTPServer(t, dJoiner)

		res := driveToManagedClaim(t, ctx, managedClaimSetup{
			dHolder:    dHolder,
			dJoiner:    dJoiner,
			clHolder:   clHolder,
			clJoiner:   clJoiner,
			deviceName: "Managed PostDrop",
		})
		require.Equal(t, wantAccount, res.claimed.AccountId)

		// Holder disconnects immediately after grant; underlying SDK joiner sees abort/disconnect.
		require.NoError(t, clHolder.DevicePairCancel(ctx, res.hID))
		hFinal, err := clHolder.DevicePairGet(ctx, res.hID)
		require.NoError(t, err)
		assert.Equal(t, string(pairing.HolderStateFailed), hFinal.State)
		assert.True(t, hFinal.KeySent)
		require.NotNil(t, hFinal.Error)
		assert.Equal(t, "pair.grant_unconfirmed", hFinal.Error.Code)

		// Wait until underlying SDK session reaches failed, then verify server still
		// holds joiner in non-terminal "granted" with claimedDeviceName intact.
		jEntry, err := dJoiner.pairingMgr().getJoiner(res.jID)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			sess := jEntry.sess.Load()
			return sess != nil && sess.Snapshot().State == pairing.JoinerStateFailed
		}, 5*time.Second, 10*time.Millisecond)

		jMid, err := clJoiner.AuthPairGet(ctx, res.jID)
		require.NoError(t, err)
		assert.Equal(t, string(pairing.JoinerStateGranted), jMid.State)
		assert.Nil(t, jMid.Error)
		assert.Equal(t, "Managed PostDrop", dJoiner.claimedPairingDeviceName(wantAccount))

		// Booting the claimed account completes the joiner monotonically.
		authResp, err := clJoiner.Authorize(ctx, api.AuthRequest{AccountKey: res.claimed.AccountKey})
		require.NoError(t, err)
		assert.Equal(t, wantAccount, authResp.AccountId)

		<-res.sseDone
		jFinal, err := clJoiner.AuthPairGet(ctx, res.jID)
		require.NoError(t, err)
		assert.Equal(t, string(pairing.JoinerStateCompleted), jFinal.State)
		assert.Equal(t, wantAccount, jFinal.AccountId)
		assert.NotEmpty(t, jFinal.PeerId)

		res.mu.Lock()
		assert.NotContains(t, *res.states, string(pairing.JoinerStateFailed))
		assert.Equal(t, string(pairing.JoinerStateCompleted), (*res.states)[len(*res.states)-1])
		res.mu.Unlock()
	})

	t.Run("expires_when_claimed_and_never_booted", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		dHolder := newPairTestDeps(t, relaySrv.URL, true)
		bootTestAccount(t, dHolder)
		_, clHolder := startPairHTTPServer(t, dHolder)

		dJoiner := newPairTestDeps(t, relaySrv.URL, true)
		dJoiner.pairingMgr().testTimeouts = pairing.Timeouts{StepTTL: 350 * time.Millisecond, MaxLifetime: 5 * time.Second}
		_, clJoiner := startPairHTTPServer(t, dJoiner)

		res := driveToManagedClaim(t, ctx, managedClaimSetup{
			dHolder:    dHolder,
			dJoiner:    dJoiner,
			clHolder:   clHolder,
			clJoiner:   clJoiner,
			deviceName: "Never Booted",
		})
		require.NoError(t, clHolder.DevicePairCancel(ctx, res.hID))

		// Host never calls POST /v1/auth: claim timer must terminate session as pair.expired.
		select {
		case <-res.sseDone:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "joiner SSE did not terminate on post-claim expiry")
		}

		jFinal, err := clJoiner.AuthPairGet(ctx, res.jID)
		require.NoError(t, err)
		assert.Equal(t, string(pairing.JoinerStateFailed), jFinal.State)
		require.NotNil(t, jFinal.Error)
		assert.Equal(t, "pair.expired", jFinal.Error.Code)

		res.mu.Lock()
		assert.NotContains(t, *res.states, string(pairing.JoinerStateCompleted))
		assert.Equal(t, string(pairing.JoinerStateFailed), (*res.states)[len(*res.states)-1])
		res.mu.Unlock()
	})
}

func TestPair_StandaloneHolderDisconnectDuringBootMonotonic(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dHolder := newPairTestDeps(t, relaySrv.URL, false)
	wantAccount := bootTestAccount(t, dHolder)
	_, clHolder := startPairHTTPServer(t, dHolder)

	dJoiner := newPairTestDeps(t, relaySrv.URL, false)
	_, clJoiner := startPairHTTPServer(t, dJoiner)

	jStart, err := clJoiner.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "display", DeviceName: "Standalone Drop"})
	require.NoError(t, err)
	hStart, err := clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "scan", Payload: jStart.Payload})
	require.NoError(t, err)

	var (
		states []string
		mu     sync.Mutex
	)
	sseDone := make(chan struct{})
	go func() {
		defer close(sseDone)
		_ = clJoiner.StreamAuthPairSubscribe(ctx, jStart.PairingId, func(f client.SSEFrame) error {
			if f.Event != "snapshot" {
				return nil
			}
			var snap api.AuthPairSnapshot
			if err := json.Unmarshal(f.Data, &snap); err == nil {
				mu.Lock()
				states = append(states, snap.State)
				mu.Unlock()
			}
			return nil
		})
	}()

	// Cancel holder the moment holder transitions to granted (racing standalone auto-boot).
	go func() {
		_ = clHolder.StreamDevicePairSubscribe(ctx, hStart.PairingId, func(f client.SSEFrame) error {
			if f.Event != "snapshot" {
				return nil
			}
			var snap api.DevicePairSnapshot
			if err := json.Unmarshal(f.Data, &snap); err == nil && snap.State == string(pairing.HolderStateGranted) {
				_ = clHolder.DevicePairCancel(ctx, hStart.PairingId)
			}
			return nil
		})
	}()

	require.Eventually(t, func() bool {
		snap, err := clHolder.DevicePairGet(ctx, hStart.PairingId)
		return err == nil && snap.State == string(pairing.HolderStateAwaitingApproval)
	}, 5*time.Second, 20*time.Millisecond)
	c, err := clHolder.DevicePairConfirm(ctx, hStart.PairingId)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		snap, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
		return err == nil && snap.State == string(pairing.JoinerStateAwaitingCode)
	}, 5*time.Second, 20*time.Millisecond)
	require.NoError(t, clJoiner.AuthPairSubmitCode(ctx, jStart.PairingId, c.Code))

	require.Eventually(t, func() bool {
		snap, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
		return err == nil && snap.State == string(pairing.JoinerStateOffered)
	}, 5*time.Second, 20*time.Millisecond)
	require.NoError(t, clJoiner.AuthPairConfirm(ctx, jStart.PairingId))

	<-sseDone
	jFinal, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
	require.NoError(t, err)
	assert.Equal(t, string(pairing.JoinerStateCompleted), jFinal.State)
	assert.Equal(t, wantAccount, jFinal.AccountId)
	assert.NotEmpty(t, jFinal.PeerId)

	// Verify strict terminal monotonicity: SSE never emitted "failed" before "completed".
	mu.Lock()
	assert.NotContains(t, states, string(pairing.JoinerStateFailed))
	require.NotEmpty(t, states)
	assert.Equal(t, string(pairing.JoinerStateCompleted), states[len(states)-1])
	mu.Unlock()
}

type deadSwitchProxy struct {
	url  string
	dead atomic.Bool
}

func newDeadSwitchProxy(t *testing.T, target string) *deadSwitchProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	p := &deadSwitchProxy{url: "http://" + ln.Addr().String()}
	pipe := func(dst, src net.Conn) {
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if err != nil {
				_ = dst.Close()
				return
			}
			if p.dead.Load() {
				continue
			}
			if _, err := dst.Write(buf[:n]); err != nil {
				return
			}
		}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			u, err := net.Dial("tcp", target)
			if err != nil {
				_ = c.Close()
				continue
			}
			go pipe(u, c)
			go pipe(c, u)
		}
	}()
	return p
}

func TestPair_ParallelHolderStartsAndLogoutScoping(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dHolder := newPairTestDeps(t, relaySrv.URL, true)
	bootTestAccount(t, dHolder)
	_, clHolder := startPairHTTPServer(t, dHolder)

	// Six concurrent holder starts must admit exactly one session and reject five with pair.busy.
	const n = 6
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		accepted int
		busy     int
		activeID string
	)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				accepted++
				activeID = resp.PairingId
				assert.Equal(t, time.UTC, resp.ExpiresAt.Location())
				return
			}
			var srvErr *client.ServerError
			if errors.As(err, &srvErr) && srvErr.Status == http.StatusConflict && srvErr.API.Code == "pair.busy" {
				busy++
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, 1, accepted)
	assert.Equal(t, n-1, busy)
	require.NotEmpty(t, activeID)

	// Tearing down the engine must terminate the active holder session immediately.
	entry, err := dHolder.pairingMgr().getHolder(dHolder.eng, activeID)
	require.NoError(t, err)
	dHolder.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedDeauthorized)
	require.Eventually(t, func() bool {
		sess := entry.sess.Load()
		return sess == nil || sess.Snapshot().State.Terminal()
	}, 5*time.Second, 10*time.Millisecond)
}

func TestPair_FrozenRelayTeardownAndAuthLatency(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	px := newDeadSwitchProxy(t, relaySrv.Listener.Addr().String())
	dHolder := newPairTestDeps(t, px.url, true)
	bootTestAccount(t, dHolder)
	_, clHolder := startPairHTTPServer(t, dHolder)

	dJoiner := newPairTestDeps(t, px.url, true)
	_, clJoiner := startPairHTTPServer(t, dJoiner)

	res := driveToManagedClaim(t, ctx, managedClaimSetup{
		dHolder:    dHolder,
		dJoiner:    dJoiner,
		clHolder:   clHolder,
		clJoiner:   clJoiner,
		deviceName: "Frozen Relay",
	})

	// Freeze the relay, then verify both holder teardown and joiner POST /v1/auth return quickly.
	px.dead.Store(true)

	startTeardown := time.Now()
	dHolder.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedDeauthorized)
	assert.Less(t, time.Since(startTeardown), time.Second, "teardown must not block authMu on a frozen relay")

	startAuth := time.Now()
	authResp, err := clJoiner.Authorize(ctx, api.AuthRequest{AccountKey: res.claimed.AccountKey})
	require.NoError(t, err)
	assert.Equal(t, res.claimed.AccountId, authResp.AccountId)
	assert.Less(t, time.Since(startAuth), time.Second, "POST /v1/auth must send pairing done asynchronously")
}

func TestPair_JoinerStartInFlightAtShutdown(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	d := newPairTestDeps(t, relaySrv.URL, true)
	_, cl := startPairHTTPServer(t, d)

	d.beginShutdown()
	d.stopPairing()

	_, err := cl.AuthPairStart(context.Background(), api.AuthPairStartRequest{Mode: "display"})
	var srvErr *client.ServerError
	require.ErrorAs(t, err, &srvErr)
	assert.Equal(t, http.StatusServiceUnavailable, srvErr.Status)
	assert.Equal(t, "server.shutting_down", srvErr.API.Code)
}

func TestPair_DeleteDuringStandaloneBootAndPreservesTerminalError(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	t.Run("delete_during_standalone_boot_cancels_cleanly", func(t *testing.T) {
		dHolder := newPairTestDeps(t, relaySrv.URL, false)
		bootTestAccount(t, dHolder)
		_, clHolder := startPairHTTPServer(t, dHolder)

		dJoiner := newPairTestDeps(t, relaySrv.URL, false)
		_, clJoiner := startPairHTTPServer(t, dJoiner)

		hStart, err := clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
		require.NoError(t, err)
		jStart, err := clJoiner.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "scan", Payload: hStart.Payload})
		require.NoError(t, err)

		require.Eventually(t, func() bool {
			s, err := clHolder.DevicePairGet(ctx, hStart.PairingId)
			return err == nil && s.State == string(pairing.HolderStateAwaitingApproval)
		}, 5*time.Second, 10*time.Millisecond)
		c, err := clHolder.DevicePairConfirm(ctx, hStart.PairingId)
		require.NoError(t, err)

		require.Eventually(t, func() bool {
			s, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
			return err == nil && s.State == string(pairing.JoinerStateAwaitingCode)
		}, 5*time.Second, 10*time.Millisecond)
		require.NoError(t, clJoiner.AuthPairSubmitCode(ctx, jStart.PairingId, c.Code))

		require.Eventually(t, func() bool {
			s, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
			return err == nil && s.State == string(pairing.JoinerStateOffered)
		}, 5*time.Second, 10*time.Millisecond)

		// Hold authMu to deterministically pause standalone boot before commit.
		dJoiner.authMu.Lock()
		require.NoError(t, clJoiner.AuthPairConfirm(ctx, jStart.PairingId))
		require.Eventually(t, func() bool {
			s, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
			return err == nil && s.State == string(pairing.JoinerStateGranted)
		}, 5*time.Second, 10*time.Millisecond)

		require.NoError(t, clJoiner.AuthPairCancel(ctx, jStart.PairingId))
		s1, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
		require.NoError(t, err)
		assert.Equal(t, string(pairing.JoinerStateFailed), s1.State)
		require.NotNil(t, s1.Error)
		assert.Equal(t, "pair.rejected", s1.Error.Code)

		dJoiner.authMu.Unlock()
		time.Sleep(250 * time.Millisecond)

		s2, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
		require.NoError(t, err)
		assert.Equal(t, string(pairing.JoinerStateFailed), s2.State)
		assert.Empty(t, dJoiner.accountID(), "cancelled standalone pairing must never log in")
	})

	t.Run("delete_on_failed_session_preserves_wrong_code", func(t *testing.T) {
		dHolder := newPairTestDeps(t, relaySrv.URL, true)
		bootTestAccount(t, dHolder)
		_, clHolder := startPairHTTPServer(t, dHolder)

		dJoiner := newPairTestDeps(t, relaySrv.URL, true)
		_, clJoiner := startPairHTTPServer(t, dJoiner)

		hStart, err := clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
		require.NoError(t, err)
		jStart, err := clJoiner.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "scan", Payload: hStart.Payload})
		require.NoError(t, err)

		require.Eventually(t, func() bool {
			s, err := clHolder.DevicePairGet(ctx, hStart.PairingId)
			return err == nil && s.State == string(pairing.HolderStateAwaitingApproval)
		}, 5*time.Second, 10*time.Millisecond)
		c, err := clHolder.DevicePairConfirm(ctx, hStart.PairingId)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			s, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
			return err == nil && s.State == string(pairing.JoinerStateAwaitingCode)
		}, 5*time.Second, 10*time.Millisecond)

		bad := "000000"
		if c.Code == bad {
			bad = "000001"
		}
		require.NoError(t, clJoiner.AuthPairSubmitCode(ctx, jStart.PairingId, bad))
		require.Eventually(t, func() bool {
			s, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
			return err == nil && s.State == string(pairing.JoinerStateFailed)
		}, 5*time.Second, 10*time.Millisecond)

		require.NoError(t, clJoiner.AuthPairCancel(ctx, jStart.PairingId))
		after, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
		require.NoError(t, err)
		require.NotNil(t, after.Error)
		assert.Equal(t, "pair.wrong_code", after.Error.Code)
	})

	t.Run("repeat_claim_after_cancel_returns_already_claimed", func(t *testing.T) {
		dHolder := newPairTestDeps(t, relaySrv.URL, true)
		bootTestAccount(t, dHolder)
		_, clHolder := startPairHTTPServer(t, dHolder)

		dJoiner := newPairTestDeps(t, relaySrv.URL, true)
		_, clJoiner := startPairHTTPServer(t, dJoiner)

		res := driveToManagedClaim(t, ctx, managedClaimSetup{
			dHolder:    dHolder,
			dJoiner:    dJoiner,
			clHolder:   clHolder,
			clJoiner:   clJoiner,
			deviceName: "Repeat Claim",
		})
		require.NoError(t, clJoiner.AuthPairCancel(ctx, res.jID))
		_, err := clJoiner.AuthPairClaim(ctx, res.jID)
		var srvErr *client.ServerError
		require.ErrorAs(t, err, &srvErr)
		assert.Equal(t, http.StatusConflict, srvErr.Status)
		assert.Equal(t, "pair.already_claimed", srvErr.API.Code)
	})
}

func TestPair_ForeignHostRejectedBeforeEngineGate(t *testing.T) {
	// Unauthorized server must still reject foreign Host on holder routes with 403 before 401/503.
	d := newPairTestDeps(t, "https://relay.example.com", false)
	e := buildEcho(d)
	for _, host := range []string{"evil.example", "127.0.0.1.nip.io:2046"} {
		for _, tc := range []struct {
			method string
			path   string
		}{
			{http.MethodPost, "/v1/devices/pair"},
			{http.MethodGet, "/v1/devices/pair/p1"},
			{http.MethodGet, "/v1/devices/pair/p1/subscribe"},
			{http.MethodPost, "/v1/devices/pair/p1/confirm"},
			{http.MethodDelete, "/v1/devices/pair/p1"},
		} {
			rec := doJSONWithHost(t, e, tc.method, tc.path, host, `{"mode":"display"}`, nil)
			assert.Equal(t, http.StatusForbidden, rec.Code, "%s %s host=%s", tc.method, tc.path, host)
		}
	}
}

func TestPair_ErrorSentinelMapping(t *testing.T) {
	for _, tc := range []struct {
		err     error
		status  int
		code    string
		wantSub string
	}{
		{errPairBusy, http.StatusConflict, "pair.busy", "active in this role"},
		{pairing.ErrBusy, http.StatusConflict, "pair.busy", "peer pairing session"},
		{pairing.ErrExpired, http.StatusConflict, "pair.expired", "expired"},
		{pairing.ErrRejected, http.StatusConflict, "pair.rejected", "cancelled"},
		{pairing.ErrWrongCode, http.StatusBadRequest, "pair.wrong_code", "wrong verification code"},
		{pairing.ErrProtocolError, http.StatusBadRequest, "pair.protocol_error", "protocol error"},
		{pairing.ErrPeerDisconnected, http.StatusServiceUnavailable, "pair.peer_disconnected", "disconnected"},
	} {
		mapped := mapPairingHTTPError(tc.err)
		assert.Equal(t, tc.status, mapped.status, tc.err.Error())
		assert.Equal(t, tc.code, mapped.code, tc.err.Error())
		assert.Contains(t, mapped.message, tc.wantSub, tc.err.Error())
	}
}

func TestPair_CompletedPublishedAfterAuthState(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dHolder := newPairTestDeps(t, relaySrv.URL, true)
	wantAccount := bootTestAccount(t, dHolder)
	_, clHolder := startPairHTTPServer(t, dHolder)

	// Standalone auto-boot: GET /v1/auth must report the account as soon as
	// the pairing SSE stream emits "completed".
	dJoiner := newPairTestDeps(t, relaySrv.URL, false)
	srvJ, clJoiner := startPairHTTPServer(t, dJoiner)

	hStart, err := clHolder.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
	require.NoError(t, err)
	jStart, err := clJoiner.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "scan", Payload: hStart.Payload})
	require.NoError(t, err)

	var (
		seenCompleted atomic.Bool
		authMissing   atomic.Bool
		sseDone       = make(chan struct{})
	)
	streamCl := client.New(srvJ.Listener.Addr().String(), 0).WithoutTimeout()
	go func() {
		defer close(sseDone)
		_ = streamCl.StreamAuthPairSubscribe(ctx, jStart.PairingId, func(f client.SSEFrame) error {
			if f.Event != "snapshot" {
				return nil
			}
			var snap api.AuthPairSnapshot
			if json.Unmarshal(f.Data, &snap) == nil && snap.State == string(pairing.JoinerStateCompleted) {
				seenCompleted.Store(true)
				st, err := clJoiner.AuthStatus(ctx)
				if err != nil || (st.AccountId != wantAccount && (st.Login == nil || st.Login.AccountId != wantAccount)) {
					authMissing.Store(true)
				}
			}
			return nil
		})
	}()

	require.Eventually(t, func() bool {
		snap, err := clHolder.DevicePairGet(ctx, hStart.PairingId)
		return err == nil && snap.State == string(pairing.HolderStateAwaitingApproval)
	}, 5*time.Second, 15*time.Millisecond)
	cResp, err := clHolder.DevicePairConfirm(ctx, hStart.PairingId)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		snap, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
		return err == nil && snap.State == string(pairing.JoinerStateAwaitingCode)
	}, 5*time.Second, 15*time.Millisecond)
	require.NoError(t, clJoiner.AuthPairSubmitCode(ctx, jStart.PairingId, cResp.Code))
	require.Eventually(t, func() bool {
		snap, err := clJoiner.AuthPairGet(ctx, jStart.PairingId)
		return err == nil && snap.State == string(pairing.JoinerStateOffered)
	}, 5*time.Second, 15*time.Millisecond)
	require.NoError(t, clJoiner.AuthPairConfirm(ctx, jStart.PairingId))

	<-sseDone
	assert.True(t, seenCompleted.Load())
	assert.False(t, authMissing.Load(), "GET /v1/auth must already expose the account when completed is emitted")
	st, err := clJoiner.AuthStatus(ctx)
	require.NoError(t, err)
	gotAcc := st.AccountId
	if gotAcc == "" && st.Login != nil {
		gotAcc = st.Login.AccountId
	}
	assert.Equal(t, wantAccount, gotAcc)
}

func TestPair_StopSafeWithConcurrentAuthorize(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	for range 3 {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		dHolder := newPairTestDeps(t, relaySrv.URL, true)
		bootTestAccount(t, dHolder)
		srvH, clHolder := startPairHTTPServer(t, dHolder)

		dJoiner := newPairTestDeps(t, relaySrv.URL, true)
		srvJ, clJoiner := startPairHTTPServer(t, dJoiner)

		res := driveToManagedClaim(t, ctx, managedClaimSetup{
			dHolder:  dHolder,
			dJoiner:  dJoiner,
			clHolder: clHolder,
			clJoiner: clJoiner,
		})
		entry, err := dJoiner.pairingMgr().getJoiner(res.jID)
		require.NoError(t, err)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = clJoiner.Authorize(ctx, api.AuthRequest{AccountKey: res.claimed.AccountKey})
		}()
		go func() {
			defer wg.Done()
			deadline := time.Now().Add(2 * time.Second)
			for dJoiner.login.Load() == nil && dJoiner.accountID() == "" && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			dJoiner.beginShutdown()
			dJoiner.stopPairing()
		}()
		wg.Wait()
		assert.True(t, entry.sess.Load().Snapshot().State.Terminal(), "stopPairing must terminate underlying SDK joiner session")

		dJoiner.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
		dHolder.beginShutdown()
		dHolder.stopPairing()
		dHolder.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
		srvJ.Close()
		srvH.Close()
		cancel()
	}
}

type cancelOnWriteRecorder struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (r *cancelOnWriteRecorder) Write(p []byte) (int, error) {
	r.cancel()
	return 0, errors.New("broken pipe")
}

func TestPair_StartDisconnectCancelsSession(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	dHolder := newPairTestDeps(t, relaySrv.URL, true)
	bootTestAccount(t, dHolder)
	eHolder := buildEcho(dHolder)

	dJoiner := newPairTestDeps(t, relaySrv.URL, false)
	eJoiner := buildEcho(dJoiner)

	// Cancelled request context during 201 response write (after start created a real session)
	// must cancel the session and immediately release the active slot.
	for _, tc := range []struct {
		name string
		e    *echo.Echo
		path string
		hdrs map[string]string
	}{
		{"joiner", eJoiner, "/v1/auth/pair", nil},
		{"holder", eHolder, "/v1/devices/pair", map[string]string{"X-Any-Control-Token": dHolder.controlToken}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{"mode":"display"}`))
			req = req.WithContext(ctx)
			req.Host = "127.0.0.1:2046"
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			for k, v := range tc.hdrs {
				req.Header.Set(k, v)
			}
			rec := &cancelOnWriteRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
			tc.e.ServeHTTP(rec, req)
			require.Equal(t, http.StatusCreated, rec.Code, "start must have created a real session before disconnect")

			// Next start must succeed (201), never 409 pair.busy.
			next := doJSONWithHost(t, tc.e, http.MethodPost, tc.path, "", `{"mode":"display"}`, tc.hdrs)
			require.Equal(t, http.StatusCreated, next.Code, next.Body.String())
			var created api.PairStartResponse
			require.NoError(t, json.Unmarshal(next.Body.Bytes(), &created))
			del := doJSONWithHost(t, tc.e, http.MethodDelete, tc.path+"/"+created.PairingId, "", "", tc.hdrs)
			assert.Equal(t, http.StatusNoContent, del.Code)
		})
	}
}

func TestPair_HolderSSEShutdownEmitsServerShutdownWithoutRejected(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	for i := range 10 {
		d := newPairTestDeps(t, relaySrv.URL, false)
		bootTestAccount(t, d)
		srv, cl := startPairHTTPServer(t, d)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)

		hStart, err := cl.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
		require.NoError(t, err)

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/devices/pair/"+hStart.PairingId+"/subscribe", nil)
		require.NoError(t, err)
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode)

		var (
			bodyMu sync.Mutex
			body   strings.Builder
			done   = make(chan struct{})
		)
		go func() {
			defer close(done)
			defer resp.Body.Close()
			buf := make([]byte, 4096)
			for {
				n, rerr := resp.Body.Read(buf)
				if n > 0 {
					bodyMu.Lock()
					body.Write(buf[:n])
					bodyMu.Unlock()
				}
				if rerr != nil {
					return
				}
			}
		}()

		require.Eventually(t, func() bool {
			bodyMu.Lock()
			defer bodyMu.Unlock()
			return strings.Contains(body.String(), "event: snapshot")
		}, 3*time.Second, 5*time.Millisecond)

		d.beginShutdown()
		d.stopPairing()
		d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "holder SSE stream did not close on shutdown")
		}
		cancel()
		srv.Close()

		bodyMu.Lock()
		got := body.String()
		bodyMu.Unlock()
		assert.Contains(t, got, `"reason":"server_shutdown"`, "iter %d: %s", i, got)
		assert.NotContains(t, got, "pair.rejected", "iter %d emitted bogus pair.rejected on shutdown: %s", i, got)
		assert.NotContains(t, got, `"reason":"session_ended"`, "iter %d: %s", i, got)
	}
}

func TestPair_FilteredOnlyRelaysReturnSpecificDisabledMessage(t *testing.T) {
	dH := newPairTestDeps(t, "", false)
	bootTestAccount(t, dH)
	dJ := newPairTestDeps(t, "", true)
	for _, tc := range []struct {
		d    *deps
		path string
	}{
		{dH, "/v1/devices/pair"},
		{dJ, "/v1/auth/pair"},
	} {
		tc.d.cfg.P2P.Enabled = nil
		tc.d.cfg.P2P.Global.RelayUrls = []string{"http://user:S3cr3tPW@127.0.0.1:1", "http://127.0.0.1:1?token=S3cr3tPW"}
		tc.d.cfg.P2P.Global.InsecureRelay = true
		tc.d.cfg.P2P.Global.Enabled = new(false)

		e := buildEcho(tc.d)
		hdrs := map[string]string{}
		if tc.d.controlToken != "" {
			hdrs[api.ControlTokenHeader] = tc.d.controlToken
		}
		stRec := doJSONWithHost(t, e, http.MethodGet, "/v1/auth", "", "", hdrs)
		require.Equal(t, http.StatusOK, stRec.Code)
		var st api.AuthStatusResponse
		require.NoError(t, json.Unmarshal(stRec.Body.Bytes(), &st))
		assert.False(t, st.Capabilities.Pair)

		rec := doJSONWithHost(t, e, http.MethodPost, tc.path, "", `{"mode":"display"}`, hdrs)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		assert.Equal(t, "pair.disabled", errCode(t, rec.Body.Bytes()))
		assert.Contains(t, rec.Body.String(), "compatible with pairing")
		assert.NotContains(t, rec.Body.String(), "S3cr3tPW")
	}
}

func TestPair_MixedRelaysFilterBeforeSDKInBothRoles(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	mixed := []string{"http://user:S3cr3tPW@127.0.0.1:1", relaySrv.URL, "http://127.0.0.1:1?token=S3cr3tPW"}
	for _, holderDisplays := range []bool{true, false} {
		name := "joiner_displays"
		if holderDisplays {
			name = "holder_displays"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()

			dH := newPairTestDeps(t, relaySrv.URL, true)
			dH.cfg.P2P.Global.RelayUrls = append([]string(nil), mixed...)
			bootTestAccount(t, dH)
			_, clH := startPairHTTPServer(t, dH)

			dJ := newPairTestDeps(t, relaySrv.URL, true)
			dJ.cfg.P2P.Global.RelayUrls = append([]string(nil), mixed...)
			_, clJ := startPairHTTPServer(t, dJ)

			var hID, jID string
			if holderDisplays {
				hs, err := clH.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
				require.NoError(t, err)
				js, err := clJ.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "scan", Payload: hs.Payload})
				require.NoError(t, err)
				hID, jID = hs.PairingId, js.PairingId
			} else {
				js, err := clJ.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "display"})
				require.NoError(t, err)
				hs, err := clH.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "scan", Payload: js.Payload})
				require.NoError(t, err)
				hID, jID = hs.PairingId, js.PairingId
			}
			require.Eventually(t, func() bool {
				s, err := clH.DevicePairGet(ctx, hID)
				return err == nil && s.State == string(pairing.HolderStateAwaitingApproval)
			}, 5*time.Second, 20*time.Millisecond)
			require.NoError(t, clH.DevicePairCancel(ctx, hID))
			require.NoError(t, clJ.AuthPairCancel(ctx, jID))
		})
	}
}

func TestPair_HolderKeySentFlushedBeforeShutdownClosedFrame(t *testing.T) {
	var sent, down atomic.Bool
	notify := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	e := echo.New()
	e.GET("/s", func(c echo.Context) error {
		return streamPairingSSE(c, pairingSSEConfig{
			sessionCtx: ctx,
			notifyCh:   notify,
			readSnap: func() (any, bool) {
				return api.DevicePairSnapshot{State: "awaiting_accept", KeySent: sent.Load()}, false
			},
			closeReason: func() string {
				if down.Load() {
					return api.SubscribeClosedServerShutdown
				}
				return ""
			},
		})
	})

	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/s", nil))
	}()
	time.Sleep(40 * time.Millisecond)
	sent.Store(true)
	down.Store(true)
	notify <- struct{}{}
	<-done

	body := rec.Body.String()
	keySentIdx := strings.Index(body, `"keySent":true`)
	closedIdx := strings.Index(body, `"reason":"server_shutdown"`)
	require.Greater(t, keySentIdx, 0, "expected keySent:true snapshot before closed: %q", body)
	require.Greater(t, closedIdx, keySentIdx, "expected closed after keySent:true snapshot: %q", body)
}

type cancellingSignKey struct {
	crypto.PrivKey
	cancel func()
	buf    []byte
}

func (k *cancellingSignKey) Raw() ([]byte, error) {
	raw, err := k.PrivKey.Raw()
	if err != nil {
		return nil, err
	}
	k.buf = raw
	k.cancel()
	return raw, nil
}

func (k *cancellingSignKey) Sign(data []byte) ([]byte, error) {
	sig, err := k.PrivKey.Sign(data)
	if err != nil {
		return nil, err
	}
	k.buf = sig
	k.cancel()
	return sig, nil
}

func TestPair_EngineSignKeyGuardsContextBeforeAndAfterRead(t *testing.T) {
	dH := newPairTestDeps(t, "", true)
	bootTestAccount(t, dH)
	eng := dH.eng

	// Pre-read check refuses both Sign and Raw once engine context is cancelled.
	cancelCtx, cancelEng := context.WithCancel(context.Background())
	guarded := engineSignKey{PrivKey: eng.signKey, ctx: cancelCtx}
	rawOK, err := guarded.Raw()
	require.NoError(t, err)
	require.NotEmpty(t, rawOK)
	cancelEng()
	_, err = guarded.Raw()
	require.ErrorIs(t, err, context.Canceled)
	_, err = guarded.Sign([]byte("test"))
	require.ErrorIs(t, err, context.Canceled)

	// Post-read check rejects and zeros material if context cancels mid-call.
	ctxRaw, cancelRaw := context.WithCancel(context.Background())
	midRaw := &cancellingSignKey{PrivKey: eng.signKey, cancel: cancelRaw}
	gotRaw, err := (engineSignKey{PrivKey: midRaw, ctx: ctxRaw}).Raw()
	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, gotRaw)
	assert.True(t, isAllZero(midRaw.buf), "post-read cancellation must zero raw key buffer")

	ctxSign, cancelSign := context.WithCancel(context.Background())
	midSign := &cancellingSignKey{PrivKey: eng.signKey, cancel: cancelSign}
	gotSig, err := (engineSignKey{PrivKey: midSign, ctx: ctxSign}).Sign([]byte("payload"))
	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, gotSig)
	assert.True(t, isAllZero(midSign.buf), "post-read cancellation must zero signature buffer")
}

func TestPair_ClearHolderEngineTerminatesAndFreesDrainingHolder(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	dH := newPairTestDeps(t, relaySrv.URL, true)
	bootTestAccount(t, dH)
	eng := dH.eng

	h, err := dH.pairingMgr().startHolder(context.Background(), eng, api.DevicePairStartRequest{Mode: "display"})
	require.NoError(t, err)
	sess := h.sess.Load()
	require.NotNil(t, sess)
	eng.cancel()
	dH.clearPairingForEngine(eng)
	assert.True(t, sess.Snapshot().State.Terminal(), "holder SDK session must be terminal when clearPairingForEngine returns")
	_, err = dH.pairingMgr().getHolder(eng, h.id)
	assert.ErrorIs(t, err, errPairNotFound)
	require.Eventually(t, func() bool {
		pm := dH.pairingMgr()
		pm.mu.Lock()
		defer pm.mu.Unlock()
		return len(pm.drainingHolders) == 0
	}, 5*time.Second, 15*time.Millisecond, "drainingHolders must drop finished entries so closed engines are freed")
}

func TestPair_LateDeleteDuringStandalonePublishPreservesBoot(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dH := newPairTestDeps(t, relaySrv.URL, true)
	accountID := bootTestAccount(t, dH)
	_, clH := startPairHTTPServer(t, dH)

	dJ := newPairTestDeps(t, relaySrv.URL, false)
	_, clJ := startPairHTTPServer(t, dJ)

	// Pre-mark login complete so publishEngine enters openEngine and acquires dJ.openMu.
	acctDir := config.AccountDir(dJ.root, accountID)
	require.NoError(t, os.MkdirAll(acctDir, 0o700))
	require.NoError(t, writeLoginState(acctDir, loginStateComplete))

	jStart, err := clJ.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "display", DeviceName: "CommitProbe"})
	require.NoError(t, err)
	hStart, err := clH.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "scan", Payload: jStart.Payload})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		s, err := clH.DevicePairGet(ctx, hStart.PairingId)
		return err == nil && s.State == string(pairing.HolderStateAwaitingApproval)
	}, 5*time.Second, 15*time.Millisecond)
	conf, err := clH.DevicePairConfirm(ctx, hStart.PairingId)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		s, err := clJ.AuthPairGet(ctx, jStart.PairingId)
		return err == nil && s.State == string(pairing.JoinerStateAwaitingCode)
	}, 5*time.Second, 15*time.Millisecond)
	require.NoError(t, clJ.AuthPairSubmitCode(ctx, jStart.PairingId, conf.Code))
	require.Eventually(t, func() bool {
		s, err := clJ.AuthPairGet(ctx, jStart.PairingId)
		return err == nil && s.State == string(pairing.JoinerStateOffered)
	}, 5*time.Second, 15*time.Millisecond)

	// Hold dJ.openMu across ConfirmOffer -> publishEngine so DELETE arrives after
	// prePublish committed and before postPublish marks completed.
	dJ.openMu.Lock()
	locked := true
	defer func() {
		if locked {
			dJ.openMu.Unlock()
		}
	}()
	require.NoError(t, clJ.AuthPairConfirm(ctx, jStart.PairingId))
	require.Eventually(t, func() bool {
		return recordedLoginDeviceName(acctDir) == "CommitProbe"
	}, 10*time.Second, 10*time.Millisecond)

	require.NoError(t, clJ.AuthPairCancel(ctx, jStart.PairingId))
	dJ.openMu.Unlock()
	locked = false

	require.Eventually(t, func() bool {
		s, err := clJ.AuthPairGet(ctx, jStart.PairingId)
		return err == nil && (s.State == "completed" || s.State == "failed")
	}, 10*time.Second, 15*time.Millisecond)
	snap, err := clJ.AuthPairGet(ctx, jStart.PairingId)
	require.NoError(t, err)
	assert.Equal(t, string(pairing.JoinerStateCompleted), snap.State, "late DELETE after publish commit must not mark failed")
	assert.Nil(t, snap.Error)
	st, err := clJ.AuthStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.Authorized)
	assert.Equal(t, accountID, st.AccountId)
}

func TestPair_StopCancelsCompletedFallbackSDKSession(t *testing.T) {
	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dH := newPairTestDeps(t, relaySrv.URL, true)
	bootTestAccount(t, dH)
	_, clH := startPairHTTPServer(t, dH)
	dJ := newPairTestDeps(t, relaySrv.URL, true)
	est := time.FixedZone("EST", -5*3600)
	dJ.pairingMgr().now = func() time.Time { return time.Now().In(est) }
	_, clJ := startPairHTTPServer(t, dJ)

	res := driveToManagedClaim(t, ctx, managedClaimSetup{
		dHolder:  dH,
		dJoiner:  dJ,
		clHolder: clH,
		clJoiner: clJ,
	})
	je, err := dJ.pairingMgr().getJoiner(res.jID)
	require.NoError(t, err)
	assert.Equal(t, time.UTC, je.snapshot(false).ExpiresAt.Location(), "claimed joiner expiresAt must be UTC")
	require.True(t, je.completeClaimedBoot(res.claimed.AccountId, "12D3KooWTest"))

	dJ.beginShutdown()
	dJ.stopPairing()
	assert.True(t, je.sess.Load().Snapshot().State.Terminal(), "stopPairing must cancel completedFallback SDK session")
	assert.Equal(t, string(pairing.JoinerStateCompleted), je.snapshot(false).State, "entry snapshot remains completed")
	assert.Equal(t, time.UTC, je.snapshot(false).ExpiresAt.Location(), "joiner expiresAt must be UTC")
}

func TestPair_StopWaitsForDrainingHolderAndAbortedHolderUnreachable(t *testing.T) {
	t.Run("stop_waits_for_draining_holder_done", func(t *testing.T) {
		d := newPairTestDeps(t, "", true)
		pm := d.pairingMgr()
		entry := &holderEntry{
			id:         "draining-1",
			startDone:  make(chan struct{}),
			done:       make(chan struct{}),
			cancelDone: make(chan struct{}),
		}
		close(entry.startDone)
		entry.markDone()
		// Mark cancel as already running so abortAndWaitFull must block on cancelDone
		// past abortForTeardown's 50ms cap.
		entry.cancelOnce.Do(func() {})
		pm.mu.Lock()
		pm.drainingHolders = append(pm.drainingHolders, entry)
		pm.mu.Unlock()

		stopDone := make(chan struct{})
		go func() {
			defer close(stopDone)
			pm.stop()
		}()
		select {
		case <-stopDone:
			require.FailNow(t, "pm.stop returned before draining holder finished")
		case <-time.After(150 * time.Millisecond):
		}
		close(entry.cancelDone)
		select {
		case <-stopDone:
		case <-time.After(2 * time.Second):
			require.FailNow(t, "pm.stop did not return after draining holder finished")
		}
	})

	t.Run("aborted_holder_start_is_not_reachable", func(t *testing.T) {
		relaySrv := httptest.NewServer(relayserver.New())
		defer relaySrv.Close()

		dH := newPairTestDeps(t, relaySrv.URL, true)
		bootTestAccount(t, dH)
		eng := dH.eng

		pm := dH.pairingMgr()
		h, err := pm.startHolder(context.Background(), eng, api.DevicePairStartRequest{Mode: "display"})
		require.NoError(t, err)
		require.NotNil(t, h.sess.Load())
		defer h.abortAndWaitFull(pm)

		got, err := pm.getHolder(eng, h.id)
		require.NoError(t, err)
		assert.Equal(t, h, got)

		// Marking a history entry aborted hides it from getHolder even while
		// it remains in holderHistory with a non-nil session.
		pm.mu.Lock()
		h.aborted = true
		pm.mu.Unlock()
		_, err = pm.getHolder(eng, h.id)
		assert.ErrorIs(t, err, errPairNotFound)
	})
}
