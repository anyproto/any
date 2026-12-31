package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/anyproto/any-sync-sdk/pairing"
	"github.com/labstack/echo/v4"

	"github.com/anyproto/any/internal/api"
)

func registerAuthPairRoutes(g *echo.Group, d *deps) {
	g.POST("/auth/pair", d.authPairStart)
	g.GET("/auth/pair/:id", d.authPairGet)
	g.GET("/auth/pair/:id/subscribe", d.authPairSubscribe)
	g.POST("/auth/pair/:id/code", d.authPairCode)
	g.POST("/auth/pair/:id/confirm", d.authPairConfirm)
	g.POST("/auth/pair/:id/claim", d.authPairClaim)
	g.DELETE("/auth/pair/:id", d.authPairCancel)
}

func registerDevicePairRoutes(g *echo.Group, d *deps) {
	g.POST("/devices/pair", d.devicePairStart)
	g.GET("/devices/pair/:id", d.devicePairGet)
	g.GET("/devices/pair/:id/subscribe", d.devicePairSubscribe)
	g.POST("/devices/pair/:id/confirm", d.devicePairConfirm)
	g.DELETE("/devices/pair/:id", d.devicePairCancel)
}

// authPairStart handles POST /v1/auth/pair.
//
//	@Summary	Start a joiner pairing session (display QR/token or scan holder token)
//	@Tags		auth
//	@Produce	json
//	@Param		X-Any-Control-Token	header		string						false	"managed servers: the control token"
//	@Param		body				body		api.AuthPairStartRequest	true	"Pairing mode, optional payload for scan, optional deviceName"
//	@Success	201					{object}	api.PairStartResponse
//	@Failure	400					{object}	api.ErrorEnvelope
//	@Failure	401					{object}	api.ErrorEnvelope
//	@Failure	403					{object}	api.ErrorEnvelope
//	@Failure	409					{object}	api.ErrorEnvelope
//	@Failure	503					{object}	api.ErrorEnvelope
//	@Router		/auth/pair [post]
func (d *deps) authPairStart(c echo.Context) error {
	req, ok := bindBodyStrict[api.AuthPairStartRequest](c, "")
	if !ok {
		return nil
	}
	if err := validatePairStartMode(req.Mode, req.Payload); err != nil {
		return writeError(c, err.status, err.code, err.message, err.details)
	}
	if req.DeviceName != "" {
		if err := pairing.ValidatePlainText(req.DeviceName, pairing.MaxNameRunes); err != nil {
			return writeError(c, http.StatusBadRequest, "request.invalid_field",
				"deviceName contains disallowed characters or exceeds 100 runes",
				map[string]any{"field": "deviceName"})
		}
	}
	entry, err := d.pairingMgr().startJoiner(c.Request().Context(), *req)
	if err != nil {
		return writePairingError(c, err)
	}
	snap := entry.snapshot(true)
	err = c.JSON(http.StatusCreated, api.PairStartResponse{
		ExpiresAt: snap.ExpiresAt,
		PairingId: snap.PairingId,
		Mode:      snap.Mode,
		Payload:   snap.Payload,
	})
	if err != nil || c.Request().Context().Err() != nil {
		entry.cancel()
		entry.notify()
	}
	return err
}

// authPairGet handles GET /v1/auth/pair/:id.
//
//	@Summary	Get the current state of a joiner pairing session
//	@Tags		auth
//	@Produce	json
//	@Param		X-Any-Control-Token	header		string	false	"managed servers: the control token"
//	@Param		id					path		string	true	"Pairing session ID"
//	@Success	200					{object}	api.AuthPairSnapshot
//	@Failure	401					{object}	api.ErrorEnvelope
//	@Failure	403					{object}	api.ErrorEnvelope
//	@Failure	404					{object}	api.ErrorEnvelope
//	@Router		/auth/pair/{id} [get]
func (d *deps) authPairGet(c echo.Context) error {
	entry, err := d.pairingMgr().getJoiner(c.Param("id"))
	if err != nil {
		return writePairingError(c, err)
	}
	return c.JSON(http.StatusOK, entry.snapshot(true))
}

// authPairSubscribe handles GET /v1/auth/pair/:id/subscribe.
//
//	@Summary	Subscribe to joiner pairing state updates (SSE)
//	@Tags		auth
//	@Produce	text/event-stream
//	@Param		X-Any-Control-Token	header	string	false	"managed servers: the control token"
//	@Param		id					path	string	true	"Pairing session ID"
//	@Success	200
//	@Failure	401	{object}	api.ErrorEnvelope
//	@Failure	403	{object}	api.ErrorEnvelope
//	@Failure	404	{object}	api.ErrorEnvelope
//	@Router		/auth/pair/{id}/subscribe [get]
func (d *deps) authPairSubscribe(c echo.Context) error {
	entry, err := d.pairingMgr().getJoiner(c.Param("id"))
	if err != nil {
		return writePairingError(c, err)
	}
	notifyCh, unsub := entry.subscribe()
	defer unsub()

	pm := d.pairingMgr()
	return streamPairingSSE(c, pairingSSEConfig{
		sessionCtx: pm.ctx,
		notifyCh:   notifyCh,
		readSnap: func() (payload any, terminal bool) {
			snap := entry.snapshot(false)
			return snap, snap.State == string(pairing.JoinerStateCompleted) || snap.State == string(pairing.JoinerStateFailed)
		},
		closeReason: func() string {
			if pm.ctx.Err() != nil {
				return api.SubscribeClosedServerShutdown
			}
			return ""
		},
	})
}

// authPairCode handles POST /v1/auth/pair/:id/code.
//
//	@Summary	Submit the holder's 6-digit verification code on the joiner
//	@Tags		auth
//	@Param		X-Any-Control-Token	header	string				false	"managed servers: the control token"
//	@Param		id					path	string				true	"Pairing session ID"
//	@Param		body				body	api.PairCodeRequest	true	"6-digit verification code"
//	@Success	204
//	@Failure	400	{object}	api.ErrorEnvelope
//	@Failure	401	{object}	api.ErrorEnvelope
//	@Failure	403	{object}	api.ErrorEnvelope
//	@Failure	404	{object}	api.ErrorEnvelope
//	@Failure	409	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope
//	@Router		/auth/pair/{id}/code [post]
func (d *deps) authPairCode(c echo.Context) error {
	req, ok := bindBodyStrict[api.PairCodeRequest](c, "")
	if !ok {
		return nil
	}
	if req.Code == "" {
		return writeError(c, http.StatusBadRequest, "pair.bad_code", "verification code must be 6 digits", nil)
	}
	entry, err := d.pairingMgr().getJoiner(c.Param("id"))
	if err != nil {
		return writePairingError(c, err)
	}
	if err := entry.sess.Load().SubmitCode(req.Code); err != nil {
		return writePairingError(c, err)
	}
	return c.NoContent(http.StatusNoContent)
}

// authPairConfirm handles POST /v1/auth/pair/:id/confirm.
//
//	@Summary	Confirm the offered account and request the sealed seed
//	@Tags		auth
//	@Param		X-Any-Control-Token	header	string	false	"managed servers: the control token"
//	@Param		id					path	string	true	"Pairing session ID"
//	@Success	204
//	@Failure	400	{object}	api.ErrorEnvelope
//	@Failure	401	{object}	api.ErrorEnvelope
//	@Failure	403	{object}	api.ErrorEnvelope
//	@Failure	404	{object}	api.ErrorEnvelope
//	@Failure	409	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope
//	@Router		/auth/pair/{id}/confirm [post]
func (d *deps) authPairConfirm(c echo.Context) error {
	entry, err := d.pairingMgr().getJoiner(c.Param("id"))
	if err != nil {
		return writePairingError(c, err)
	}
	if err := entry.sess.Load().ConfirmOffer(); err != nil {
		return writePairingError(c, err)
	}
	return c.NoContent(http.StatusNoContent)
}

// authPairClaim handles POST /v1/auth/pair/:id/claim (managed servers only).
//
//	@Summary	Claim the granted 32-byte accountKey seed once (managed servers)
//	@Tags		auth
//	@Produce	json
//	@Param		X-Any-Control-Token	header		string	false	"managed servers: the control token"
//	@Param		id					path		string	true	"Pairing session ID"
//	@Success	200					{object}	api.AuthPairClaimResponse
//	@Failure	401					{object}	api.ErrorEnvelope
//	@Failure	403					{object}	api.ErrorEnvelope
//	@Failure	404					{object}	api.ErrorEnvelope
//	@Failure	409					{object}	api.ErrorEnvelope
//	@Router		/auth/pair/{id}/claim [post]
func (d *deps) authPairClaim(c echo.Context) error {
	if !d.cfg.Managed() {
		return writeError(c, http.StatusForbidden, "auth.not_managed",
			"standalone server boots paired accounts automatically; /claim is managed-only", nil)
	}
	resp, err := d.pairingMgr().claimJoiner(c.Param("id"))
	if err != nil {
		return writePairingError(c, err)
	}
	return c.JSON(http.StatusOK, resp)
}

// authPairCancel handles DELETE /v1/auth/pair/:id.
//
//	@Summary	Cancel a joiner pairing session
//	@Tags		auth
//	@Param		X-Any-Control-Token	header	string	false	"managed servers: the control token"
//	@Param		id					path	string	true	"Pairing session ID"
//	@Success	204
//	@Failure	401	{object}	api.ErrorEnvelope
//	@Failure	403	{object}	api.ErrorEnvelope
//	@Failure	404	{object}	api.ErrorEnvelope
//	@Router		/auth/pair/{id} [delete]
func (d *deps) authPairCancel(c echo.Context) error {
	entry, err := d.pairingMgr().getJoiner(c.Param("id"))
	if err != nil {
		return writePairingError(c, err)
	}
	entry.cancel()
	entry.notify()
	return c.NoContent(http.StatusNoContent)
}

// devicePairStart handles POST /v1/devices/pair.
//
//	@Summary	Start a holder pairing session (display QR/token or scan joiner token)
//	@Tags		devices
//	@Produce	json
//	@Param		X-Any-Control-Token	header		string						false	"managed servers: the control token"
//	@Param		body				body		api.DevicePairStartRequest	true	"Pairing mode and optional payload for scan"
//	@Success	201					{object}	api.PairStartResponse
//	@Failure	400					{object}	api.ErrorEnvelope
//	@Failure	401					{object}	api.ErrorEnvelope
//	@Failure	403					{object}	api.ErrorEnvelope
//	@Failure	409					{object}	api.ErrorEnvelope
//	@Failure	429					{object}	api.ErrorEnvelope
//	@Header		429					{integer}	Retry-After	"Seconds to wait before retrying after wrong-code cooldown"
//	@Failure	503					{object}	api.ErrorEnvelope
//	@Router		/devices/pair [post]
func (d *deps) devicePairStart(c echo.Context) error {
	req, ok := bindBodyStrict[api.DevicePairStartRequest](c, "")
	if !ok {
		return nil
	}
	if err := validatePairStartMode(req.Mode, req.Payload); err != nil {
		return writeError(c, err.status, err.code, err.message, err.details)
	}
	entry, err := d.pairingMgr().startHolder(c.Request().Context(), d.eng, *req)
	if err != nil {
		return writePairingError(c, err)
	}
	snap := entry.snapshot(true)
	err = c.JSON(http.StatusCreated, api.PairStartResponse{
		ExpiresAt: snap.ExpiresAt,
		PairingId: snap.PairingId,
		Mode:      snap.Mode,
		Payload:   snap.Payload,
	})
	if err != nil || c.Request().Context().Err() != nil {
		entry.abortForTeardown(d.pairingMgr())
	}
	return err
}

// devicePairGet handles GET /v1/devices/pair/:id.
//
//	@Summary	Get the current state of a holder pairing session
//	@Tags		devices
//	@Produce	json
//	@Param		X-Any-Control-Token	header		string	false	"managed servers: the control token"
//	@Param		id					path		string	true	"Pairing session ID"
//	@Success	200					{object}	api.DevicePairSnapshot
//	@Failure	401					{object}	api.ErrorEnvelope
//	@Failure	403					{object}	api.ErrorEnvelope
//	@Failure	404					{object}	api.ErrorEnvelope
//	@Failure	503					{object}	api.ErrorEnvelope
//	@Router		/devices/pair/{id} [get]
func (d *deps) devicePairGet(c echo.Context) error {
	entry, err := d.pairingMgr().getHolder(d.eng, c.Param("id"))
	if err != nil {
		return writePairingError(c, err)
	}
	return c.JSON(http.StatusOK, entry.snapshot(true))
}

// devicePairSubscribe handles GET /v1/devices/pair/:id/subscribe.
//
//	@Summary	Subscribe to holder pairing state updates (SSE)
//	@Tags		devices
//	@Produce	text/event-stream
//	@Param		X-Any-Control-Token	header	string	false	"managed servers: the control token"
//	@Param		id					path	string	true	"Pairing session ID"
//	@Success	200
//	@Failure	401	{object}	api.ErrorEnvelope
//	@Failure	403	{object}	api.ErrorEnvelope
//	@Failure	404	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope
//	@Router		/devices/pair/{id}/subscribe [get]
func (d *deps) devicePairSubscribe(c echo.Context) error {
	entry, err := d.pairingMgr().getHolder(d.eng, c.Param("id"))
	if err != nil {
		return writePairingError(c, err)
	}
	notifyCh, unsub := entry.subscribe()
	defer unsub()

	pm := d.pairingMgr()
	sessCtx, cancelSess := mergeCtx(d.streamSession(c), pm.ctx)
	defer cancelSess()
	return streamPairingSSE(c, pairingSSEConfig{
		sessionCtx: sessCtx,
		notifyCh:   notifyCh,
		readSnap: func() (payload any, terminal bool) {
			snap := entry.snapshot(false)
			return snap, snap.State == string(pairing.HolderStateCompleted) || snap.State == string(pairing.HolderStateFailed)
		},
		closeReason: func() string {
			if pm.ctx.Err() != nil {
				return api.SubscribeClosedServerShutdown
			}
			return d.sessionCloseReason(c)
		},
	})
}

// devicePairConfirm handles POST /v1/devices/pair/:id/confirm.
//
//	@Summary	Approve the connected joining device and draw the 6-digit verification code
//	@Tags		devices
//	@Produce	json
//	@Param		X-Any-Control-Token	header		string	false	"managed servers: the control token"
//	@Param		id					path		string	true	"Pairing session ID"
//	@Success	200					{object}	api.DevicePairConfirmResponse
//	@Failure	401					{object}	api.ErrorEnvelope
//	@Failure	403					{object}	api.ErrorEnvelope
//	@Failure	404					{object}	api.ErrorEnvelope
//	@Failure	409					{object}	api.ErrorEnvelope
//	@Failure	503					{object}	api.ErrorEnvelope
//	@Router		/devices/pair/{id}/confirm [post]
func (d *deps) devicePairConfirm(c echo.Context) error {
	pm := d.pairingMgr()
	entry, err := pm.getHolder(d.eng, c.Param("id"))
	if err != nil {
		return writePairingError(c, err)
	}
	sess := entry.sess.Load()
	if sess == nil {
		return writePairingError(c, errPairNotFound)
	}
	code, err := sess.Approve()
	if err != nil {
		return writePairingError(c, err)
	}
	return c.JSON(http.StatusOK, api.DevicePairConfirmResponse{Code: code})
}

// devicePairCancel handles DELETE /v1/devices/pair/:id.
//
//	@Summary	Cancel a holder pairing session
//	@Tags		devices
//	@Param		X-Any-Control-Token	header	string	false	"managed servers: the control token"
//	@Param		id					path	string	true	"Pairing session ID"
//	@Success	204
//	@Failure	401	{object}	api.ErrorEnvelope
//	@Failure	403	{object}	api.ErrorEnvelope
//	@Failure	404	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope
//	@Router		/devices/pair/{id} [delete]
func (d *deps) devicePairCancel(c echo.Context) error {
	entry, err := d.pairingMgr().getHolder(d.eng, c.Param("id"))
	if err != nil {
		return writePairingError(c, err)
	}
	entry.abortForTeardown(d.pairingMgr())
	return c.NoContent(http.StatusNoContent)
}

func validatePairStartMode(mode, payload string) *pairHTTPError {
	switch pairing.Mode(mode) {
	case pairing.ModeDisplay:
		if payload != "" {
			return &pairHTTPError{
				status:  http.StatusBadRequest,
				code:    "request.invalid_field",
				message: "payload is not allowed in display mode",
				details: map[string]any{"field": "payload"},
			}
		}
		return nil
	case pairing.ModeScan:
		if payload == "" {
			return &pairHTTPError{
				status:  http.StatusBadRequest,
				code:    "request.missing_field",
				message: "payload required in scan mode",
				details: map[string]any{"field": "payload"},
			}
		}
		return nil
	default:
		return &pairHTTPError{
			status:  http.StatusBadRequest,
			code:    "request.invalid_field",
			message: "mode must be \"display\" or \"scan\"",
			details: map[string]any{"field": "mode"},
		}
	}
}

func writePairingError(c echo.Context, err error) error {
	var cooldown *pairCooldownError
	if errors.As(err, &cooldown) {
		c.Response().Header().Set(echo.HeaderRetryAfter, strconv.Itoa(cooldown.retryAfterSeconds()))
	}
	e := mapPairingHTTPError(err)
	return writeError(c, e.status, e.code, e.message, e.details)
}

// pairingSSEConfig wires a pairing session's snapshot reader, wakeup channel,
// and close-reason callback into streamPairingSSE.
type pairingSSEConfig struct {
	sessionCtx  context.Context
	notifyCh    <-chan struct{}
	readSnap    func() (payload any, terminal bool)
	closeReason func() string
}

// pairingSSEWriter serializes deduplicated snapshot, keepalive, and terminal
// closed frames onto an HTTP SSE response.
type pairingSSEWriter struct {
	w        *echo.Response
	cfg      pairingSSEConfig
	mu       sync.Mutex
	done     bool
	lastData []byte
}

func (sw *pairingSSEWriter) finish() {
	sw.mu.Lock()
	sw.done = true
	sw.mu.Unlock()
}

func (sw *pairingSSEWriter) writeSnap(payload any) error {
	buf, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if bytes.Equal(buf, sw.lastData) {
		return nil
	}
	sw.lastData = buf
	sw.mu.Lock()
	err = writeSSEData(sw.w, "snapshot", "", buf)
	if err == nil {
		flush(sw.w)
	}
	sw.mu.Unlock()
	return err
}

func (sw *pairingSSEWriter) emitSnap() (terminal bool, err error) {
	payload, term := sw.cfg.readSnap()
	return term, sw.writeSnap(payload)
}

func (sw *pairingSSEWriter) writeClosed(reason string) error {
	if reason != api.SubscribeClosedSessionEnded {
		// Flush a final keySent:true snapshot so holder clients always warn
		// when shutdown or logout arrives right after the seed left.
		if payload, _ := sw.cfg.readSnap(); payload != nil {
			if ds, ok := payload.(api.DevicePairSnapshot); ok && ds.KeySent {
				_ = sw.writeSnap(ds)
			}
		}
	}
	sw.mu.Lock()
	_ = writeSSEEvent(sw.w, "closed", "", api.SubscribeClosed{Reason: reason})
	flush(sw.w)
	sw.mu.Unlock()
	return nil
}

func (sw *pairingSSEWriter) runKeepalive(ctx context.Context) {
	t := time.NewTicker(keepaliveInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sw.mu.Lock()
			if sw.done {
				sw.mu.Unlock()
				return
			}
			_, err := sw.w.Write([]byte(": keepalive\n\n"))
			if err == nil {
				flush(sw.w)
			}
			sw.mu.Unlock()
			if err != nil {
				return
			}
		}
	}
}

func streamPairingSSE(c echo.Context, cfg pairingSSEConfig) error {
	w := c.Response()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if err := writeSSEEvent(w, "ready", "", api.SubscribeReady{}); err != nil {
		return nil
	}
	flush(w)

	waitCtx, cancelWait := mergeCtx(c.Request().Context(), cfg.sessionCtx)
	defer cancelWait()

	sw := &pairingSSEWriter{w: w, cfg: cfg}
	defer sw.finish()

	if reason := cfg.closeReason(); reason != "" {
		return sw.writeClosed(reason)
	}
	if terminal, err := sw.emitSnap(); err != nil {
		return nil
	} else if terminal {
		return sw.writeClosed(api.SubscribeClosedSessionEnded)
	}

	go sw.runKeepalive(waitCtx)

	for {
		select {
		case <-cfg.notifyCh:
			if reason := cfg.closeReason(); reason != "" {
				return sw.writeClosed(reason)
			}
			if terminal, err := sw.emitSnap(); err != nil {
				return nil
			} else if terminal {
				return sw.writeClosed(api.SubscribeClosedSessionEnded)
			}
		case <-waitCtx.Done():
			if reason := cfg.closeReason(); reason != "" {
				return sw.writeClosed(reason)
			}
			return nil
		}
	}
}
