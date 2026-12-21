package server

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"

	"github.com/anyproto/any-sync-sdk/space"

	"github.com/anyproto/any/internal/api"
)

// aclAccept handles POST /v1/spaces/:spaceId/acl/accept.
//
//	@Summary	Accept a join request
//	@Tags		acl
//	@Accept		json
//	@Param		spaceId	path	string				true	"Space ID"
//	@Param		body	body	api.ACLAcceptRequest	true	"Request record + permission"
//	@Success	204
//	@Failure	400	{object}	api.ErrorEnvelope
//	@Failure	404	{object}	api.ErrorEnvelope
//	@Failure	409	{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network; acl.limit_reached — the owner's plan is at its limit of readers or writers for the space; acl.not_parent_member — in a child space, the joiner is not a member of the parent; space.parent_not_available — in a child space, the parent's ACL is not on the network yet; space.parent_deleted — in a child space, the parent is deleted or in deletion; acl.no_guest_role — permission guest in an organization or one of its child spaces"
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope	"network.unreachable — the network could not be reached or did not complete the call"
//	@Router		/spaces/{spaceId}/acl/accept [post]
func (d *deps) aclAccept(c echo.Context) error {
	req, ok := bindBodyStrict[api.ACLAcceptRequest](c, "")
	if !ok {
		return nil
	}
	if req.RequestRecordId == "" {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "requestRecordId required", nil)
	}
	perm, ok := parsePermission(req.Permission)
	if !ok {
		return writeError(c, http.StatusBadRequest, "request.schema",
			"unknown permission", map[string]any{"got": req.Permission})
	}
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return errResp
	}
	if err := sp.ACL().AcceptRequest(c.Request().Context(), req.RequestRecordId, perm); err != nil {
		return aclOpError(c, err, map[string]any{"spaceId": sp.Id(), "recordId": req.RequestRecordId})
	}
	return c.NoContent(http.StatusNoContent)
}

// aclDecline handles POST /v1/spaces/:spaceId/acl/decline.
//
//	@Summary	Decline a join request
//	@Tags		acl
//	@Accept		json
//	@Param		spaceId	path	string					true	"Space ID"
//	@Param		body	body	api.ACLDeclineRequest	true	"Identity to decline"
//	@Success	204
//	@Failure	400	{object}	api.ErrorEnvelope
//	@Failure	404	{object}	api.ErrorEnvelope
//	@Failure	409	{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network"
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope	"network.unreachable — the network could not be reached or did not complete the call"
//	@Router		/spaces/{spaceId}/acl/decline [post]
func (d *deps) aclDecline(c echo.Context) error {
	req, ok := bindBodyStrict[api.ACLDeclineRequest](c, "")
	if !ok {
		return nil
	}
	if req.Identity == "" {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "identity required", nil)
	}
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return errResp
	}
	if err := sp.ACL().DeclineRequest(c.Request().Context(), req.Identity); err != nil {
		return aclIdentityOpError(c, err, "identity", map[string]any{"spaceId": sp.Id(), "identity": req.Identity})
	}
	return c.NoContent(http.StatusNoContent)
}

// aclChangePermissions handles POST /v1/spaces/:spaceId/acl/permissions.
//
//	@Summary	Change member permissions (batch)
//	@Tags		acl
//	@Accept		json
//	@Param		spaceId	path	string								true	"Space ID"
//	@Param		body	body	api.ACLChangePermissionsRequest	true	"Permission changes"
//	@Success	204
//	@Failure	400	{object}	api.ErrorEnvelope
//	@Failure	404	{object}	api.ErrorEnvelope	"members.not_found — an identity the ACL holds no account of"
//	@Failure	409	{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network; acl.limit_reached — the owner's plan is at its limit of readers or writers for the space; acl.no_guest_role — a change to guest in an organization or one of its child spaces, and no change of the batch is made"
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope	"network.unreachable — the network could not be reached or did not complete the call"
//	@Router		/spaces/{spaceId}/acl/permissions [post]
func (d *deps) aclChangePermissions(c echo.Context) error {
	req, ok := bindBodyStrict[api.ACLChangePermissionsRequest](c, "")
	if !ok {
		return nil
	}
	if len(req.Changes) == 0 {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "changes must be non-empty", nil)
	}
	out := make([]space.PermissionChange, 0, len(req.Changes))
	for i, ch := range req.Changes {
		if ch.Identity == "" {
			return writeError(c, http.StatusBadRequest, "request.missing_field",
				"identity required", map[string]any{"index": i})
		}
		perm, ok := parsePermission(ch.Permission)
		if !ok {
			return writeError(c, http.StatusBadRequest, "request.schema",
				"unknown permission", map[string]any{"index": i, "got": ch.Permission})
		}
		out = append(out, space.PermissionChange{Identity: ch.Identity, Permission: perm})
	}
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return errResp
	}
	if err := sp.ACL().ChangePermissions(c.Request().Context(), out); err != nil {
		return aclIdentityOpError(c, err, "changes", map[string]any{"spaceId": sp.Id()})
	}
	return c.NoContent(http.StatusNoContent)
}

// aclRemove handles POST /v1/spaces/:spaceId/acl/remove.
//
//	@Summary	Remove members (rotates read key)
//	@Tags		acl
//	@Accept		json
//	@Param		spaceId	path	string				true	"Space ID"
//	@Param		body	body	api.ACLRemoveRequest	true	"Identities to remove"
//	@Success	204
//	@Failure	400	{object}	api.ErrorEnvelope	"request.missing_field — identities is empty; request.invalid_field — an identity is listed more than once or is malformed"
//	@Failure	404	{object}	api.ErrorEnvelope	"members.not_found — an identity the ACL holds no account of"
//	@Failure	409	{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network"
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope	"network.unreachable — the network could not be reached or did not complete the call"
//	@Router		/spaces/{spaceId}/acl/remove [post]
func (d *deps) aclRemove(c echo.Context) error {
	req, ok := bindBodyStrict[api.ACLRemoveRequest](c, "")
	if !ok {
		return nil
	}
	if len(req.Identities) == 0 {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "identities must be non-empty", nil)
	}
	if resp, done := duplicateIdentityError(c, req.Identities, "identities"); done {
		return resp
	}
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return errResp
	}
	if err := sp.ACL().RemoveAccounts(c.Request().Context(), req.Identities); err != nil {
		return aclIdentityOpError(c, err, "identities", map[string]any{"spaceId": sp.Id()})
	}
	return c.NoContent(http.StatusNoContent)
}

// aclAdd handles POST /v1/spaces/:spaceId/acl/add.
//
//	@Summary	Add members directly (bypasses invite flow)
//	@Description	The space must be on the network: the owner's call waits for the first push of a space the coordinator does not know yet, 20 seconds at most, and then answers 409 space.not_pushed with Retry-After. Once the space is on the network the call goes on whatever becomes of the request, for one minute at most. A logout or a shutdown does not cancel it, and its reply can be lost. It can outlast the caller's own timeout: a client whose connection ended reads GET /v1/spaces/{spaceId}/members before it repeats the add, and adds only the accounts that list does not show. A batch that names an account that holds a role in the space is 409 acl.already_member: nothing is sent, the space is not shared by the call, and nobody of the batch is added. A batch that names one account twice, none of its accounts holding a role, is 400 request.invalid_field, with nothing sent either.
//	@Tags		acl
//	@Accept		json
//	@Param		spaceId	path	string			true	"Space ID"
//	@Param		body	body	api.ACLAddRequest	true	"Accounts to add"
//	@Success	204
//	@Failure	400	{object}	api.ErrorEnvelope	"request.missing_field — accounts is empty, or an account has no identity; request.schema — an unknown permission; request.invalid_field — an identity is malformed, or the batch names one account twice and none of its accounts holds a role in the space"
//	@Failure	403	{object}	api.ErrorEnvelope	"space.parent_permission_denied — a child the coordinator refused for the role in its parent"
//	@Failure	409	{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network; acl.already_member — an account of the batch holds a role in the space in this device's copy of the ACL, and nobody of the batch is added; acl.limit_reached — the owner's plan is at its limit of shared spaces, or of readers or writers for the space; acl.not_parent_member — in a child space, an added account is not a member of the parent; acl.no_guest_role — an account added as guest in an organization or one of its child spaces, and nobody of the batch is added; space.derived_unshareable — a derived space; space.not_pushed — the space's first push has not landed within the call's 20 seconds; Retry-After says when to call again; space.parent_not_available, space.parent_deleted, space.parent_invalid, space.child_limit_reached — a child the coordinator refused; acl.limit_reached — also a child the coordinator refused for its creator's limit of spaces (refusal space_limit_reached); space.parent_not_available, space.parent_deleted — also in a child space, when the parent's ACL is not on the network yet, or the parent is deleted or in deletion"
//	@Header		409	{integer}	Retry-After		"With space.not_pushed: 30, the seconds between two tries of the first push"
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope	"network.unreachable — no coordinator or node could be reached; server.unavailable — past the wait for the first push, a request that publishes the record was not answered within 30 seconds, or the call did not end within its one minute"
//	@Router		/spaces/{spaceId}/acl/add [post]
func (d *deps) aclAdd(c echo.Context) error {
	req, ok := bindBodyStrict[api.ACLAddRequest](c, "")
	if !ok {
		return nil
	}
	if len(req.Accounts) == 0 {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "accounts must be non-empty", nil)
	}
	out := make([]space.MemberAdd, 0, len(req.Accounts))
	for i, a := range req.Accounts {
		if a.Identity == "" {
			return writeError(c, http.StatusBadRequest, "request.missing_field",
				"identity required", map[string]any{"index": i})
		}
		perm, ok := parsePermission(a.Permission)
		if !ok {
			return writeError(c, http.StatusBadRequest, "request.schema",
				"unknown permission", map[string]any{"index": i, "got": a.Permission})
		}
		out = append(out, space.MemberAdd{
			Identity:   a.Identity,
			Permission: perm,
			Metadata: space.AccountMetadata{
				Name:        a.Metadata.Name,
				Description: a.Metadata.Description,
				IconCID:     a.Metadata.IconCID,
			},
		})
	}
	sp, errResp, done := d.resolveShareSpace(c)
	if done {
		return errResp
	}
	if resp, refused := d.derivedUnshareable(c, sp); refused {
		return resp
	}
	ctx, cancel := shareContext(c)
	defer cancel()
	if err := sp.ACL().AddAccounts(ctx, out); err != nil {
		return shareError(c, sp, err, "accounts")
	}
	return c.NoContent(http.StatusNoContent)
}

// aclOwnership handles POST /v1/spaces/:spaceId/acl/ownership.
//
//	@Summary	Transfer ownership
//	@Tags		acl
//	@Accept		json
//	@Param		spaceId	path	string					true	"Space ID"
//	@Param		body	body	api.ACLOwnershipRequest	true	"New owner + the role the previous owner keeps: reader, writer or admin"
//	@Success	204
//	@Failure	400	{object}	api.ErrorEnvelope	"request.missing_field — newOwner or oldOwnerPerm is missing; request.invalid_field — oldOwnerPerm is none, guest or owner; request.schema — an unknown permission"
//	@Failure	404	{object}	api.ErrorEnvelope	"members.not_found — the new owner is no member of the space"
//	@Failure	409	{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network; acl.not_parent_member — in a child space, the new owner is not a member of the parent; space.parent_not_available — in a child space, the parent's ACL is not on the network yet; space.parent_deleted — in a child space, the parent is deleted or in deletion"
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope	"network.unreachable — the network could not be reached or did not complete the call"
//	@Router		/spaces/{spaceId}/acl/ownership [post]
func (d *deps) aclOwnership(c echo.Context) error {
	req, ok := bindBodyStrict[api.ACLOwnershipRequest](c, "")
	if !ok {
		return nil
	}
	if req.NewOwner == "" {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "newOwner required", nil)
	}
	perm, errResp, done := parseOldOwnerPerm(c, req.OldOwnerPerm)
	if done {
		return errResp
	}
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return errResp
	}
	if err := sp.ACL().OwnershipChange(c.Request().Context(), req.NewOwner, perm); err != nil {
		return aclIdentityOpError(c, err, "newOwner", map[string]any{"spaceId": sp.Id(), "newOwner": req.NewOwner})
	}
	return c.NoContent(http.StatusNoContent)
}

// aclSelfRemove handles POST /v1/spaces/:spaceId/acl/self-remove.
//
//	@Summary	Remove yourself from a space
//	@Tags		acl
//	@Param		spaceId	path	string	true	"Space ID"
//	@Success	204
//	@Failure	409	{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network"
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope	"network.unreachable — the network could not be reached or did not complete the call"
//	@Router		/spaces/{spaceId}/acl/self-remove [post]
func (d *deps) aclSelfRemove(c echo.Context) error {
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return errResp
	}
	if err := sp.ACL().RequestSelfRemove(c.Request().Context()); err != nil {
		return aclOpError(c, err, map[string]any{"spaceId": sp.Id()})
	}
	return c.NoContent(http.StatusNoContent)
}

// aclCancelJoin handles POST /v1/spaces/:spaceId/acl/cancel-join.
//
// Account-level, not space-level: the only state a cancel applies to is
// a pending join, and a pending join is exactly what resolveSpace
// refuses (the SDK never materializes a space before acceptance), so
// the route goes through Service.CancelJoin — the joining client posts
// the withdrawal to the ACL chain the nodes serve, no local space
// involved. On success the joiner's row reads `deleted` and a fresh
// POST /v1/spaces/join with a valid invite revives it.
//
//	@Summary		Cancel your pending join request
//	@Description	Withdraws this account's pending join request, from any device of the account. The space row flips to status "deleted" account-wide; POST /v1/spaces/join with a valid invite re-requests. A request already gone from the chain with no membership behind it (declined, or withdrawn elsewhere) is settled by the call: 204, row "deleted". 409 space.join_not_pending when the row is not joining, or when the owner accepted first — the row then settles to active on its own.
//	@Tags			acl
//	@Param			spaceId	path	string	true	"Space ID"
//	@Success		204
//	@Failure		404	{object}	api.ErrorEnvelope	"space.not_found"
//	@Failure		409	{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network; space.join_not_pending"
//	@Failure		500	{object}	api.ErrorEnvelope
//	@Failure		503	{object}	api.ErrorEnvelope	"network.unreachable — the network could not be reached or did not complete the call"
//	@Router			/spaces/{spaceId}/acl/cancel-join [post]
func (d *deps) aclCancelJoin(c echo.Context) error {
	id := c.Param("spaceId")
	if id == "" {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "spaceId required", nil)
	}
	details := map[string]any{"spaceId": id}
	if err := d.sdk.Spaces().CancelJoin(c.Request().Context(), id); err != nil {
		// A torn-down engine (logout / switch / shutdown cancels the
		// request ctx) makes the row lookup answer "unknown" — that is
		// unavailability, not a missing space.
		if c.Request().Context().Err() != nil {
			return writeError(c, http.StatusServiceUnavailable, "server.unavailable", "request cancelled", nil)
		}
		if errors.Is(err, space.ErrJoinNotPending) {
			return writeError(c, http.StatusConflict, "space.join_not_pending",
				"no pending join request to cancel: the space is not in the joining state, or the owner already resolved the request", details)
		}
		if errors.Is(err, space.ErrSpaceUnknown) {
			return spaceError(c, err, id)
		}
		return aclOpError(c, err, details)
	}
	return c.NoContent(http.StatusNoContent)
}

// aclStopSharing handles POST /v1/spaces/:spaceId/acl/stop-sharing.
//
//	@Summary	Stop sharing (removes all non-owners)
//	@Tags		acl
//	@Param		spaceId	path	string	true	"Space ID"
//	@Success	204
//	@Failure	409	{object}	api.ErrorEnvelope	"account.plan_required — a sync plan is required to write to the network"
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope	"network.unreachable — the network could not be reached or did not complete the call"
//	@Router		/spaces/{spaceId}/acl/stop-sharing [post]
func (d *deps) aclStopSharing(c echo.Context) error {
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return errResp
	}
	if err := sp.ACL().StopSharing(c.Request().Context()); err != nil {
		return aclOpError(c, err, map[string]any{"spaceId": sp.Id()})
	}
	return c.NoContent(http.StatusNoContent)
}
