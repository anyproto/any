package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"

	"github.com/labstack/echo/v4"
	"go.uber.org/zap"

	"github.com/anyproto/any/internal/api"
)

type apiToken struct {
	// owner marks the standalone server's own token (servertoken.go), the
	// one Bearer token that opens the accessControl routes.
	owner bool
	// session is the context the token ends with, its engine's or one under
	// it; nil for a token that outlives the account.
	session context.Context
	key     *apiKey
}

func (t *apiToken) opens(access routeAccess, spaceId string) bool {
	switch access.rule {
	case accessControl:
		return t.owner
	case accessAnyToken:
		return true
	case accessSpaceRead, accessSpaceWrite:
		return t.limits().allows(spaceId, access.rule)
	}
	return t.limits() == nil
}

// limits returns the key when it is a limited one; nil for full access.
func (t *apiToken) limits() *apiKey {
	if t == nil || t.key == nil || t.key.FullAccess {
		return nil
	}
	return t.key
}

// tokenStore holds the app tokens and the server's own by hash, in memory
// only. A tied token ends with its engine's context, so a teardown neither
// calls the store nor waits for it.
type tokenStore struct {
	mu     sync.RWMutex
	byHash map[string]*apiToken
}

// issue mints a token that stands for t. Its text is returned and not kept.
func (s *tokenStore) issue(t *apiToken) string {
	text := mintToken()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byHash == nil {
		s.byHash = map[string]*apiToken{}
	}
	s.byHash[hashToken(text)] = t
	return text
}

func (s *tokenStore) find(hash string) *apiToken {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t := s.byHash[hash]
	if t == nil || t.session != nil && t.session.Err() != nil {
		return nil
	}
	return t
}

// bearerToken looks up the request's Authorization header. sent is true for
// any that is not empty, also one without a token the server knows.
func (d *deps) bearerToken(req *http.Request, keys *keyStore) (tok *apiToken, sent bool) {
	header := req.Header.Get(echo.HeaderAuthorization)
	if header == "" {
		return nil, false
	}
	scheme, text, _ := strings.Cut(header, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return nil, true
	}
	hash := hashToken(text)
	if tok = d.tokens.find(hash); tok != nil {
		return tok, true
	}
	return keys.find(hash), true
}

// hashToken is what the server keeps of a token, a key or the secret of a
// request.
func hashToken(text string) string {
	hash := sha256.Sum256([]byte(text))
	return base64.StdEncoding.EncodeToString(hash[:])
}

// tokenKey is where checkToken leaves the request's token for the handler;
// absent on a call without one.
const tokenKey = "any.token"

func requestToken(c echo.Context) *apiToken {
	tok, _ := c.Get(tokenKey).(*apiToken)
	return tok
}

// limitedKey returns the key that limits this call, nil when none does.
func limitedKey(c echo.Context) *apiKey { return requestToken(c).limits() }

// checkToken is the one access check of the server, for /v1 and the routes
// outside it, ahead of the engine gate. It goes by routeAccessRules: a route
// without a rule answers 404, as a path no route takes, and never runs.
func (d *deps) checkToken(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		access, ruled := routeAccessRules[c.Request().Method+" "+c.Path()]
		if !ruled {
			return echo.NotFoundHandler(c)
		}
		keys := d.keys.Load() // once: an account may open or close meanwhile
		tok, sent := d.bearerToken(c.Request(), keys)
		if !sent && access.fileLink {
			tok, sent = d.fileLinkToken(c)
		}
		if sent && tok == nil {
			// It may be a key, known once its account opens: the tool tries again.
			if !keys.open() {
				return writeError(c, http.StatusUnauthorized, "auth.required",
					"no account is open, so the token cannot be checked", nil)
			}
			return writeError(c, http.StatusUnauthorized, "token.invalid",
				"the token, or the signature of the link, is wrong or has ended", nil)
		}
		switch {
		case access.rule == accessPublic:
		case access.rule == accessControl && d.cfg.Managed():
			control := c.Request().Header.Get(api.ControlTokenHeader)
			if d.controlToken == "" || subtle.ConstantTimeCompare([]byte(control), []byte(d.controlToken)) != 1 {
				return writeError(c, http.StatusForbidden, "control.forbidden",
					"managed server: this operation requires the control token ("+api.ControlTokenHeader+")", nil)
			}
		case tok == nil && d.cfg.Auth.RequireTokens:
			return writeError(c, http.StatusUnauthorized, "token.invalid",
				"this server requires a token: send it as `Authorization: Bearer <token>`", nil)
		case tok != nil && !tok.opens(access, c.Param("spaceId")):
			return tokenForbidden(c, "the token does not allow this operation")
		}
		if access.localHost && !isLocalHost(c.Request().Host) {
			return writeError(c, http.StatusForbidden, "request.foreign_host",
				"the Host header must be a loopback address or localhost", nil)
		}
		if tok != nil {
			c.Set(tokenKey, tok)
		}
		return next(c)
	}
}

func tokenForbidden(c echo.Context, message string) error {
	return writeError(c, http.StatusForbidden, "token.forbidden", message, nil)
}

// requireLocalHost refuses a request whose Host names another machine. A web
// page whose domain resolves to 127.0.0.1 is same-origin with itself, so CORS
// does not stop it; the Host it sends is still that domain. The routes that make
// tokens and keys always have this check: a key outlives the time without tokens.
func requireLocalHost(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		if !isLocalHost(c.Request().Host) {
			return writeError(c, http.StatusForbidden, "request.foreign_host",
				"the Host header must be a loopback address or localhost", nil)
		}
		return next(c)
	}
}

func isLocalHost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]")
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// tokenCreate handles POST /v1/tokens.
//
// It works before an account is open, but for a tied token: shutdownCtx is
// stable inside the gate only. No @Accept, as on childRemoveMembers.
//
//	@Summary		Create an app token (full access)
//	@Description	The token opens every route but the ones that need the server owner's credential, this one included. It is in this reply only: the server keeps its hash, in memory, so it ends when the server stops. With `tiedToAccount` it also ends on logout and on an account switch, and needs an open account.
//	@Tags			auth
//	@Produce		json
//	@Param			X-Any-Control-Token	header		string				false	"managed servers: the control token"
//	@Param			body				body		api.TokenRequest	true	"Who the token is for, and whether it ends with the open account's session"
//	@Success		201					{object}	api.TokenResponse
//	@Failure		400					{object}	api.ErrorEnvelope
//	@Failure		401					{object}	api.ErrorEnvelope
//	@Failure		403					{object}	api.ErrorEnvelope
//	@Failure		503					{object}	api.ErrorEnvelope
//	@Router			/tokens [post]
func (d *deps) tokenCreate(c echo.Context) error {
	req, ok := bindBodyStrict[api.TokenRequest](c, "")
	if !ok {
		return nil
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "name required", nil)
	}
	tok := &apiToken{}
	if req.TiedToAccount {
		h := d.enterGate()
		if h == nil {
			return writeNotOpen(c, d.login.Load())
		}
		defer d.gate.leave(h)
		tok.session = d.shutdownCtx
	}
	text := d.tokens.issue(tok)
	authLog.Info("app token created", zap.String("name", name), zap.Bool("tiedToAccount", req.TiedToAccount))
	return c.JSON(http.StatusCreated, api.TokenResponse{Token: text})
}
