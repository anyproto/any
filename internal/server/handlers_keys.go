package server

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/anyproto/any-sync-sdk/space"
	"github.com/labstack/echo/v4"
	"go.uber.org/zap"

	"github.com/anyproto/any/internal/api"
)

func registerKeyRoutes(g *echo.Group, d *deps) {
	g.GET("/keys", d.keyList)
	g.POST("/keys", d.keyCreate)
	g.GET("/keys/me", d.keyMe)
	g.PUT("/keys/:id", d.keyChange)
	g.DELETE("/keys/:id", d.keyRevoke)
}

// appSlugRe is the shape of KeyCreateRequest.App.
var appSlugRe = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// ownApps are the slugs of the apps that call with an app token, not a key.
var ownApps = []string{"any", "any-ui", "bao"}

// keyList handles GET /v1/keys.
//
//	@Summary	List the account's keys
//	@Tags		keys
//	@Produce	json
//	@Param		X-Any-Control-Token	header		string	false	"managed servers: the control token"
//	@Success	200					{object}	api.KeyListResponse
//	@Failure	401					{object}	api.ErrorEnvelope
//	@Failure	403					{object}	api.ErrorEnvelope
//	@Router		/keys [get]
func (d *deps) keyList(c echo.Context) error {
	out := api.KeyListResponse{Keys: []api.KeyInfo{}}
	for _, tok := range d.keys.Load().list() {
		out.Keys = append(out.Keys, tok.key.record().KeyInfo)
	}
	return c.JSON(http.StatusOK, out)
}

// keyMe handles GET /v1/keys/me.
//
//	@Summary		What the token of this call allows
//	@Description	A key is described as in the list. An app token, and the token of the server itself, answer `fullAccess` alone.
//	@Tags			keys
//	@Produce		json
//	@Success		200	{object}	api.KeyInfo
//	@Failure		401	{object}	api.ErrorEnvelope	"token.invalid — also for a call without a token to a server that requires none"
//	@Router			/keys/me [get]
func (d *deps) keyMe(c echo.Context) error {
	tok := requestToken(c)
	switch {
	case tok == nil:
		return writeError(c, http.StatusUnauthorized, "token.invalid", "the call has no token to tell about", nil)
	case tok.key == nil:
		return c.JSON(http.StatusOK, api.KeyInfo{KeyAccess: api.KeyAccess{FullAccess: true}})
	}
	return c.JSON(http.StatusOK, tok.key.record().KeyInfo)
}

// keyCreate handles POST /v1/keys. No @Accept, as on childRemoveMembers.
//
//	@Summary		Create a key for an outside tool
//	@Description	The key lasts until it is revoked. Its text is in this reply only: the server keeps the hash. It opens the spaces named here and those it creates itself, or with `fullAccess` everything an app token opens.
//	@Tags			keys
//	@Produce		json
//	@Param			X-Any-Control-Token	header		string					false	"managed servers: the control token"
//	@Param			body				body		api.KeyCreateRequest	true	"Who the key is for and what it opens"
//	@Success		201					{object}	api.KeyCreateResponse
//	@Failure		400					{object}	api.ErrorEnvelope
//	@Failure		401					{object}	api.ErrorEnvelope
//	@Failure		403					{object}	api.ErrorEnvelope
//	@Failure		404					{object}	api.ErrorEnvelope	"space.not_found — the account has no such space; the tech space is none either"
//	@Router			/keys [post]
func (d *deps) keyCreate(c echo.Context) error {
	req, ok := bindBodyStrict[api.KeyCreateRequest](c, "")
	if !ok {
		return nil
	}
	if req.App != "" && !appSlugRe.MatchString(req.App) {
		return writeError(c, http.StatusBadRequest, "request.invalid_field",
			"app must be lowercase letters, digits and \"-\", at most 64 characters", map[string]any{"field": "app"})
	}
	if slices.Contains(ownApps, req.App) {
		return writeError(c, http.StatusBadRequest, "request.invalid_field",
			"this app is one of Any's own and gets no key", map[string]any{"field": "app"})
	}
	if errResp, done := d.checkKeyBody(c, req.Name, req.KeyAccess); done {
		return errResp
	}
	out, err := d.keys.Load().create(c.Request().Context(), api.KeyInfo{Name: req.Name, App: req.App, KeyAccess: req.KeyAccess})
	if err != nil {
		return sdkOpError(c, err, nil)
	}
	authLog.Info("key created", zap.String("id", out.Id), zap.String("app", out.App), zap.Bool("fullAccess", out.FullAccess))
	return c.JSON(http.StatusCreated, out)
}

// keyChange handles PUT /v1/keys/:id. No @Accept, as on childRemoveMembers.
//
//	@Summary		Change what a key opens, and its name
//	@Description	The body replaces the name and the whole access. It counts from the next call on. The key's open streams end with `closed{deauthorized}`; the tool opens again those it still may.
//	@Tags			keys
//	@Produce		json
//	@Param			X-Any-Control-Token	header		string					false	"managed servers: the control token"
//	@Param			id					path		string					true	"Key id"
//	@Param			body				body		api.KeyChangeRequest	true	"The new name and access"
//	@Success		200					{object}	api.KeyInfo
//	@Failure		400					{object}	api.ErrorEnvelope
//	@Failure		401					{object}	api.ErrorEnvelope
//	@Failure		403					{object}	api.ErrorEnvelope
//	@Failure		404					{object}	api.ErrorEnvelope	"key.not_found; space.not_found"
//	@Router			/keys/{id} [put]
func (d *deps) keyChange(c echo.Context) error {
	req, ok := bindBodyStrict[api.KeyChangeRequest](c, "")
	if !ok {
		return nil
	}
	if errResp, done := d.checkKeyBody(c, req.Name, req.KeyAccess); done {
		return errResp
	}
	id := c.Param("id")
	info, err := d.keys.Load().replace(c.Request().Context(), id, req.Name, req.KeyAccess)
	if err != nil {
		return keyError(c, err, id)
	}
	authLog.Info("key changed", zap.String("id", id), zap.Bool("fullAccess", info.FullAccess))
	return c.JSON(http.StatusOK, info)
}

// keyRevoke handles DELETE /v1/keys/:id.
//
//	@Summary		Revoke a key
//	@Description	The next call with it is refused, and its open streams end with `closed{deauthorized}`. A request that already runs finishes.
//	@Tags			keys
//	@Param			X-Any-Control-Token	header	string	false	"managed servers: the control token"
//	@Param			id					path	string	true	"Key id"
//	@Success		204
//	@Failure		401	{object}	api.ErrorEnvelope
//	@Failure		403	{object}	api.ErrorEnvelope
//	@Failure		404	{object}	api.ErrorEnvelope	"key.not_found"
//	@Router			/keys/{id} [delete]
func (d *deps) keyRevoke(c echo.Context) error {
	id := c.Param("id")
	if err := d.keys.Load().revoke(c.Request().Context(), id); err != nil {
		return keyError(c, err, id)
	}
	authLog.Info("key revoked", zap.String("id", id))
	return c.NoContent(http.StatusNoContent)
}

func keyError(c echo.Context, err error, id string) error {
	if errors.Is(err, errKeyNotFound) {
		return writeError(c, http.StatusNotFound, api.ErrKeyNotFound, "the account has no key with this id", map[string]any{"id": id})
	}
	return sdkOpError(c, err, nil)
}

// checkKeyBody refuses a key without a name, and access that is unclear or
// names a space the account does not have. The tech space is not in its list.
func (d *deps) checkKeyBody(c echo.Context, name string, access api.KeyAccess) (error, bool) {
	invalid := func(field, message string) (error, bool) {
		return writeError(c, http.StatusBadRequest, "request.invalid_field", message, map[string]any{"field": field}), true
	}
	if strings.TrimSpace(name) == "" {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "name required", nil), true
	}
	if access.FullAccess && (access.AllSpaces != "" || len(access.Spaces) > 0) {
		return invalid("fullAccess", "fullAccess stands alone, without allSpaces and spaces")
	}
	levels := []string{api.KeyAccessRead, api.KeyAccessWrite}
	if access.AllSpaces != "" && !slices.Contains(levels, access.AllSpaces) {
		return invalid("allSpaces", `allSpaces must be "read" or "write"`)
	}
	infos, err := d.sdk.Spaces().List(c.Request().Context())
	if err != nil {
		return sdkOpError(c, err, nil), true
	}
	for i, sp := range access.Spaces {
		field := fmt.Sprintf("spaces[%d]", i)
		if !slices.Contains(levels, sp.Access) {
			return invalid(field+".access", `access must be "read" or "write"`)
		}
		if slices.ContainsFunc(access.Spaces[:i], func(other api.KeySpace) bool { return other.SpaceId == sp.SpaceId }) {
			return invalid(field+".spaceId", "the space is named twice")
		}
		if !slices.ContainsFunc(infos, func(info space.SpaceInfo) bool { return info.Id == sp.SpaceId }) {
			return writeError(c, http.StatusNotFound, "space.not_found", "the account has no such space",
				map[string]any{"spaceId": sp.SpaceId, "field": field + ".spaceId"}), true
		}
	}
	return nil, false
}
