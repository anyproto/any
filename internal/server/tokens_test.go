package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	anysyncsdk "github.com/anyproto/any-sync-sdk"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
)

// tokenServer is an offline server with no account and no listener of its
// own. owner opens the control routes: the control token on a managed
// server, the server's own token on a standalone one.
type tokenServer struct {
	d     *deps
	e     *echo.Echo
	owner map[string]string
}

func newTokenServer(t *testing.T, mode string, required bool) *tokenServer {
	t.Helper()
	d := newUnauthorizedDeps(t)
	d.cfg.Network, _ = placeholderNetwork(t)
	d.cfg.P2P.Enabled = new(bool)
	d.cfg.Mode, d.cfg.Auth.RequireTokens = mode, required
	s := &tokenServer{d: d, e: buildEcho(d)}
	if mode == config.ModeManaged {
		d.controlToken = mintToken()
		s.owner = map[string]string{api.ControlTokenHeader: d.controlToken}
	} else {
		s.owner = bearer(d.tokens.issue(&apiToken{owner: true}))
	}
	return s
}

func bearer(token string) map[string]string {
	return map[string]string{echo.HeaderAuthorization: "Bearer " + token}
}

// call sends a request the way a local client does: the Host is loopback.
func (s *tokenServer) call(t testing.TB, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return doJSONH(t, s.e, method, "http://"+api.DefaultListenAddr+path, body, headers)
}

func (s *tokenServer) login(t *testing.T, body string) api.AuthResponse {
	t.Helper()
	rec := s.call(t, http.MethodPost, "/v1/auth", body, s.owner)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body)
	var out api.AuthResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	return out
}

func (s *tokenServer) mint(t *testing.T, body string) map[string]string {
	t.Helper()
	rec := s.call(t, http.MethodPost, "/v1/tokens", body, s.owner)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body)
	var out api.TokenResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.Regexp(t, "^[0-9a-f]{64}$", out.Token)
	return bearer(out.Token)
}

// refusal is the token code a reply carries, "" when the check let the call
// through.
func refusal(rec *httptest.ResponseRecorder) string {
	var env api.ErrorEnvelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	switch code := env.Error.Code; code {
	case "token.invalid", "token.forbidden", "control.forbidden":
		return fmt.Sprintf("%d %s", rec.Code, code)
	case "auth.required":
		if strings.Contains(env.Error.Message, "token cannot be checked") {
			return unchecked // the engine gate has the code too
		}
	}
	return ""
}

const (
	invalid   = "401 token.invalid"
	unchecked = "401 auth.required" // an unknown token while no account is open
	forbidden = "403 token.forbidden"
	noControl = "403 control.forbidden"
)

// TestToken_EveryRoute sends every route of the access table no token, a
// wrong one, an app token and the owner's credential.
func TestToken_EveryRoute(t *testing.T) {
	for _, mode := range []string{config.ModeStandalone, config.ModeManaged} {
		for _, required := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, required=%v", mode, required), func(t *testing.T) {
				s := newTokenServer(t, mode, required)
				app := bearer(s.d.tokens.issue(&apiToken{}))
				managed := mode == config.ModeManaged

				// A call without a token, and what the owner's credential is
				// worth where no owner is asked for.
				none := ""
				if required {
					none = invalid
				}
				for route, access := range routeAccessRules {
					method, pattern, _ := strings.Cut(route, " ")
					if required && strings.HasPrefix(pattern, "/ui") {
						assert.Equal(t, http.StatusNotFound, s.call(t, method, pattern, "", app).Code, "%s sends no token", route)
						continue
					}
					// want lists: no token, an app token, the owner's credential.
					var want [3]string
					switch {
					case access.rule == accessPublic:
					case access.rule == accessControl && managed:
						want = [3]string{noControl, noControl, ""}
					case access.rule == accessControl:
						want = [3]string{none, forbidden, ""}
					case managed:
						want = [3]string{none, "", none}
					default:
						want = [3]string{none, "", ""}
					}
					path := strings.Replace(pattern, "/debug/pprof/*", "/debug/pprof/cmdline", 1)
					// A field no body has, so a call that passes creates nothing.
					call := func(headers map[string]string) string {
						return refusal(s.call(t, method, path, `{"nope":1}`, headers))
					}
					assert.Equal(t, want[0], call(nil), "%s: no token", route)
					assert.Equal(t, unchecked, call(bearer("wrong")), "%s: wrong token", route)
					assert.Equal(t, want[1], call(app), "%s: app token", route)
					assert.Equal(t, want[2], call(s.owner), "%s: owner", route)
				}
			})
		}
	}
}

// TestToken_Malformed: an Authorization header with anything but one known
// Bearer token is refused, also while tokens are optional.
func TestToken_Malformed(t *testing.T) {
	s := newTokenServer(t, config.ModeManaged, false)
	good := s.d.tokens.issue(&apiToken{})
	for _, header := range []string{"Bearer", "Bearer ", good, "Basic " + good, "Bearer  " + good, "Bearer " + good + "x", "Bearer " + strings.ToUpper(good), "Bearer " + s.d.controlToken} {
		rec := s.call(t, http.MethodGet, "/v1/auth", "", map[string]string{echo.HeaderAuthorization: header})
		assert.Equal(t, unchecked, refusal(rec), "%q", header)
		assert.NotContains(t, rec.Body.String(), good)
	}
	rec := s.call(t, http.MethodGet, "/v1/auth", "", map[string]string{echo.HeaderAuthorization: "bearer " + good})
	assert.Equal(t, http.StatusOK, rec.Code, "the scheme has no case: %s", rec.Body)

	// A wrong token beside the right control token is still a wrong token.
	both := map[string]string{echo.HeaderAuthorization: "Bearer nope", api.ControlTokenHeader: s.d.controlToken}
	assert.Equal(t, unchecked, refusal(s.call(t, http.MethodDelete, "/v1/auth", "", both)))
	s.login(t, `{}`)
	assert.Equal(t, invalid, refusal(s.call(t, http.MethodDelete, "/v1/auth", "", both)))
}

// TestToken_Unrouted: a path or a method no route takes is a 404 to every
// caller, and so is a route without a rule.
func TestToken_Unrouted(t *testing.T) {
	for _, required := range []bool{false, true} {
		s := newTokenServer(t, config.ModeStandalone, required)
		s.e.GET("/v1/unruled", func(c echo.Context) error { return c.NoContent(http.StatusNoContent) })
		app := bearer(s.d.tokens.issue(&apiToken{}))
		for _, route := range []string{"GET /", "GET /nope", "GET /v1", "GET /v1/nope", "GET /v1/unruled", "DELETE /v1/health", "POST /ui"} {
			method, path, _ := strings.Cut(route, " ")
			for _, headers := range []map[string]string{nil, app, s.owner} {
				rec := s.call(t, method, path, "", headers)
				assert.Equal(t, http.StatusNotFound, rec.Code, "%s: %s", route, rec.Body)
			}
		}
	}
}

// TestToken_Create covers POST /v1/tokens before an account is open.
func TestToken_Create(t *testing.T) {
	s := newTokenServer(t, config.ModeManaged, true)
	for body, code := range map[string]string{
		`{}`:                       "request.missing_field",
		`{"name":" "}`:             "request.missing_field",
		`{"name":"a","spaces":[]}`: "request.unknown_field",
	} {
		rec := s.call(t, http.MethodPost, "/v1/tokens", body, s.owner)
		assert.Equal(t, http.StatusBadRequest, rec.Code, body)
		assert.Equal(t, code, errCode(t, rec.Body.Bytes()), body)
	}
	rec := s.call(t, http.MethodPost, "/v1/tokens", `{"name":"bao","tiedToAccount":true}`, s.owner)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, "auth.required", errCode(t, rec.Body.Bytes()))
	assert.Empty(t, s.d.tokens.byHash)

	one, two := s.mint(t, `{"name":"bao"}`), s.mint(t, `{"name":"any-ui"}`)
	assert.NotEqual(t, one, two)
	for _, app := range []map[string]string{one, two} {
		assert.Equal(t, http.StatusOK, s.call(t, http.MethodGet, "/v1/auth", "", app).Code)
	}
	for hash := range s.d.tokens.byHash {
		assert.NotContains(t, one[echo.HeaderAuthorization]+two[echo.HeaderAuthorization], fmt.Sprintf("%x", hash))
	}
}

// TestToken_EndsWithTheAccount: a tied token ends on logout and on a switch,
// also for the same account opened again; the others keep working. A key works
// with its own account only.
func TestToken_EndsWithTheAccount(t *testing.T) {
	for _, required := range []bool{false, true} {
		s := newTokenServer(t, config.ModeManaged, required)
		app := s.mint(t, `{"name":"any-ui"}`)
		first := s.login(t, `{}`)
		key, _ := s.key(t, "")
		account := func(headers map[string]string) int {
			return s.call(t, http.MethodGet, "/v1/account", "", headers).Code
		}
		ended := func(headers map[string]string) string {
			return refusal(s.call(t, http.MethodGet, "/v1/account", "", headers))
		}
		tied := s.mint(t, `{"name":"bao","tiedToAccount":true}`)
		require.Equal(t, http.StatusOK, account(tied))
		require.Equal(t, http.StatusOK, account(app))

		require.Equal(t, http.StatusNoContent, s.call(t, http.MethodDelete, "/v1/auth", "", s.owner).Code)
		for _, path := range []string{"/v1/health", "/v1/auth", "/v1/account"} {
			assert.Equal(t, unchecked, refusal(s.call(t, http.MethodGet, path, "", tied)), path)
		}
		rec := s.call(t, http.MethodGet, "/v1/account", "", app)
		assert.Equal(t, "auth.required", errCode(t, rec.Body.Bytes()))

		s.login(t, `{"mnemonic":"`+first.Mnemonic+`"}`)
		waitOpen(t, s.d)
		assert.Equal(t, invalid, ended(tied), "the same account, opened again")
		assert.Equal(t, http.StatusOK, account(app))

		tied = s.mint(t, `{"name":"bao","tiedToAccount":true}`)
		require.Equal(t, http.StatusOK, account(tied))
		otherPhrase, otherId := otherMnemonic(t)
		s.d.firstSync = func(context.Context, *anysyncsdk.SDK) error { return nil }
		require.Equal(t, otherId, s.login(t, `{"replace":true,"mnemonic":"`+otherPhrase+`"}`).AccountId)
		waitOpen(t, s.d)
		assert.Equal(t, invalid, ended(tied), "another account")
		assert.Equal(t, invalid, ended(key), "another account")
		assert.Empty(t, s.ok(t, http.MethodGet, "/v1/keys", "", s.owner)["keys"])
		assert.Equal(t, http.StatusOK, account(app))

		s.login(t, `{"replace":true,"mnemonic":"`+first.Mnemonic+`"}`)
		waitOpen(t, s.d)
		assert.Equal(t, http.StatusOK, account(key))
	}
}

func waitOpen(t *testing.T, d *deps) {
	t.Helper()
	require.Eventually(t, d.ready.Load, time.Minute, 10*time.Millisecond, "the account never opened")
}

// TestToken_WaitingLogin: the two account routes a login serves while it
// waits for its first sync are checked like the others, and it is no open
// account to tie a token to.
func TestToken_WaitingLogin(t *testing.T) {
	phrase, _ := otherMnemonic(t)
	for _, mode := range []string{config.ModeStandalone, config.ModeManaged} {
		s := newTokenServer(t, mode, true)
		s.d.firstSync = func(ctx context.Context, _ *anysyncsdk.SDK) error { <-ctx.Done(); return ctx.Err() }
		require.NotNil(t, s.login(t, `{"mnemonic":"`+phrase+`"}`).Login)
		app := s.mint(t, `{"name":"any-ui"}`)

		rec := s.call(t, http.MethodPost, "/v1/tokens", `{"name":"bao","tiedToAccount":true}`, s.owner)
		assert.Equal(t, "auth.login_pending", errCode(t, rec.Body.Bytes()))

		const redeem = "/v1/account/access-code"
		assert.Equal(t, invalid, refusal(s.call(t, http.MethodPost, redeem, `{}`, nil)))
		assert.Equal(t, unchecked, refusal(s.call(t, http.MethodPost, redeem, `{}`, bearer("wrong"))))
		rec = s.call(t, http.MethodPost, redeem, `{}`, app)
		assert.Equal(t, "request.missing_field", errCode(t, rec.Body.Bytes()), "the handler answered: %s", rec.Body)

		none, wrongKey := invalid, forbidden
		if mode == config.ModeManaged {
			none, wrongKey = noControl, noControl
		}
		assert.Equal(t, none, refusal(s.call(t, http.MethodDelete, "/v1/account/deletion", "", nil)))
		assert.Equal(t, wrongKey, refusal(s.call(t, http.MethodDelete, "/v1/account/deletion", "", app)))
	}
}

// TestToken_Health: with tokens required, a caller without one learns the
// status, the version and that it needs one.
func TestToken_Health(t *testing.T) {
	health := func(s *tokenServer, headers map[string]string) map[string]any {
		rec := s.call(t, http.MethodGet, "/v1/health", "", headers)
		require.Equal(t, http.StatusOK, rec.Code)
		var out map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
		return out
	}
	for _, mode := range []string{config.ModeStandalone, config.ModeManaged} {
		s := newTokenServer(t, mode, true)
		s.d.networkId = "the network"
		account := s.login(t, `{}`).AccountId
		app := bearer(s.d.tokens.issue(&apiToken{}))

		public := health(s, nil)
		assert.Len(t, public, 3, "%v", public)
		assert.Equal(t, "ok", public["status"])
		assert.NotEmpty(t, public["version"])
		assert.Equal(t, true, public["tokensRequired"])

		full := health(s, app)
		assert.Equal(t, account, full["account"])
		assert.Equal(t, "the network", full["networkId"])
		assert.Equal(t, true, full["tokensRequired"])

		s.d.cfg.Auth.RequireTokens = false
		open := health(s, nil)
		assert.Equal(t, account, open["account"])
		assert.Equal(t, false, open["tokensRequired"])
	}
}

// TestToken_Host: with tokens required, only a loopback Host is served.
func TestToken_Host(t *testing.T) {
	for _, required := range []bool{false, true} {
		s := newTokenServer(t, config.ModeManaged, required)
		app := bearer(s.d.tokens.issue(&apiToken{}))
		for host, local := range map[string]bool{
			"127.0.0.1:2046": true, "127.0.0.1": true, "127.9.9.9:1": true, "localhost:2046": true, "LocalHost": true,
			"[::1]:2046": true, "[::1]": true,
			"": false, "example.com": false, "example.com:2046": false, "127.0.0.1.example.com": false, "localhost.example.com:2046": false,
			"192.168.1.2:2046": false, "0.0.0.0:2046": false, "[::]:2046": false, "localhost@example.com": false,
		} {
			for _, target := range []string{"GET /v1/health", "GET /v1/auth", "GET /nope", "GET /debug/pprof/cmdline", "OPTIONS /v1/auth"} {
				method, path, _ := strings.Cut(target, " ")
				req := httptest.NewRequest(method, path, nil)
				req.Host = host
				req.Header.Set(echo.HeaderAuthorization, app[echo.HeaderAuthorization])
				rec := httptest.NewRecorder()
				s.e.ServeHTTP(rec, req)
				refused := rec.Code == http.StatusForbidden && strings.Contains(rec.Body.String(), "request.foreign_host")
				assert.Equal(t, required && !local, refused, "required=%v %s Host %q: %d %s", required, target, host, rec.Code, rec.Body)
			}
		}
	}
}

// TestToken_HostWhileOptional: a web page that reaches a standalone server
// under its own domain gets no token and no key, which would still work later.
func TestToken_HostWhileOptional(t *testing.T) {
	s := newTokenServer(t, config.ModeStandalone, false)
	s.login(t, `{}`)
	_, id := s.key(t, "")
	s.ask(t, askBody, nil)
	request := s.listed(t).Requests[0].Id
	page := "http://page.example:2046"
	for _, call := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/tokens", `{"name":"x"}`},
		{http.MethodPost, "/v1/keys", `{"name":"x","fullAccess":true}`},
		{http.MethodPut, "/v1/keys/" + id, `{"name":"x","fullAccess":true}`},
		{http.MethodPut, "/v1/key-requests/" + request, `{"decision":"allow","allSpaces":"write"}`},
	} {
		rec := doJSONH(t, s.e, call.method, page+call.path, call.body, nil)
		assert.Equal(t, http.StatusForbidden, rec.Code, "%s %s: %s", call.method, call.path, rec.Body)
		assert.Contains(t, rec.Body.String(), "request.foreign_host")
		assert.Equal(t, 2, s.call(t, call.method, call.path, call.body, nil).Code/100, "%s %s", call.method, call.path)
	}
	assert.Equal(t, http.StatusOK, doJSONH(t, s.e, http.MethodGet, page+"/v1/spaces", "", nil).Code)
}

// TestToken_CORS: the shell's webview may send a token, its preflight has
// none, and a refusal is readable by it.
func TestToken_CORS(t *testing.T) {
	s := newTokenServer(t, config.ModeManaged, true)
	rec := s.call(t, http.MethodOptions, "/v1/spaces", "", map[string]string{
		echo.HeaderOrigin:                      desktopOrigin,
		echo.HeaderAccessControlRequestMethod:  http.MethodPost,
		echo.HeaderAccessControlRequestHeaders: "authorization,content-type",
	})
	assert.Equal(t, http.StatusNoContent, rec.Code, rec.Body)
	assert.Equal(t, desktopOrigin, rec.Header().Get(echo.HeaderAccessControlAllowOrigin))
	assert.Contains(t, rec.Header().Get(echo.HeaderAccessControlAllowHeaders), echo.HeaderAuthorization)

	rec = s.call(t, http.MethodGet, "/v1/spaces", "", map[string]string{echo.HeaderOrigin: desktopOrigin})
	assert.Equal(t, invalid, refusal(rec))
	assert.Equal(t, desktopOrigin, rec.Header().Get(echo.HeaderAccessControlAllowOrigin))

	rec = s.call(t, http.MethodOptions, "/v1/spaces", "", map[string]string{
		echo.HeaderOrigin: "https://example.com", echo.HeaderAccessControlRequestMethod: http.MethodPost,
	})
	assert.Empty(t, rec.Header().Get(echo.HeaderAccessControlAllowOrigin))
}

// TestToken_NeverLogged runs itself in a child process, which sends requests
// with tokens and file links, served, refused and panicking, and reads all it
// printed.
func TestToken_NeverLogged(t *testing.T) {
	const childEnv = "ANY_TEST_TOKEN_SECRETS"
	if file := os.Getenv(childEnv); file != "" {
		require.NoError(t, os.WriteFile(file, []byte(strings.Join(tokenLogChild(t), "\n")), 0o600))
		return
	}
	file := filepath.Join(t.TempDir(), "secrets")
	cmd := exec.Command(os.Args[0], "-test.run=^TestToken_NeverLogged$", "-test.v")
	cmd.Env = append(os.Environ(), childEnv+"="+file)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	printed := string(out)
	for _, line := range []string{"panic recovered", "app token created", "key created", "key changed", "key revoked", "/v1/shutdown", iconPath} {
		require.Contains(t, printed, line, "the log is not in the output")
	}
	secrets, err := os.ReadFile(file)
	require.NoError(t, err)
	for _, secret := range strings.Split(string(secrets), "\n") {
		require.GreaterOrEqual(t, len(secret), 16)
		assert.NotContains(t, printed, secret)
	}
}

// tokenLogChild returns the secrets it used; the replies have none of them.
func tokenLogChild(t *testing.T) []string {
	s := newTokenServer(t, config.ModeManaged, true)
	s.e.GET("/v1/boom", func(echo.Context) error { panic("boom") })
	routeAccessRules["GET /v1/boom"] = routeAccess{rule: accessFull}
	app := s.mint(t, `{"name":"any-ui"}`)
	s.login(t, `{}`)
	key, id := s.key(t, `,"fullAccess":true`)
	secrets := []string{strings.TrimPrefix(app[echo.HeaderAuthorization], "Bearer "), s.d.controlToken, "a-wrong-secret-token",
		strings.TrimPrefix(key[echo.HeaderAuthorization], "Bearer "), s.sig(iconPath), "a-wrong-link-signature"}
	s.ok(t, http.MethodPut, "/v1/keys/"+id, `{"name":"a tool","fullAccess":true}`, s.owner)
	defer func() { s.ok(t, http.MethodDelete, "/v1/keys/"+id, "", s.owner) }()
	const iconRoute = "GET " + iconPath + "?sig="
	for route, headers := range map[string]map[string]string{
		"GET /v1/keys":                       s.owner,
		"GET /v1/keys/me":                    key,
		"GET /v1/spaces":                     key,
		"GET /v1/boom?sig=" + secrets[4]:     app,
		iconRoute + secrets[4]:               nil,
		iconRoute + secrets[5]:               nil,
		"GET /v1/auth":                       app,
		"GET /v1/health":                     bearer(secrets[2]),
		"DELETE /v1/auth/login":              app,
		"POST /v1/shutdown":                  s.owner,
		"PUT /v1/local-discovery":            s.owner,
		"GET /debug/pprof/goroutine?debug=2": app,
		"GET /debug/pprof/cmdline":           app,
	} {
		method, path, _ := strings.Cut(route, " ")
		reply := s.call(t, method, path, "", headers).Body.String()
		for _, secret := range secrets {
			assert.NotContains(t, reply, secret, route)
		}
	}
	return secrets
}
