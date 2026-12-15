package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"

	"github.com/anyproto/any-sync-sdk/space"

	"github.com/anyproto/any/internal/api"
)

func registerAccountRoutes(g *echo.Group, d *deps) {
	g.GET("/account", d.accountGet)
	g.PUT("/account/metadata", d.accountUpdateMetadata)
	g.PUT("/account/icon", d.accountIconPut)
	g.GET("/account/icon", d.accountIconGet)
	g.DELETE("/account/icon", d.accountIconDelete)
	g.POST("/account/access-code", d.accountRedeemAccessCode)
	g.GET("/account/limits", d.accountLimits)
	g.POST("/account/deletion", d.accountDeletionRequest)
	g.DELETE("/account/deletion", d.accountDeletionRevert)
}

// accountGet handles GET /v1/account.
//
//	@Summary	Get account info
//	@Tags		account
//	@Produce	json
//	@Success	200	{object}	api.AccountResponse
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Router		/account [get]
func (d *deps) accountGet(c echo.Context) error {
	resp := api.AccountResponse{Id: d.sdk.Account().Id(), TechSpaceId: d.sdk.TechSpaceId()}
	meta, present, err := d.sdk.Account().Metadata(c.Request().Context())
	if err != nil {
		return sdkOpError(c, err, nil)
	}
	if present && (meta.Name != "" || meta.Description != "" || meta.IconCID != "") {
		m := accountMetadataToAPI(meta)
		resp.Metadata = &m
	}
	deletion, err := d.sdk.Account().Deletion(c.Request().Context())
	if err != nil {
		return sdkOpError(c, err, nil)
	}
	resp.Deletion = accountDeletionToAPI(deletion)
	return c.JSON(http.StatusOK, resp)
}

// accountDeletionRequest handles POST /v1/account/deletion.
//
// The request changes nothing on this device and does not sign out.
//
//	@Summary		Request deletion of the account from the network
//	@Description	Asks the network to delete the account: every space the account owns enters pending deletion until deleteAt, and the network may stop syncing them. Revertible with DELETE /v1/account/deletion until then. Nothing changes on the device. The network refuses the request, and takes nothing, while a space the account owns holds a child space of another account: 409 space.has_children. A managed server requires the control token.
//	@Tags			account
//	@Produce		json
//	@Success		200	{object}	api.AccountDeletion
//	@Failure		403	{object}	api.ErrorEnvelope
//	@Failure		409	{object}	api.ErrorEnvelope	"account.deletion_pending, account.deleted, account.not_on_network; space.has_children — a space the account owns holds a child space of another account, and nothing is changed: delete those children, or hand their organizations to another owner, then ask again"
//	@Failure		503	{object}	api.ErrorEnvelope
//	@Router			/account/deletion [post]
func (d *deps) accountDeletionRequest(c echo.Context) error {
	if !d.requireControl(c) {
		return nil
	}
	st, err := d.sdk.Account().RequestDeletion(c.Request().Context())
	if err != nil {
		return accountDeletionError(c, err)
	}
	return c.JSON(http.StatusOK, accountDeletionToAPI(&st))
}

// accountDeletionRevert handles DELETE /v1/account/deletion.
//
//	@Summary		Revert a pending deletion of the account
//	@Description	Cancels a pending deletion: the account's spaces return to active on the network. Also answers while a login waits for its first sync: a sync node may refuse an account whose deletion is pending, and the revert needs only the account key. A managed server requires the control token.
//	@Tags			account
//	@Produce		json
//	@Success		200	{object}	api.AccountDeletion
//	@Failure		403	{object}	api.ErrorEnvelope
//	@Failure		409	{object}	api.ErrorEnvelope
//	@Failure		503	{object}	api.ErrorEnvelope
//	@Router			/account/deletion [delete]
func (d *deps) accountDeletionRevert(c echo.Context) error {
	if !d.requireControl(c) {
		return nil
	}
	return d.revertDeletionLive(c)
}

func (d *deps) revertDeletionLive(c echo.Context) error {
	st, err := d.sdk.Account().RevertDeletion(c.Request().Context())
	if err != nil {
		return accountDeletionError(c, err)
	}
	return c.JSON(http.StatusOK, accountDeletionToAPI(&st))
}

// accountDeletionRevertWaiting serves DELETE /v1/account/deletion for a
// login that waits for its first sync: the revert needs the account key
// and the network, not the account's data. The call runs as a goroutine
// of the waiting engine, so a teardown cancels and joins it.
func (d *deps) accountDeletionRevertWaiting(c echo.Context) error {
	if !d.requireControl(c) {
		return nil
	}
	type result struct {
		st  space.AccountDeletion
		err error
	}
	res := make(chan result, 1)
	reqCtx := c.Request().Context()
	// Under openMu: a teardown or a discard marks the engine done and
	// clears the wait there before it joins the engine's goroutines and
	// closes the SDK.
	d.openMu.Lock()
	w := d.login.Load()
	if w != nil && w.eng.done.Load() {
		w = nil
	}
	if w != nil {
		w.eng.spawn(func(ctx context.Context) {
			// Bound by the engine and by the request, like a gated call.
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			defer context.AfterFunc(reqCtx, cancel)()
			st, err := w.sdk.Account().RevertDeletion(ctx)
			res <- result{st, err}
		})
	}
	d.openMu.Unlock()
	if w == nil {
		if h := d.enterGate(); h != nil {
			defer d.gate.leave(h)
			if engCtx := d.shutdownCtx; engCtx != nil {
				ctx, cancel := context.WithCancel(reqCtx)
				stop := context.AfterFunc(engCtx, cancel)
				defer stop()
				defer cancel()
				c.SetRequest(c.Request().WithContext(ctx))
			}
			return d.revertDeletionLive(c)
		}
		return writeError(c, http.StatusServiceUnavailable, "server.unavailable",
			"the login ended during the call — retry", nil)
	}
	select {
	case r := <-res:
		if r.err != nil {
			return accountDeletionError(c, r.err)
		}
		return c.JSON(http.StatusOK, accountDeletionToAPI(&r.st))
	case <-reqCtx.Done():
		return writeError(c, http.StatusServiceUnavailable, "server.unavailable", "request cancelled", nil)
	}
}

// accountDeletionToAPI is the SDK's deletion state on the wire; nil
// while the network has never answered.
func accountDeletionToAPI(st *space.AccountDeletion) *api.AccountDeletion {
	if st == nil {
		return nil
	}
	out := &api.AccountDeletion{State: st.State.String(), FetchedAt: st.FetchedAt}
	if !st.DeleteAt.IsZero() {
		deleteAt := st.DeleteAt
		out.DeleteAt = &deleteAt
	}
	return out
}

// accountDeletionError maps the errors of a deletion request or revert
// to the canonical envelope.
func accountDeletionError(c echo.Context, err error) error {
	switch {
	case errors.Is(err, space.ErrAccountDeletionPending):
		return writeError(c, http.StatusConflict, api.ErrAccountDeletionPending,
			"the account's deletion is already pending — GET /v1/account reads its date, DELETE /v1/account/deletion reverts it", nil)
	case errors.Is(err, space.ErrAccountDeletionNotPending):
		return writeError(c, http.StatusConflict, api.ErrAccountDeletionNotPending,
			"no deletion of the account is pending", nil)
	case errors.Is(err, space.ErrAccountDeleted):
		return writeError(c, http.StatusConflict, api.ErrAccountDeleted,
			"the network has deleted the account's data", nil)
	case errors.Is(err, space.ErrAccountNotOnNetwork):
		return writeError(c, http.StatusConflict, api.ErrAccountNotOnNetwork,
			"the network has never registered the account: it holds nothing of it", nil)
	case errors.Is(err, space.ErrNetworkUnavailable):
		return writeError(c, http.StatusServiceUnavailable, api.ErrAccountNetworkUnavailable,
			"the network did not complete the call, but may have taken it — read the deletion state before retrying", nil)
	// The coordinator's refusal of a request: it took nothing.
	case errors.Is(err, space.ErrSpaceHasChildren):
		return writeError(c, http.StatusConflict, "space.has_children",
			"a space the account owns holds a child space of another account: delete those children, or hand their organizations to another owner, then request the deletion again; nothing was changed", nil)
	}
	return sdkOpError(c, err, nil)
}

// accountLimits handles GET /v1/account/limits.
//
// An unreachable network is not an error: each part is the network's
// last answer, and is omitted when there never was one.
//
//	@Summary		Network limits of the account
//	@Description	The file-storage pool with its usage, the shared-spaces limit and the child-spaces limit. Each part is the network's last answer, kept on the device (see fetchedAt), and omitted when the network never answered. A request waits for the network at most five seconds; an unreachable network is a 200.
//	@Tags			account
//	@Produce		json
//	@Success		200	{object}	api.AccountLimitsResponse
//	@Failure		500	{object}	api.ErrorEnvelope
//	@Router			/account/limits [get]
func (d *deps) accountLimits(c echo.Context) error {
	limits, err := d.sdk.Account().Limits(c.Request().Context())
	if err != nil {
		return sdkOpError(c, err, nil)
	}
	return c.JSON(http.StatusOK, accountLimitsToAPI(limits))
}

// accountLimitsToAPI shapes the SDK's limits onto the wire; a part the
// network never answered for stays out.
func accountLimitsToAPI(limits space.AccountLimits) api.AccountLimitsResponse {
	var resp api.AccountLimitsResponse
	if s := limits.Storage; s != nil {
		resp.Storage = &api.AccountStorageLimits{LimitBytes: s.LimitBytes, UsageBytes: s.UsageBytes, FetchedAt: s.FetchedAt}
	}
	if s := limits.SharedSpaces; s != nil {
		resp.SharedSpaces = &api.AccountSharedSpacesLimits{Limit: s.Limit, FetchedAt: s.FetchedAt}
	}
	if s := limits.ChildSpaces; s != nil {
		resp.ChildSpaces = &api.AccountChildSpacesLimits{Limit: s.Limit, FetchedAt: s.FetchedAt}
	}
	return resp
}

// accountUpdateMetadata handles PUT /v1/account/metadata.
//
// Name and description only: the avatar is a file, written by
// PUT /v1/account/icon, and the stored one is kept across this write.
//
//	@Summary	Update account metadata (name, description)
//	@Tags		account
//	@Accept		json
//	@Param		body	body	api.AccountMetadata	true	"At least one of name, description; iconCid is refused"
//	@Success	204
//	@Failure	400	{object}	api.ErrorEnvelope
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Router		/account/metadata [put]
func (d *deps) accountUpdateMetadata(c echo.Context) error {
	req, ok := bindBodyStrict[api.AccountMetadata](c, "")
	if !ok {
		return nil
	}
	if req.IconCID != "" {
		return writeError(c, http.StatusBadRequest, "request.invalid_field",
			"iconCid is read-only here: upload the avatar with PUT /v1/account/icon", map[string]any{"field": "iconCid"})
	}
	if req.Name == "" && req.Description == "" {
		return writeError(c, http.StatusBadRequest, "request.missing_field",
			"at least one of name, description required", nil)
	}
	for _, f := range [][2]string{{"name", req.Name}, {"description", req.Description}} {
		if strings.IndexByte(f[1], 0) >= 0 {
			return writeError(c, http.StatusBadRequest, "request.invalid_field",
				f[0]+" must not contain NUL", map[string]any{"field": f[0]})
		}
	}
	err := d.sdk.Account().UpdateMetadata(c.Request().Context(), space.AccountMetadata{
		Name:        req.Name,
		Description: req.Description,
	})
	if err != nil && !errors.Is(err, space.ErrPlanRequired) {
		if errors.Is(err, space.ErrProfileFieldInvalid) {
			return writeError(c, http.StatusBadRequest, "request.invalid_field",
				"name and description must not contain NUL", nil)
		}
		return sdkOpError(c, err, nil)
	}
	return c.NoContent(http.StatusNoContent)
}
