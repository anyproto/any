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

// inviteCreate handles POST /v1/spaces/:spaceId/invites.
//
//	@Summary		Create an invite
//	@Description	Mints the space's request-to-join invite. A space holds one at a time: a mint while this device's copy of the ACL holds it is 409 invite.duplicate and replaces nothing; revoke it to mint another. A mint beside another mint fails and is safe to repeat. The space must be on the network: the owner's call waits for the first push of a space the coordinator does not know yet, 20 seconds at most, and then answers 409 space.not_pushed with Retry-After. Once the space is on the network the call goes on whatever becomes of the request, for one minute at most. A logout or a shutdown does not cancel it, and its reply can be lost. It can outlast the caller's own timeout: a client whose connection ended finds the invite, with its token, on GET /v1/spaces/{spaceId}/invites.
//	@Tags			invites
//	@Produce		json
//	@Param			spaceId	path		string	true	"Space ID"
//	@Success		201		{object}	api.InviteCreateResponse
//	@Failure		403		{object}	api.ErrorEnvelope	"acl.forbidden — the account is neither an admin nor the owner of the space; space.parent_permission_denied — a child the coordinator refused for the role in its parent"
//	@Failure		409		{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network; invite.duplicate — this device's copy of the ACL holds the space's invite; acl.limit_reached — the owner's plan is at its shared-spaces limit, or allows at most one reader and one writer, which admits no invite; space.derived_unshareable — a derived space; space.not_pushed — the space's first push has not landed within the call's 20 seconds; Retry-After says when to call again; space.parent_not_available, space.parent_deleted, space.parent_invalid, space.child_limit_reached — a child the coordinator refused; acl.limit_reached — also a child the coordinator refused for its creator's limit of spaces (refusal space_limit_reached)"
//	@Header			409		{integer}	Retry-After			"With space.not_pushed: 30, the seconds between two tries of the first push"
//	@Failure		500		{object}	api.ErrorEnvelope
//	@Failure		503		{object}	api.ErrorEnvelope	"network.unreachable — no coordinator or node could be reached; server.unavailable — past the wait for the first push, a request that publishes the record was not answered within 30 seconds, or the call did not end within its one minute"
//	@Router			/spaces/{spaceId}/invites [post]
func (d *deps) inviteCreate(c echo.Context) error {
	sp, errResp, done := d.resolveShareSpace(c)
	if done {
		return errResp
	}
	if resp, refused := d.derivedUnshareable(c, sp); refused {
		return resp
	}
	ctx, cancel := shareContext(c)
	defer cancel()
	inv, err := sp.ACL().CreateInvite(ctx)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate invites") {
			return writeError(c, http.StatusConflict, "invite.duplicate",
				"an invite already exists for this space",
				map[string]any{"spaceId": sp.Id()})
		}
		return shareError(c, sp, err, "")
	}
	token, err := space.EncodeInvite(inv)
	if err != nil {
		return sdkOpError(c, err, map[string]any{"spaceId": sp.Id()})
	}
	return c.JSON(http.StatusCreated, api.InviteCreateResponse{
		SpaceId:     inv.SpaceId,
		InviteToken: token,
	})
}

// inviteGet handles GET /v1/spaces/:spaceId/invites/:recordId.
//
//	@Summary	Get an invite by record ID
//	@Tags		invites
//	@Produce	json
//	@Param		spaceId		path		string	true	"Space ID"
//	@Param		recordId	path		string	true	"Invite record ID"
//	@Success	200			{object}	api.InviteInfo
//	@Failure	400			{object}	api.ErrorEnvelope
//	@Failure	404			{object}	api.ErrorEnvelope
//	@Failure	500			{object}	api.ErrorEnvelope
//	@Router		/spaces/{spaceId}/invites/{recordId} [get]
func (d *deps) inviteGet(c echo.Context) error {
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return errResp
	}
	recordId := c.Param("recordId")
	if recordId == "" {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "recordId required", nil)
	}
	invs, err := sp.Members().Invites(c.Request().Context())
	if err != nil {
		return aclOpError(c, err, map[string]any{"spaceId": sp.Id()})
	}
	for _, inv := range invs {
		if inv.RecordId == recordId {
			return c.JSON(http.StatusOK, inviteInfoToAPI(sp.Id(), inv))
		}
	}
	return writeError(c, http.StatusNotFound, "invite.not_found",
		"invite not found", map[string]any{"recordId": recordId})
}

// inviteList handles GET /v1/spaces/:spaceId/invites.
//
//	@Summary	List invites for a space
//	@Tags		invites
//	@Produce	json
//	@Param		spaceId	path		string	true	"Space ID"
//	@Success	200		{object}	api.InvitesListResponse
//	@Failure	500		{object}	api.ErrorEnvelope
//	@Router		/spaces/{spaceId}/invites [get]
func (d *deps) inviteList(c echo.Context) error {
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return errResp
	}
	invs, err := sp.Members().Invites(c.Request().Context())
	if err != nil {
		return aclOpError(c, err, map[string]any{"spaceId": sp.Id()})
	}
	out := make([]api.InviteInfo, 0, len(invs))
	for _, inv := range invs {
		out = append(out, inviteInfoToAPI(sp.Id(), inv))
	}
	return c.JSON(http.StatusOK, api.InvitesListResponse{Invites: out})
}

// inviteInfoToAPI maps one SDK invite row. When the SDK recovered the
// invite key from this account's custody, re-encode it to the same
// share token the mint returned; encode failure just omits the token —
// the row itself is still valid.
func inviteInfoToAPI(spaceId string, inv space.InviteInfo) api.InviteInfo {
	out := api.InviteInfo{
		RecordId:   inv.RecordId,
		Permission: spacePermissionString(inv.Permission),
	}
	if inv.Key != nil {
		if token, err := space.EncodeInvite(space.Invite{SpaceId: spaceId, InviteKey: inv.Key}); err == nil {
			out.InviteToken = token
		}
	}
	return out
}

// inviteRevoke handles DELETE /v1/spaces/:spaceId/invites/:recordId.
//
//	@Summary	Revoke a single invite
//	@Tags		invites
//	@Param		spaceId		path	string	true	"Space ID"
//	@Param		recordId	path	string	true	"Invite record ID"
//	@Success	204
//	@Failure	400	{object}	api.ErrorEnvelope
//	@Failure	403	{object}	api.ErrorEnvelope	"acl.forbidden — the account is neither an admin nor the owner of the space"
//	@Failure	404	{object}	api.ErrorEnvelope	"invite.not_found — the space's ACL holds no such invite: unknown or revoked already"
//	@Failure	409	{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network"
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope	"network.unreachable — the network could not be reached or did not complete the call"
//	@Router		/spaces/{spaceId}/invites/{recordId} [delete]
func (d *deps) inviteRevoke(c echo.Context) error {
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return errResp
	}
	recordId := c.Param("recordId")
	if recordId == "" {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "recordId required", nil)
	}
	if err := sp.ACL().RevokeInvite(c.Request().Context(), recordId); err != nil {
		return aclOpError(c, err, map[string]any{"spaceId": sp.Id(), "recordId": recordId})
	}
	return c.NoContent(http.StatusNoContent)
}

// inviteRevokeAll handles DELETE /v1/spaces/:spaceId/invites.
//
//	@Summary	Revoke all invites
//	@Tags		invites
//	@Param		spaceId	path	string	true	"Space ID"
//	@Success	204
//	@Failure	409	{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network"
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope	"network.unreachable — the network could not be reached or did not complete the call"
//	@Router		/spaces/{spaceId}/invites [delete]
func (d *deps) inviteRevokeAll(c echo.Context) error {
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return errResp
	}
	if err := sp.ACL().RevokeAllInvites(c.Request().Context()); err != nil {
		return aclOpError(c, err, map[string]any{"spaceId": sp.Id()})
	}
	return c.NoContent(http.StatusNoContent)
}

// guestKeyCreate handles POST /v1/spaces/:spaceId/guest-key.
//
//	@Summary	Create (or return) the space's guest key — public read-only access
//	@Description	Mints a shared read-only guest identity (ACL guest account) and returns it as an invite token for POST /v1/spaces/join. Idempotent: one active guest key per space; repeated calls return the same token. Owner only. An organization and its child spaces have no guest role, and so no guest key. The space must be on the network: the call waits for the first push of a space the coordinator does not know yet, 20 seconds at most, and then answers 409 space.not_pushed with Retry-After. Once the space is on the network the call goes on whatever becomes of the request, for one minute at most. A logout or a shutdown does not cancel it, and its reply can be lost. It can outlast the caller's own timeout: a client whose connection ended calls again and gets the same token.
//	@Tags		invites
//	@Produce	json
//	@Param		spaceId	path		string	true	"Space ID"
//	@Success	201		{object}	api.InviteCreateResponse
//	@Failure	403		{object}	api.ErrorEnvelope	"acl.forbidden — the account is not the owner of the space; space.parent_permission_denied — a child the coordinator refused for the role in its parent, on a device that does not store the child"
//	@Failure	409		{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network; acl.no_guest_role — an organization or one of its child spaces, for any caller; a child the coordinator refused answers it on a device that stores the child, and on any other device the code of its refusal: space.parent_not_available, space.parent_deleted, space.parent_invalid, space.child_limit_reached or acl.limit_reached; acl.limit_reached — the owner's plan is at its limit of shared spaces or of this space's readers; space.derived_unshareable — a derived space; space.not_pushed — the space's first push has not landed within the call's 20 seconds; Retry-After says when to call again"
//	@Header		409		{integer}	Retry-After			"With space.not_pushed: 30, the seconds between two tries of the first push"
//	@Failure	500		{object}	api.ErrorEnvelope
//	@Failure	503		{object}	api.ErrorEnvelope	"network.unreachable — no coordinator or node could be reached; server.unavailable — past the wait for the first push, a request that publishes the record was not answered within 30 seconds, or the call did not end within its one minute"
//	@Router		/spaces/{spaceId}/guest-key [post]
func (d *deps) guestKeyCreate(c echo.Context) error {
	sp, errResp, done := d.resolveShareSpace(c)
	if done {
		return errResp
	}
	if resp, refused := d.derivedUnshareable(c, sp); refused {
		return resp
	}
	ctx, cancel := shareContext(c)
	defer cancel()
	inv, err := sp.ACL().CreateGuestKey(ctx)
	if err != nil {
		return shareError(c, sp, err, "")
	}
	token, err := space.EncodeInvite(inv)
	if err != nil {
		return sdkOpError(c, err, map[string]any{"spaceId": sp.Id()})
	}
	return c.JSON(http.StatusCreated, api.InviteCreateResponse{
		SpaceId:     inv.SpaceId,
		InviteToken: token,
	})
}

// guestKeyRevoke handles DELETE /v1/spaces/:spaceId/guest-key.
//
//	@Summary	Revoke the space's guest key
//	@Description	Removes the shared guest identity from the ACL and rotates the read key: every guest copy stops receiving new content. A later create mints a fresh key, so old tokens die permanently. Owner only.
//	@Tags		invites
//	@Param		spaceId	path	string	true	"Space ID"
//	@Success	204
//	@Failure	403	{object}	api.ErrorEnvelope	"acl.forbidden — the account is not the owner of the space; space.parent_permission_denied — a child the coordinator refused for the role in its parent, on a device that does not store the child"
//	@Failure	404	{object}	api.ErrorEnvelope	"No active guest key"
//	@Failure	409	{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network; acl.no_guest_role — an organization or one of its child spaces, for any caller; a child the coordinator refused answers it on a device that stores the child, and on any other device the code of its refusal: space.parent_not_available, space.parent_deleted, space.parent_invalid, space.child_limit_reached or acl.limit_reached"
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope	"network.unreachable — the network could not be reached or did not complete the call"
//	@Router		/spaces/{spaceId}/guest-key [delete]
func (d *deps) guestKeyRevoke(c echo.Context) error {
	sp, errResp, done := d.resolveShareSpace(c)
	if done {
		return errResp
	}
	if err := sp.ACL().RevokeGuestKey(c.Request().Context()); err != nil {
		if strings.Contains(err.Error(), "no active guest key") {
			return writeError(c, http.StatusNotFound, "guest_key.not_found",
				"no active guest key for this space", map[string]any{"spaceId": sp.Id()})
		}
		return aclOpError(c, err, map[string]any{"spaceId": sp.Id()})
	}
	return c.NoContent(http.StatusNoContent)
}

// spaceJoin handles POST /v1/spaces/join.
//
//	@Summary	Join a space via invite token
//	@Tags		spaces
//	@Accept		json
//	@Produce	json
//	@Param		body	body		api.SpaceJoinRequest	true	"Invite token + optional metadata"
//	@Success	201		{object}	api.SpaceInfo			"Joined immediately"
//	@Success	202		{object}	api.SpaceInfo			"Join pending owner approval (member token, or a guest token while a member request is pending) or space load pending (guest)"
//	@Failure	400		{object}	api.ErrorEnvelope
//	@Failure	409		{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network (member token); space.deleted — the account deleted this space and owns it, or the token does not fit the deleted row (a member token for a guest space, a guest token for a joined one); acl.space_deleted — the network holds the space as deleted (member token); space.already_member — the account is an active member (member token) or tracks the space outside guest mode (guest token); acl.limit_reached — the plan of the space's owner allows at most one reader and one writer, and the join posts a new request: the network refuses it, and no row is written; a join whose request stands on the ACL already posts nothing and answers 202 (member token); acl.not_parent_member — a child space, and this account is not a member of its parent; space.parent_not_available — a child space, and its parent's ACL is not on the network yet; space.parent_deleted — a child space, and its parent is deleted or in deletion"
//	@Failure	410		{object}	api.ErrorEnvelope	"invite.revoked — the invite was revoked or no longer exists"
//	@Failure	500		{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope	"network.unreachable — the network could not be reached or did not complete the call"
//	@Router		/spaces/join [post]
func (d *deps) spaceJoin(c echo.Context) error {
	req, ok := bindBodyStrict[api.SpaceJoinRequest](c, "")
	if !ok {
		return nil
	}
	if req.InviteToken == "" {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "inviteToken required", nil)
	}
	inv, dErr := space.DecodeInvite(req.InviteToken)
	if dErr != nil {
		return inviteDecodeError(c)
	}
	// Guest (public-access) invite: no join request, no approval — the
	// space is pulled read-only signing as the shared guest identity.
	// 201 when the bounded synchronous load succeeded, 202 while the
	// background load finishes (poll the space list for active).
	if inv.Kind == space.InviteKindGuest {
		sp, err := d.sdk.Spaces().JoinGuest(c.Request().Context(), req.InviteToken)
		if err == nil {
			return c.JSON(http.StatusCreated, spaceInfoToAPI(sp.Info()))
		}
		if errors.Is(err, space.ErrGuestJoinPending) {
			infos, lErr := d.sdk.Spaces().List(c.Request().Context())
			if lErr == nil {
				for _, info := range infos {
					if info.Id == inv.SpaceId {
						return c.JSON(http.StatusAccepted, spaceInfoToAPI(info))
					}
				}
			}
			return c.JSON(http.StatusAccepted, api.SpaceInfo{
				Id:     inv.SpaceId,
				Status: api.SpaceStatusActive,
			})
		}
		// The account's member request stands: answer as the member join does.
		if errors.Is(err, space.ErrJoinPending) {
			row, lErr := d.joinRow(c.Request().Context(), inv.SpaceId)
			if lErr != nil {
				return sdkOpError(c, lErr, map[string]any{"spaceId": inv.SpaceId})
			}
			return c.JSON(http.StatusAccepted, row)
		}
		if errors.Is(err, space.ErrAlreadyMember) {
			return writeError(c, http.StatusConflict, "space.already_member",
				"this account already tracks the space outside guest mode", map[string]any{"spaceId": inv.SpaceId})
		}
		if errors.Is(err, space.ErrSpaceDeleted) {
			return writeError(c, http.StatusConflict, "space.deleted",
				"the space was deleted on this account", map[string]any{"spaceId": inv.SpaceId})
		}
		return sdkOpError(c, err, map[string]any{"spaceId": inv.SpaceId})
	}
	sp, err := d.sdk.Spaces().Join(c.Request().Context(), space.JoinRequest{
		Invite: req.InviteToken,
		Metadata: space.AccountMetadata{
			Name:        req.Metadata.Name,
			Description: req.Metadata.Description,
			IconCID:     req.Metadata.IconCID,
		},
	})
	if err == nil {
		return c.JSON(http.StatusCreated, spaceInfoToAPI(sp.Info()))
	}
	// A request stands, or the account turned out a member and its space
	// loads: answer with the row.
	if errors.Is(err, space.ErrJoinPending) {
		row, lErr := d.joinRow(c.Request().Context(), inv.SpaceId)
		if lErr != nil {
			return sdkOpError(c, lErr, map[string]any{"spaceId": inv.SpaceId})
		}
		return c.JSON(http.StatusAccepted, row)
	}
	if errors.Is(err, space.ErrInvalidInvite) {
		return inviteDecodeError(c)
	}
	// The account owns the space it deleted, or the row is a guest one.
	// A joined space the account deleted is joined again instead.
	if errors.Is(err, space.ErrSpaceDeleted) {
		return writeError(c, http.StatusConflict, "space.deleted",
			"the space was deleted on this account", map[string]any{"spaceId": inv.SpaceId})
	}
	if errors.Is(err, space.ErrAlreadyMember) {
		return writeError(c, http.StatusConflict, "space.already_member",
			"this account is already a member of the space", map[string]any{"spaceId": inv.SpaceId})
	}
	// The space's ACL no longer holds the invite. A revoked and a
	// never-minted invite are the same error, so the message names
	// both. Matched before aclOpError, which reads the same sentinel as
	// an unknown record.
	if errors.Is(err, space.ErrInviteNotFound) {
		return writeError(c, http.StatusGone, "invite.revoked",
			"the invite was revoked or no longer exists", map[string]any{"spaceId": inv.SpaceId})
	}
	return aclOpError(c, err, map[string]any{"spaceId": inv.SpaceId})
}

// joinRow is the space's row for a pending join answer: a minimal joining
// row when the list has none yet, so callers still get the spaceId.
func (d *deps) joinRow(ctx context.Context, spaceId string) (api.SpaceInfo, error) {
	infos, err := d.sdk.Spaces().List(ctx)
	if err != nil {
		return api.SpaceInfo{}, err
	}
	for _, info := range infos {
		if info.Id == spaceId {
			return spaceInfoToAPI(info), nil
		}
	}
	return api.SpaceInfo{Id: spaceId, Status: api.SpaceStatusJoining}, nil
}
