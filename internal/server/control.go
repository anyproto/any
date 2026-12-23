package server

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"

	"github.com/labstack/echo/v4"

	"github.com/anyproto/any/internal/api"
)

// mintToken returns a fresh random token (32 bytes, hex): the control token
// of a managed server that was not handed one by its host, a standalone
// server's own token, an app token.
func mintToken() string {
	var buf [32]byte
	rand.Read(buf[:]) // never returns an error
	return hex.EncodeToString(buf[:])
}

// requireControl checks the control token of a managed server: checkToken
// calls it for the accessControl routes. Without the token its host holds
// it answers 403 control.forbidden and returns false.
func (d *deps) requireControl(c echo.Context) bool {
	got := c.Request().Header.Get(api.ControlTokenHeader)
	if d.controlToken != "" && subtle.ConstantTimeCompare([]byte(got), []byte(d.controlToken)) == 1 {
		return true
	}
	_ = writeError(c, http.StatusForbidden, "control.forbidden",
		"managed server: this operation requires the control token ("+api.ControlTokenHeader+")", nil)
	return false
}

// capabilities reports the lifecycle operations this server accepts.
// Every bit follows the mode: a managed host owns the server's
// session and lifetime, a standalone server refuses all three.
func (d *deps) capabilities() api.AuthCapabilities {
	managed := d.cfg.Managed()
	return api.AuthCapabilities{
		Deauthorize:   managed,
		SwitchAccount: managed,
		Shutdown:      managed,
	}
}
