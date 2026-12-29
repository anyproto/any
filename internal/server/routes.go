package server

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	_ "net/http/pprof"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"github.com/anyproto/any-sync/app/logger"
	"go.uber.org/zap"

	"github.com/anyproto/any/internal/api"
)

// teardownWriteGrace is how long a gated response may keep writing once
// teardown cancels the engine (a stream's terminal frame fits in it).
const teardownWriteGrace = time.Second

// recoverLog surfaces recovered panics (which otherwise render as a bare
// "internal error" 500 with nothing in the log) through the app logger with
// the full stack.
var recoverLog = logger.NewNamed("recover")

// isRawBodyRoute reports the routes whose body is a file, not JSON: file
// attach, the account avatar and the local store import.
func isRawBodyRoute(path string) bool {
	switch path {
	case "/v1/spaces/:spaceId/objects/:objectId/files", "/v1/account/icon", "/v1/local/import":
		return true
	}
	return false
}

// hasBody reports whether req carries body bytes. A chunked body states
// no length, so one byte is peeked and the body left whole; only a clean
// EOF means empty.
func hasBody(req *http.Request) bool {
	if req.ContentLength >= 0 {
		return req.ContentLength > 0
	}
	br := bufio.NewReader(req.Body)
	_, err := br.Peek(1)
	req.Body = struct {
		io.Reader
		io.Closer
	}{br, req.Body}
	return !errors.Is(err, io.EOF)
}

// requireJSONBody answers 415 for a body not declared application/json.
// Handlers parse JSON whatever the header says, and a browser sends the
// other types cross-site with no preflight.
func requireJSONBody(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		req := c.Request()
		switch {
		case bareType(req.Header.Get(echo.HeaderContentType)) == echo.MIMEApplicationJSON:
		case req.Method == http.MethodGet, req.Method == http.MethodHead:
		case isRawBodyRoute(c.Path()):
		case hasBody(req):
			return writeError(c, http.StatusUnsupportedMediaType, "request.unsupported_media_type",
				"unsupported Content-Type, expected application/json", nil)
		}
		return next(c)
	}
}

// writeNotOpen refuses a call that needs an open account; w is the login
// that waits, nil when none does.
func writeNotOpen(c echo.Context, w *loginWait) error {
	if w != nil {
		return writeError(c, http.StatusServiceUnavailable, "auth.login_pending",
			"the account is logging in: the server waits for its first sync from a sync node or another device of the account — follow GET /v1/auth?wait=<revision>", nil)
	}
	return writeError(c, http.StatusUnauthorized, "auth.required",
		"no account authorized — POST /v1/auth first", nil)
}

func buildEcho(d *deps) *echo.Echo {
	e := echo.New()
	e.HideBanner = true
	e.HidePort = true
	e.HTTPErrorHandler = errorHandler

	e.Use(middleware.RecoverWithConfig(middleware.RecoverConfig{
		LogErrorFunc: func(c echo.Context, err error, stack []byte) error {
			recoverLog.Error("panic recovered",
				zap.String("method", c.Request().Method),
				zap.String("path", c.Request().URL.Path),
				zap.Error(err),
				zap.ByteString("stack", stack),
			)
			return err
		},
	}))
	e.Use(middleware.RequestID())
	if d.cfg.Auth.RequireTokens {
		e.Use(requireLocalHost)
	}
	e.Use(serverTimingMiddleware)
	// Desktop-shell webview origins (any-ui PR-095 / PR #162): the bundled
	// SPA runs at a custom-scheme origin and must pass browser-side CORS to
	// reach this loopback API (REST + SSE). Fixed allowlist — no remote web
	// page can ever carry these origins (custom schemes are unclaimable by
	// web content; RFC 6761 pins `.localhost` to loopback); a local process
	// is gated by its token, not by CORS (docs/32-local-auth.md). No-op for
	// requests without an Origin header (curl / CLI / same-origin).
	e.Use(middleware.CORSWithConfig(middleware.CORSConfig{
		AllowOrigins: []string{
			"tauri://localhost",      // macOS / Linux webview
			"http://tauri.localhost", // Windows webview
			"http://localhost:5173",  // tauri dev (Vite, plain http)
			"http://127.0.0.1:5173",
		},
		// Range lets the webview issue ranged file-content downloads
		// (GET /v1/spaces/:spaceId/files/:fileId/content); the control
		// token is what the shell's webview logs a managed server in
		// with (docs/08-clients.md § 14).
		AllowHeaders: []string{echo.HeaderContentType, echo.HeaderAccept, echo.HeaderAuthorization, "Range", api.ControlTokenHeader},
		// Retry-After of 409 space.not_pushed: a browser hides a response
		// header from a cross-origin page unless it is exposed.
		ExposeHeaders: []string{echo.HeaderRetryAfter},
	}))
	// Global body cap for the JSON API. A raw body streams without
	// buffering, so a byte cap would truncate it.
	e.Use(middleware.BodyLimitWithConfig(middleware.BodyLimitConfig{
		Skipper: func(c echo.Context) bool { return isRawBodyRoute(c.Path()) },
		Limit:   "1M",
	}))
	e.Use(httpLogMiddleware())
	// After CORS, so a webview can read a refusal; before the engine gate.
	e.Use(d.checkToken)

	v1 := e.Group("/v1")
	v1.Use(requireJSONBody)
	// Unauthorized guard + engine gate: while an engine is live
	// (deps.ready) every request runs inside the gate, so a teardown
	// (shutdown, logout, account switch) drains it before the engine
	// fields change — SDK-backed handlers see one engine for their
	// whole lifetime and never a nil sdk. Without one, every /v1 route
	// except the meta set and the /v1/auth routes rejects with 401
	// auth.required — 503 auth.login_pending while the engine is a
	// login waiting for its first sync, which serves only
	// DELETE /v1/account/deletion and POST /v1/account/access-code.
	// Group middleware applies to routes registered after Use — keep
	// this above the route registrations.
	//
	// The exempt routes run OUTSIDE the gate on purpose: /v1/auth and
	// /v1/shutdown are the ones that initiate a teardown, and a
	// teardown waits for the gate to drain. A waiting login's exempt
	// account calls run outside it too: there is no live engine to gate.
	v1.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			switch c.Path() {
			case "/v1/health", "/v1/shutdown", "/v1/openapi.json", "/v1/auth", "/v1/auth/derive", "/v1/auth/login",
				"/v1/auth/pair", "/v1/auth/pair/:id", "/v1/auth/pair/:id/subscribe",
				"/v1/auth/pair/:id/code", "/v1/auth/pair/:id/confirm", "/v1/auth/pair/:id/claim",
				"/v1/tokens", "/v1/local-discovery":
				return next(c)
			}
			if h := d.enterGate(); h != nil {
				defer d.gate.leave(h)
				// Bind the request to the engine: teardown cancels the
				// engine ctx, and every SDK call takes the request ctx,
				// so in-flight work unwinds instead of holding the
				// drain open. shutdownCtx is stable inside the gate.
				// A write parked on a peer that stopped reading ignores the
				// ctx, so teardown also sets a write deadline — never once
				// the request is over: the connection may serve the next.
				if engCtx := d.shutdownCtx; engCtx != nil {
					ctx, cancel := context.WithCancel(c.Request().Context())
					resp := c.Response()
					var mu sync.Mutex
					finished := false
					stop := context.AfterFunc(engCtx, func() {
						cancel()
						mu.Lock()
						defer mu.Unlock()
						if !finished {
							_ = http.NewResponseController(resp).SetWriteDeadline(time.Now().Add(teardownWriteGrace))
						}
					})
					defer func() {
						if !stop() {
							mu.Lock()
							finished = true
							mu.Unlock()
						}
					}()
					defer cancel()
					c.SetRequest(c.Request().WithContext(ctx))
				}
				return next(c)
			}
			w := d.login.Load()
			if w != nil {
				// Account routes a waiting login serves: reverting a pending
				// deletion, or redeeming an access code that grants a sync plan.
				if c.Path() == "/v1/account/deletion" && c.Request().Method == http.MethodDelete {
					return d.accountDeletionRevertWaiting(c, w)
				}
				if c.Path() == "/v1/account/access-code" && c.Request().Method == http.MethodPost {
					return d.accountRedeemAccessCodeWaiting(c, w)
				}
			}
			return writeNotOpen(c, w)
		}
	})
	v1.GET("/health", d.health)
	v1.POST("/shutdown", d.shutdownHandler)
	v1.GET("/openapi.json", serveOpenAPI)
	// Registered before the tech-space guard: the auth routes take no
	// spaceId, and the guard's engine read belongs inside the gate.
	registerAuthRoutes(v1, d)
	// Exempt from the guard too: the host mints before the first login.
	v1.POST("/tokens", d.tokenCreate, requireLocalHost)
	// The local-discovery switch is exempt from the guard like /v1/auth:
	// the host states it BEFORE the first boot, so that boot starts
	// discovery in the right state (local_discovery.go). The handlers
	// enter the gate themselves when an engine is live.
	v1.GET("/local-discovery", d.localDiscoveryGet)
	v1.PUT("/local-discovery", d.localDiscoverySet)

	v1.Use(d.techSpaceRouteGuard)

	registerAccountRoutes(v1, d)
	registerKeyRoutes(v1, d)
	registerKeyRequestRoutes(v1, d)
	registerSpaceRoutes(v1, d)
	// Per-space bundles registry (handlers_bundles.go) — what clients
	// have installed into a space.
	registerBundleRoutes(v1, d)

	// Account-wide sync-status subscribe sits outside the space group:
	// the SDK's Service.SubscribeStatus delivers every known space's
	// rollup transitions on one stream, so it has no :spaceId scope.
	v1.GET("/sync-status/subscribe", d.syncStatusSubscribe)

	// Account-wide p2p (local network) snapshot — listener, discovery
	// possibility, every known LAN peer. Account-scoped like
	// sync-status/subscribe.
	v1.GET("/debug/p2p", d.debugP2P)

	// Account-wide dataset discovery: the tech-space system datasets
	// (spaces, profile) that back the generic space-list query/subscribe.
	// Account-scoped, so like sync-status/subscribe it sits outside the
	// per-space group.
	v1.GET("/datasets", d.systemDatasets)

	// Account-global identities directory: every account identity this
	// account has encountered (profiles + the spaces where each was
	// seen), backed by SDK.Identities(). Account-scoped — no :spaceId —
	// so like sync-status/subscribe it sits outside the space group.
	registerIdentitiesRoutes(v1, d)

	// Account-global device registry: one tech-space row per device
	// (peer) of this account, with per-app install flags and the
	// active-instance claims (SYN-165). Account-scoped — no :spaceId —
	// so like sync-status/subscribe it sits outside the space group.
	// See docs/23-devices.md.
	registerDevicesRoutes(v1, d)

	// The usecase catalog: the server's embedded well-known bundles and
	// the one-call setup of a usecase into a space, dependencies
	// included. Account-scoped — the catalog belongs to the server —
	// so it sits outside the space group like /v1/devices. See
	// docs/28-well-known-bundles.md.
	registerCatalogRoutes(v1, d)

	// Account-wide file-cache controls: local bytes held by file
	// content across ALL spaces (SDK-level, not per-space), so like
	// sync-status/subscribe they sit outside the space group. See
	// docs/17-files.md § Cache.
	v1.GET("/files/cache", d.fileCacheGet)
	v1.POST("/files/cache/free", d.fileCacheFree)
	v1.POST("/files/cache/sweep", d.fileCacheSweep)

	// Account-wide event bus: an in-memory, at-most-once broadcast
	// channel (agent → UI navigation, process progress, …). Not space
	// data — no :spaceId scope, no SDK/dataset backing, nothing stored;
	// account/space scopes bridge onto the SDK pub/sub. Sits outside
	// the space group like sync-status/subscribe. See docs/21-events.md.
	v1.POST("/events", d.eventsPublish)
	v1.GET("/events/subscribe", d.eventsSubscribe)

	// Process helper over the event bus: register/progress/finish emit
	// process.* events on the caller's chosen scope, cancel addresses
	// the owner, GET is the in-memory last-event-wins view. Nothing
	// stored — same account-scoped placement as /events. Static
	// segments (a future /processes/subscribe) must register before
	// the :id wildcards. See docs/22-processes.md.
	v1.GET("/processes", d.processesList)
	v1.POST("/processes", d.processRegister)
	v1.POST("/processes/:id/progress", d.processProgress)
	v1.POST("/processes/:id/finish", d.processFinish)
	v1.POST("/processes/:id/cancel", d.processCancel)

	// Local store: device-local, non-CRDT any-store collections in the
	// SDK's sdk.db under the "l_" tag — query/aggregate power without
	// sync. Consumer-side like /search and /events, account-scoped (a
	// space-scoped collection is addressed in the body), so it sits
	// outside the space group. 409 local.disabled when local.enabled is
	// false (deps.local == nil).
	registerLocalRoutes(v1, d)

	// Account-wide push notifications: device-token registration and
	// the server-held topic subscriptions (SYN-47). The push server
	// identifies the caller by account on the secure channel, so the
	// surface has no :spaceId scope — it sits outside the space group
	// like sync-status/subscribe. 409 push.disabled when no push node
	// is configured (deps.push == nil).
	v1.POST("/push/token", d.pushTokenSet)
	v1.GET("/push/token", d.pushTokenStatus)
	v1.DELETE("/push/token", d.pushTokenRevoke)
	v1.GET("/push/subscriptions", d.pushSubscriptions)

	// The /ui debug harness is mounted only when enabled (default on).
	// App-embedded boots run headless (embedded.Start sets this false),
	// so /ui and /ui/ 404 there. See `webUI` in docs/05-config.md.
	if d.cfg.WebUIEnabled() {
		registerUIRoutes(e)
	}

	e.GET("/debug/pprof/*", echo.WrapHandler(http.DefaultServeMux))

	return e
}
