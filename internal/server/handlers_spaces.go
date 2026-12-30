package server

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/labstack/echo/v4"
	"go.uber.org/zap"

	"github.com/anyproto/any-sync-sdk/space"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/errkind"
)

func registerSpaceRoutes(g *echo.Group, d *deps) {
	g.POST("/spaces", d.spaceCreate)
	g.GET("/spaces", d.spaceList)
	// Generic windowed query/subscribe over the account's space list,
	// via Service.Query on the tech-space `spaces` dataset. Registered
	// before the :spaceId routes so the static `query` segment isn't
	// swallowed by the param matcher.
	g.POST("/spaces/query", d.spaceListQuery)
	g.POST("/spaces/query/subscribe", d.spaceListQuerySubscribe)
	g.GET("/spaces/:spaceId", d.spaceGet)
	g.PATCH("/spaces/:spaceId", d.spaceUpdate)
	// Account-private per-space client settings (settings.notifyMode
	// etc.) — separate from the member-replicated PATCH above.
	g.PATCH("/spaces/:spaceId/settings", d.spaceSettingsPatch)
	g.DELETE("/spaces/:spaceId", d.spaceDelete)
	g.POST("/spaces/:spaceId/sync", d.spaceSync)
	registerChildSpaceRoutes(g, d)
	g.POST("/spaces/:spaceId/search", d.search)

	g.POST("/spaces/join", d.spaceJoin)
	// Service.Derive / DeriveId are deliberately NOT exposed: a
	// client-supplied seed would mint a permanent space (derived spaces
	// cannot be deleted) and invite silent seed collisions between
	// consumers.

	// One-to-one (direct) spaces — derived 1-1 shared by two identities.
	// Static `/spaces/one-to-one[...]` segments are registered before the
	// `:spaceId` matcher so they aren't swallowed (and there is no bare
	// POST /spaces/:spaceId to collide with). See docs/03-api.md § Spaces
	// and the SDK's docs/13-one-to-one-spaces.md. Discovery of incoming
	// (pending) requests is via the space list filtered on
	// status=one_to_one_pending — no bespoke endpoint.
	g.POST("/spaces/one-to-one", d.spaceOneToOne)
	g.POST("/spaces/one-to-one/register-incoming", d.spaceOneToOneRegisterIncoming)
	g.POST("/spaces/:spaceId/one-to-one/accept", d.spaceOneToOneAccept)
	g.POST("/spaces/:spaceId/one-to-one/decline", d.spaceOneToOneDecline)

	// Direct-add invites — spaces this account was added to by identity
	// (ACL add). Sender side is POST /v1/spaces/:spaceId/acl/add; incoming
	// invites surface via GET /v1/spaces?status=invite_pending — no
	// bespoke list endpoint, mirroring the 1-1 pattern.
	g.POST("/spaces/:spaceId/invite/accept", d.spaceInviteAccept)
	g.POST("/spaces/:spaceId/invite/decline", d.spaceInviteDecline)

	// The tech space is served only by the routes on
	// techAllowedRoutes; everything else with its :spaceId answers
	// 405 space.unsupported via techSpaceRouteGuard (techspace.go).

	// Object lifecycle + data plane.
	g.POST("/spaces/:spaceId/objects", d.objectCreate)
	g.POST("/spaces/:spaceId/objects/query", d.spaceQueryObjects)
	g.POST("/spaces/:spaceId/objects/query/subscribe", d.spaceQueryObjectsSubscribe)
	g.POST("/spaces/:spaceId/objects/aggregate", d.spaceAggregateObjects)
	g.GET("/spaces/:spaceId/objects/:objectId", d.objectGet)
	g.DELETE("/spaces/:spaceId/objects/:objectId", d.objectDelete)
	// Links and backlinks over the link index — consumer-side reads, no
	// SDK method behind them (handlers_backlinks.go).
	registerLinkRoutes(g, d)

	// Editor (module — see internal/editor). Atomic blocks + markdown
	// bridge on one editor collection: the canonical editor_blocks a
	// type shares, or a namespaced <typeId>_<key> instance a part
	// declares. Liveness reuses the per-object query/subscribe endpoint
	// with dataset=<collection>.
	g.GET("/spaces/:spaceId/objects/:objectId/editor/:collection/markdown", d.markdownGet)
	g.PUT("/spaces/:spaceId/objects/:objectId/editor/:collection/markdown", d.markdownSet)
	g.PATCH("/spaces/:spaceId/objects/:objectId/editor/:collection/markdown", d.markdownEdit)
	g.POST("/spaces/:spaceId/objects/:objectId/editor/:collection/markdown/append", d.markdownAppend)
	g.POST("/spaces/:spaceId/objects/:objectId/editor/:collection/blocks", d.blocksCreate)
	g.PATCH("/spaces/:spaceId/objects/:objectId/editor/:collection/blocks/:blockId", d.blocksPatch)
	g.DELETE("/spaces/:spaceId/objects/:objectId/editor/:collection/blocks/:blockId", d.blocksDelete)

	// Chat (module — see internal/chat; canonical-only, so the
	// collection is always chat_messages). Writes only here;
	// reads + liveness go through /query and /query/subscribe with
	// dataset=chat_messages.
	g.POST("/spaces/:spaceId/objects/:objectId/chat/messages", d.chatSend)
	g.PATCH("/spaces/:spaceId/objects/:objectId/chat/messages/:msgId", d.chatEdit)
	g.DELETE("/spaces/:spaceId/objects/:objectId/chat/messages/:msgId", d.chatDelete)
	g.POST("/spaces/:spaceId/objects/:objectId/chat/messages/:msgId/reactions/:emoji", d.chatReact)
	g.POST("/spaces/:spaceId/objects/:objectId/chat/read-all", d.chatReadAll)
	g.POST("/spaces/:spaceId/objects/:objectId/chat/messages/:msgId/read", d.chatRead)
	g.POST("/spaces/:spaceId/objects/:objectId/chat/messages/:msgId/reactions-read", d.chatReadReactions)

	// Read state (SDK Space.ReadState()): what became unread on this
	// device after a cursor. Marks are module writes (chat above).
	g.GET("/spaces/:spaceId/read-state/unread", d.readStateUnread)

	// Version history (SDK Space.History(); SDK
	// docs/version-history-proposal.md). Read-only; versions are the
	// ChangeIds every write already returns. The static `diff` segment
	// is registered before the `:version` matcher so it isn't
	// swallowed.
	g.GET("/spaces/:spaceId/objects/:objectId/history", d.historyList)
	g.GET("/spaces/:spaceId/objects/:objectId/history/diff", d.historyDiff)
	g.GET("/spaces/:spaceId/objects/:objectId/history/:version", d.historyViewAt)
	g.GET("/spaces/:spaceId/objects/:objectId/history/:version/datasets/:dataset/records/:recordId", d.historyRecordAt)

	g.POST("/spaces/:spaceId/query", d.spaceQuery)
	g.POST("/spaces/:spaceId/query/subscribe", d.spaceQuerySubscribe)
	g.POST("/spaces/:spaceId/aggregate", d.spaceAggregate)
	g.POST("/spaces/:spaceId/modify", d.spaceModify)
	g.POST("/spaces/:spaceId/upsert", d.spaceUpsert)
	g.POST("/spaces/:spaceId/delete-records", d.spaceDeleteRecords)

	// Dataset schema discovery — JSON Schema (with per-field x-scope) for
	// every dataset the space hosts. See Space.Datasets().
	g.GET("/spaces/:spaceId/datasets", d.spaceDatasets)
	// A shared dataset read across every object that holds it.
	g.POST("/spaces/:spaceId/datasets/query", d.spaceQueryDataset)
	g.POST("/spaces/:spaceId/datasets/query/subscribe", d.spaceQueryDatasetSubscribe)
	g.POST("/spaces/:spaceId/datasets/aggregate", d.spaceAggregateDataset)

	// Types.
	g.GET("/spaces/:spaceId/types", d.typeList)
	g.POST("/spaces/:spaceId/types", d.typeCreate)
	g.GET("/spaces/:spaceId/collections", d.collectionList)
	g.POST("/spaces/:spaceId/collections", d.collectionCreate)
	g.GET("/spaces/:spaceId/collections/:collectionId", d.collectionGet)
	g.PATCH("/spaces/:spaceId/collections/:collectionId", d.collectionPatch)
	g.DELETE("/spaces/:spaceId/collections/:collectionId", d.collectionDelete)
	g.GET("/spaces/:spaceId/collections/:collectionId/properties", d.collectionProperties)
	g.POST("/spaces/:spaceId/collections/:collectionId/properties", d.collectionAddProperty)
	g.DELETE("/spaces/:spaceId/collections/:collectionId/properties/:propId", d.collectionRemoveProperty)
	g.PATCH("/spaces/:spaceId/collections/:collectionId/properties/:propId", d.collectionPatchProperty)
	g.GET("/spaces/:spaceId/types/:typeId", d.typeGet)
	g.PATCH("/spaces/:spaceId/types/:typeId", d.typePatch)
	g.DELETE("/spaces/:spaceId/types/:typeId", d.typeDelete)
	g.GET("/spaces/:spaceId/types/:typeId/properties", d.typeProperties)
	g.POST("/spaces/:spaceId/types/:typeId/properties", d.typeAddProperty)
	g.DELETE("/spaces/:spaceId/types/:typeId/properties/:propId", d.typeRemoveProperty)
	g.PATCH("/spaces/:spaceId/types/:typeId/properties/:propId", d.typePatchProperty)

	// Parts and their datasets on user types (handlers_typeparts.go,
	// handlers_typedatasets.go). A part is a display unit owning
	// datasets served by a module; behavioral parts pin first-write,
	// display parts patch; the data path is the existing
	// dataset-parameterized modify/query (dataset = the computed
	// collection) plus POST /spaces/:spaceId/upsert for id:user
	// records datasets.
	g.GET("/spaces/:spaceId/types/:typeId/parts", d.typeParts)
	g.POST("/spaces/:spaceId/types/:typeId/parts", d.typeAddPart)
	g.PATCH("/spaces/:spaceId/types/:typeId/parts/:partId", d.typePatchPart)
	g.DELETE("/spaces/:spaceId/types/:typeId/parts/:partId", d.typeRemovePart)
	g.POST("/spaces/:spaceId/types/:typeId/parts/:partId/datasets", d.typeAddDataset)
	g.GET("/spaces/:spaceId/types/:typeId/datasets", d.typeDatasets)
	g.PATCH("/spaces/:spaceId/types/:typeId/datasets/:defId", d.typePatchDataset)
	g.DELETE("/spaces/:spaceId/types/:typeId/datasets/:defId", d.typeRemoveDataset)
	g.POST("/spaces/:spaceId/types/:typeId/datasets/:defId/fields", d.typeAddDatasetField)
	g.PATCH("/spaces/:spaceId/types/:typeId/datasets/:defId/fields/:fieldId", d.typePatchDatasetField)
	g.DELETE("/spaces/:spaceId/types/:typeId/datasets/:defId/fields/:fieldId", d.typeRemoveDatasetField)
	g.POST("/spaces/:spaceId/types/:typeId/datasets/:defId/indexes", d.typeAddDatasetIndex)
	g.DELETE("/spaces/:spaceId/types/:typeId/datasets/:defId/indexes/:indexId", d.typeRemoveDatasetIndex)

	// Properties. Scoped properties (v0.0.11) unified the former
	// base/account/device set endpoints into one scope-aware Set — the
	// patch's propIds determine the scope (all must share one).
	g.GET("/spaces/:spaceId/properties/:objectId", d.propertiesGet)
	g.POST("/spaces/:spaceId/properties/:objectId/set/:typeId", d.propertiesSet)
	g.POST("/spaces/:spaceId/properties/:objectId/type/:typeId", d.propertiesSetType)
	g.POST("/spaces/:spaceId/properties/:objectId/collections/:collectionId", d.propertiesAttachCollection)
	g.DELETE("/spaces/:spaceId/properties/:objectId/collections/:collectionId", d.propertiesDetachCollection)

	// Members. Static segments before the :identity wildcard so /me,
	// /requests, and /subscribe don't get swallowed by the param matcher.
	g.GET("/spaces/:spaceId/members", d.memberList)
	g.GET("/spaces/:spaceId/members/me", d.memberMe)
	g.GET("/spaces/:spaceId/members/requests", d.memberJoinRequests)
	g.GET("/spaces/:spaceId/members/subscribe", d.subscribeMembers)
	g.GET("/spaces/:spaceId/members/:identity", d.memberGet)

	// Invites — owner/admin side mints + revokes; joiners use the
	// /v1/spaces/join endpoint with the share-friendly token.
	g.POST("/spaces/:spaceId/invites", d.inviteCreate)
	g.GET("/spaces/:spaceId/invites", d.inviteList)
	g.GET("/spaces/:spaceId/invites/:recordId", d.inviteGet)
	g.DELETE("/spaces/:spaceId/invites", d.inviteRevokeAll)
	g.DELETE("/spaces/:spaceId/invites/:recordId", d.inviteRevoke)

	// Guest key — public read-only access. Owner mints/revokes; holders
	// use /v1/spaces/join with the guest token (auto-detected), remove
	// with the regular DELETE /v1/spaces/:spaceId.
	g.POST("/spaces/:spaceId/guest-key", d.guestKeyCreate)
	g.DELETE("/spaces/:spaceId/guest-key", d.guestKeyRevoke)

	// ACL — owner/admin operations on the membership state.
	g.POST("/spaces/:spaceId/acl/accept", d.aclAccept)
	g.POST("/spaces/:spaceId/acl/decline", d.aclDecline)
	g.POST("/spaces/:spaceId/acl/permissions", d.aclChangePermissions)
	g.POST("/spaces/:spaceId/acl/remove", d.aclRemove)
	g.POST("/spaces/:spaceId/acl/add", d.aclAdd)
	g.POST("/spaces/:spaceId/acl/ownership", d.aclOwnership)
	g.POST("/spaces/:spaceId/acl/self-remove", d.aclSelfRemove)
	g.POST("/spaces/:spaceId/acl/cancel-join", d.aclCancelJoin)
	g.POST("/spaces/:spaceId/acl/stop-sharing", d.aclStopSharing)

	// Files (files v2 — see internal/server/handlers_files.go and
	// docs/17-files.md). Attach streams the raw request body (exempt
	// from the global BodyLimit — see routes.go); /content serves raw
	// bytes with Range support. Static segments (stats, subscribe)
	// before the :fileId matcher so they aren't swallowed. Payload-row
	// reads go through the per-object files/query[/subscribe] bridge —
	// the payloads dataset lives on a derived child object the generic
	// /query can't reach.
	g.POST("/spaces/:spaceId/objects/:objectId/files", d.fileAttach)
	g.POST("/spaces/:spaceId/objects/:objectId/files/query", d.filesQuery)
	g.POST("/spaces/:spaceId/objects/:objectId/files/query/subscribe", d.filesQuerySubscribe)
	g.GET("/spaces/:spaceId/files", d.fileList)
	g.GET("/spaces/:spaceId/files/stats", d.fileStats)
	g.GET("/spaces/:spaceId/files/subscribe", d.fileSubscribe)
	g.GET("/spaces/:spaceId/files/:fileId", d.fileGet)
	g.GET("/spaces/:spaceId/files/:fileId/content", d.fileContent)
	g.GET("/spaces/:spaceId/files/:fileId/status", d.fileStatusGet)
	g.POST("/spaces/:spaceId/files/:fileId/pin", d.filePin)
	g.POST("/spaces/:spaceId/files/:fileId/retry", d.fileRetry)
	g.POST("/spaces/:spaceId/files/:fileId/offload", d.fileOffload)
	g.DELETE("/spaces/:spaceId/files/:fileId", d.fileDelete)

	// Sync status — per-space rollup + per-object state. The peers
	// row stays 501 until the SDK exposes a stable per-space peer
	// list on SyncStatusAPI (DebugAPI.Space surfaces the diagnostic
	// equivalent today, see /debug below).
	g.GET("/spaces/:spaceId/sync-status", d.syncStatusSpaceGet)
	g.GET("/spaces/:spaceId/sync-status/objects/:objectId", d.syncStatusObjectGet)
	g.GET("/spaces/:spaceId/sync-status/objects/:objectId/subscribe", d.syncStatusObjectSubscribe)
	g.GET("/spaces/:spaceId/sync-status/peers", notImplemented("SyncStatus.Peers"))

	// Debug — diagnostic surface; not a stable interface. Production UI
	// should use /sync-status (above) once the SDK lands the
	// production-grade methods. See internal/api/debug.go and
	// any-sync-sdk/space/debug.go for the field-level docs.
	g.GET("/spaces/:spaceId/debug", d.debugSpace)
	g.GET("/spaces/:spaceId/debug/objects/:objectId", d.debugObject)
}

// anySpaceTypeRe is the shape of SpaceCreateRequest.AnySpaceType.
var anySpaceTypeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// @Summary		Create a space
// @Description	spaceType names the type of the space: any.space, also when empty, or any.organization, a space that can have child spaces. With parentSpaceId the space is created as a child of that organization, of type any.organization.space. Creation is local either way; the network accepts a child when it is first pushed, and SpaceInfo.refusal names a check it failed. anySpaceType says what the account uses the space for and is read back on the space, a child's included: a child takes none from its organization.
// @Tags			spaces
// @Accept			json
// @Produce		json
// @Param			body	body		api.SpaceCreateRequest	true	"Space params"
// @Success		201		{object}	api.SpaceInfo
// @Failure		400		{object}	api.ErrorEnvelope	"request.invalid_field — spaceType is not any.space or any.organization, or with parentSpaceId not any.organization.space; parentSpaceId is not a space id; anySpaceType is not a lowercase slug of at most 64 characters"
// @Failure		403		{object}	api.ErrorEnvelope	"space.parent_permission_denied — the parent's live ACL (when loaded) or row shows the account's role below writer; nothing is created"
// @Failure		404		{object}	api.ErrorEnvelope	"space.not_found — the account has no space parentSpaceId"
// @Failure		409		{object}	api.ErrorEnvelope	"space.derived_exists — the account holds a derived space for this anySpaceType; space.parent_invalid — the parent is not an organization; space.deleted, space.not_accepted — the parent is not an accepted space of the account"
// @Failure		500		{object}	api.ErrorEnvelope
// @Router			/spaces [post]
func (d *deps) spaceCreate(c echo.Context) error {
	req, ok := bindBodyStrict[api.SpaceCreateRequest](c, "")
	if !ok {
		return nil
	}
	if req.AnySpaceType != "" && !anySpaceTypeRe.MatchString(req.AnySpaceType) {
		return writeError(c, http.StatusBadRequest, "request.invalid_field",
			"anySpaceType must be a lowercase slug of at most 64 characters",
			map[string]any{"field": "anySpaceType"})
	}
	key := limitedKey(c)
	if key != nil && (req.ParentSpaceId != "" || req.AnySpaceType != "" || req.SpaceType != "" && req.SpaceType != space.SpaceTypeAny) {
		return tokenForbidden(c, "this key creates ordinary spaces only: no parentSpaceId, no anySpaceType, and no spaceType but any.space")
	}
	// A child has one type, so spaceType beside parentSpaceId names that
	// type or nothing.
	if req.ParentSpaceId != "" && req.SpaceType != "" && req.SpaceType != space.SpaceTypeOrganizationSpace {
		return writeError(c, http.StatusBadRequest, "request.invalid_field",
			"unsupported spaceType with a parentSpaceId (allowed: any.organization.space or empty)",
			map[string]any{"spaceType": req.SpaceType})
	}
	// A derived space the account holds for this use is the space for
	// it. Its row is marked here too, so the refusal holds before the
	// account's start has marked it.
	if def, ok := d.derivedSpaceForUse(req.AnySpaceType); ok {
		marked, err := claimDerivedSpace(c.Request().Context(), d.sdk.Spaces(), def)
		if err != nil {
			return sdkOpError(c, err, map[string]any{"spaceId": def.SpaceId})
		}
		if marked {
			return writeError(c, http.StatusConflict, "space.derived_exists",
				"the account holds a derived space for this anySpaceType; no second space is created",
				map[string]any{"anySpaceType": req.AnySpaceType, "spaceId": def.SpaceId})
		}
	}
	if req.ParentSpaceId != "" {
		return d.spaceCreateChild(c, req)
	}
	sp, err := d.sdk.Spaces().Create(c.Request().Context(), space.CreateRequest{
		Name:         req.Name,
		Description:  req.Description,
		IconCID:      req.IconCID,
		SpaceType:    req.SpaceType,
		AnySpaceType: req.AnySpaceType,
	})
	if err != nil {
		// SpaceType allow-list rejection. Notably hit by clients still
		// sending the pre-rename "anytype.space" literal.
		if errors.Is(err, space.ErrBadSpaceType) {
			return writeError(c, http.StatusBadRequest, "request.invalid_field",
				"unsupported spaceType (allowed: any.space, any.organization or empty; any.organization.space with a parentSpaceId)",
				map[string]any{"spaceType": req.SpaceType})
		}
		return spaceError(c, err, "")
	}
	if key != nil {
		// The space exists, so the key gets it also when the caller has left.
		if err := d.keys.Load().addSpace(context.WithoutCancel(c.Request().Context()), key.Id, sp.Id()); err != nil {
			return sdkOpError(c, err, map[string]any{"spaceId": sp.Id()})
		}
	}
	return c.JSON(http.StatusCreated, key.spaceInfo(d.spaceToAPI(c.Request().Context(), sp)))
}

// spaceCreateChild serves POST /v1/spaces with a parentSpaceId —
// Service.CreateChild. spaceCreate has checked spaceType.
func (d *deps) spaceCreateChild(c echo.Context, req *api.SpaceCreateRequest) error {
	sp, err := d.sdk.Spaces().CreateChild(c.Request().Context(), space.CreateChildRequest{
		ParentSpaceId: req.ParentSpaceId,
		Name:          req.Name,
		Description:   req.Description,
		IconCID:       req.IconCID,
		AnySpaceType:  req.AnySpaceType,
	})
	if err != nil {
		if errors.Is(err, space.ErrBadSpaceId) {
			return badSpaceIdError(c, "parentSpaceId")
		}
		return spaceErrorDetails(c, err, map[string]any{"parentSpaceId": req.ParentSpaceId})
	}
	return c.JSON(http.StatusCreated, d.spaceToAPI(c.Request().Context(), sp))
}

// @Summary	List spaces
// @Tags		spaces
// @Produce	json
// @Param		status	query		string	false	"Filter by status; defaults to active-only. Pass 'all' to include deleted/dead rows."
// @Success	200	{object}	api.SpaceListResponse
// @Failure	500	{object}	api.ErrorEnvelope
// @Router		/spaces [get]
func (d *deps) spaceList(c echo.Context) error {
	ctx := c.Request().Context()
	infos, err := d.sdk.Spaces().List(ctx)
	if err != nil {
		return spaceError(c, err, "")
	}
	// Default to active spaces only: deleted rows stay in the list as
	// sticky tombstones, and pending/declined 1-1s are requests, not
	// spaces. `?status=all` (or an explicit status) opts into the rest.
	statusFilter := c.QueryParam("status")
	if statusFilter == "" {
		statusFilter = api.SpaceStatusActive
	}
	key := limitedKey(c)
	out := make([]api.SpaceInfo, 0, len(infos))
	for _, info := range infos {
		if !key.allows(info.Id, accessSpaceRead) {
			continue
		}
		if statusFilter != "all" && spaceStatusString(info.Status) != statusFilter {
			continue
		}
		row := spaceInfoToAPI(info)
		// The spaceIndex object id is a function of the space id: the
		// list loads no space. Only active rows carry it.
		if info.Status == space.StatusActive {
			if id, err := space.SpaceIndexObjectId(info.Id); err == nil {
				row.SpaceIndexObjectId = id
			}
		}
		out = append(out, key.spaceInfo(row))
	}
	return c.JSON(http.StatusOK, api.SpaceListResponse{Spaces: out})
}

// @Summary	Get a space
// @Tags		spaces
// @Produce	json
// @Param		spaceId	path		string	true	"Space ID"
// @Success	200		{object}	api.SpaceInfo
// @Failure	500		{object}	api.ErrorEnvelope
// @Router		/spaces/{spaceId} [get]
func (d *deps) spaceGet(c echo.Context) error {
	id := c.Param("spaceId")
	ctx := c.Request().Context()
	// Row status first, Get only for active rows — same care the list
	// handler takes. Service.Get materializes the space (a missing
	// local storage triggers any-sync's SpacePull bootstrap), so
	// calling it on a pending row would download a not-yet-accepted
	// join / 1-1 / direct-add invite, or pointlessly load a tombstone.
	// Those rows serve the index row info instead. Unknown (empty
	// statuses — legacy rows with no info) loads like active, matching
	// the SDK's own materialization guard.
	infos, lErr := d.sdk.Spaces().List(ctx)
	if lErr == nil {
		for _, info := range infos {
			if info.Id == id && info.Status != space.StatusActive && info.Status != space.StatusUnknown {
				return c.JSON(http.StatusOK, limitedKey(c).spaceInfo(spaceInfoToAPI(info)))
			}
		}
	}
	sp, err := d.sdk.Spaces().Get(ctx, id)
	if err != nil {
		return spaceError(c, err, id)
	}
	return c.JSON(http.StatusOK, limitedKey(c).spaceInfo(d.spaceToAPI(ctx, sp)))
}

// spaceUpdate handles PATCH /v1/spaces/:spaceId.
//
//	@Summary	Update space metadata
//	@Tags		spaces
//	@Accept		json
//	@Param		spaceId	path	string					true	"Space ID"
//	@Param		body	body	api.SpaceUpdateRequest	true	"At least one field required"
//	@Success	204
//	@Failure	400	{object}	api.ErrorEnvelope
//	@Failure	403	{object}	api.ErrorEnvelope	"space.read_only — a member without write permission, or a removed one whose row is not deleted yet"
//	@Failure	409	{object}	api.ErrorEnvelope	"space.deleted — the space is deleted, or the account was removed from it"
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Router		/spaces/{spaceId} [patch]
func (d *deps) spaceUpdate(c echo.Context) error {
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return errResp
	}
	req, ok := bindBodyStrict[api.SpaceUpdateRequest](c, "")
	if !ok {
		return nil
	}
	if req.Name == nil && req.Description == nil && req.IconCID == nil {
		return writeError(c, http.StatusBadRequest, "request.missing_field",
			"at least one of name, description, iconCid is required", nil)
	}
	if err := sp.SetMetadata(c.Request().Context(), space.SetMetadataRequest{
		Name:        req.Name,
		Description: req.Description,
		IconCID:     req.IconCID,
	}); err != nil {
		return spaceUpdateError(c, err, sp.Id())
	}
	return c.NoContent(http.StatusNoContent)
}

// spaceUpdateError maps the errors of Space.SetMetadata, a synced write.
func spaceUpdateError(c echo.Context, err error, spaceId string) error {
	if writeRefused(err) {
		return writeError(c, http.StatusForbidden, "space.read_only", readOnlyMessage,
			map[string]any{"spaceId": spaceId})
	}
	return spaceError(c, err, spaceId)
}

// spaceSync forces an immediate head-sync (diff) round against the
// space's responsible nodes instead of waiting for the periodic
// headsync timer. Blocks until the round completes. Normal operation
// never needs this — periodic + reactive sync keep the space current —
// it exists for on-demand convergence ("sync now", tests).
//
//	@Summary	Force an immediate head-sync round (sync now)
//	@Tags		spaces
//	@Param		spaceId	path	string	true	"Space ID"
//	@Success	204
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Router		/spaces/{spaceId}/sync [post]
func (d *deps) spaceSync(c echo.Context) error {
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return errResp
	}
	d.refreshGrantsOnManualSync(sp.Id())
	if err := sp.SyncHeads(c.Request().Context()); err != nil {
		return sdkOpError(c, err, map[string]any{"spaceId": sp.Id()})
	}
	return c.NoContent(http.StatusNoContent)
}

// @Summary		Delete a space
// @Description	Offline-first: the row reads deleted and the local copy is removed with no network, and the network delete, the owner's alone, follows. The delete takes an answer of the coordinator first for an organization the account owns, for an organization whose owner this device does not know, and for a row with no type yet that shows the account as the owner and names no parent: it is sent to the coordinator, which is waited for at most five seconds, and nothing is written without an answer that settles it. A row with no type and no role is deleted with no answer.
// @Tags			spaces
// @Param			spaceId	path	string	true	"Space ID"
// @Success		204
// @Failure		409	{object}	api.ErrorEnvelope	"account.plan_required — withdrawing a pending join requires a sync plan; acl.space_deleted — withdrawing a pending join while the network holds the space as deleted or in pending deletion; space.has_children — the space still has child spaces; details.childSpaceId names one when the account's own space list holds a child of the space; space.derived_undeletable — a derived space"
// @Failure		500	{object}	api.ErrorEnvelope
// @Failure		503	{object}	api.ErrorEnvelope	"network.unreachable — an organization the account owns or whose owner this device does not know, or a row with no type yet that shows the account as the owner and names no parent: the coordinator gave no answer that settles the delete; or a joining row whose withdrawal reached no coordinator or node. Nothing is written on this device; the deletion can be pending on the network, when the network took it and its answer was lost. Repeat the call: 204 says the delete is done, by this call or the one before, and another 503 that the network still gave no answer"
// @Router			/spaces/{spaceId} [delete]
func (d *deps) spaceDelete(c echo.Context) error {
	id := c.Param("spaceId")
	// Registry pre-check: catches derived ids with no tech-space row
	// yet, which the SDK's flag-based refusal cannot see.
	if d.isDerivedSpaceId(id) {
		return spaceError(c, space.ErrIsDerivedSpace, id)
	}
	if err := d.sdk.Spaces().Delete(c.Request().Context(), id); err != nil {
		return d.spaceDeleteError(c, err, id)
	}
	return c.NoContent(http.StatusNoContent)
}

// unsettledDeleteMessage is the message of 503 network.unreachable on
// the delete of an organization or the withdrawal of a joining row.
const unsettledDeleteMessage = "the network gave no answer that settles the delete: nothing is written on this device, and the deletion can be pending on the network; repeat the call"

// spaceDeleteError maps the errors of Service.Delete.
func (d *deps) spaceDeleteError(c echo.Context, err error, spaceId string) error {
	switch {
	case errors.Is(err, space.ErrSpaceHasChildren):
		return spaceErrorDetails(c, err, d.hasChildrenDetails(c.Request().Context(), spaceId))
	case errors.Is(err, space.ErrCoordinatorSpaceDeleted):
		return writeError(c, http.StatusConflict, "acl.space_deleted",
			"the network refuses ACL changes for this space: it is deleted there, or its owner's account deletion is pending",
			map[string]any{"spaceId": spaceId})
	// The network gave no answer that settles the delete of an
	// organization or the withdrawal of a joining row: nothing is written
	// here, and the network may have taken it. Matched before the context
	// errors, which the SDK's own wait for that answer ends with.
	case errors.Is(err, space.ErrOffline):
		return writeError(c, http.StatusServiceUnavailable, "network.unreachable",
			unsettledDeleteMessage, map[string]any{"spaceId": spaceId})
	}
	return spaceError(c, err, spaceId)
}

// spaceOneToOne handles POST /v1/spaces/one-to-one — Service.OneToOne.
// Derives the 1-1 (direct) space shared with the given account identity
// and activates it locally (implicit self-approval → status active).
// Same id regardless of key order; idempotent; overrides a prior local
// decline (un-decline).
//
//	@Summary	Open a 1-1 (direct) space
//	@Tags		spaces
//	@Accept		json
//	@Produce	json
//	@Param		body	body		api.SpaceOneToOneRequest	true	"Peer account identity"
//	@Success	201		{object}	api.SpaceInfo
//	@Failure	400		{object}	api.ErrorEnvelope
//	@Failure	500		{object}	api.ErrorEnvelope
//	@Router		/spaces/one-to-one [post]
func (d *deps) spaceOneToOne(c echo.Context) error {
	req, ok := bindBodyStrict[api.SpaceOneToOneRequest](c, "")
	if !ok {
		return nil
	}
	if req.OtherIdentity == "" {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "otherIdentity required", nil)
	}
	sp, err := d.sdk.Spaces().OneToOne(c.Request().Context(), req.OtherIdentity)
	if err != nil {
		return oneToOneError(c, err, "otherIdentity")
	}
	return c.JSON(http.StatusCreated, d.spaceToAPI(c.Request().Context(), sp))
}

// spaceOneToOneAccept handles POST /v1/spaces/:spaceId/one-to-one/accept
// — Service.AcceptOneToOne. Approves an incoming pending 1-1 by space id
// (the peer identity is read off the row), materializing and activating
// it. Equivalent to re-running OneToOne(peer); idempotent.
//
//	@Summary	Accept an incoming 1-1 (direct) space
//	@Tags		spaces
//	@Produce	json
//	@Param		spaceId	path		string	true	"Space ID (from a one_to_one_pending row)"
//	@Success	200		{object}	api.SpaceInfo
//	@Failure	500		{object}	api.ErrorEnvelope
//	@Router		/spaces/{spaceId}/one-to-one/accept [post]
func (d *deps) spaceOneToOneAccept(c echo.Context) error {
	id := c.Param("spaceId")
	sp, err := d.sdk.Spaces().AcceptOneToOne(c.Request().Context(), id)
	if err != nil {
		return spaceError(c, err, id)
	}
	return c.JSON(http.StatusOK, d.spaceToAPI(c.Request().Context(), sp))
}

// spaceOneToOneDecline handles POST /v1/spaces/:spaceId/one-to-one/decline
// — Service.DeclineOneToOne. Rejects an incoming pending 1-1, writing a
// synced sticky marker so it is suppressed on every device and never
// auto-resurfaces. A later explicit POST /v1/spaces/one-to-one overrides
// it.
//
//	@Summary	Decline an incoming 1-1 (direct) space
//	@Tags		spaces
//	@Param		spaceId	path	string	true	"Space ID (from a one_to_one_pending row)"
//	@Success	204
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Router		/spaces/{spaceId}/one-to-one/decline [post]
func (d *deps) spaceOneToOneDecline(c echo.Context) error {
	id := c.Param("spaceId")
	if err := d.sdk.Spaces().DeclineOneToOne(c.Request().Context(), id); err != nil {
		return spaceError(c, err, id)
	}
	return c.NoContent(http.StatusNoContent)
}

// spaceOneToOneRegisterIncoming handles
// POST /v1/spaces/one-to-one/register-incoming — Service.RegisterIncoming.
// The out-of-band discovery path: record an incoming 1-1 request learned
// through the app's own channel (QR, link, member list) as a device-local
// one_to_one_pending row for the user to approve, without materializing
// storage. No-op if a row for the derived space already exists.
//
//	@Summary	Register an out-of-band incoming 1-1 request
//	@Tags		spaces
//	@Accept		json
//	@Param		body	body	api.SpaceRegisterIncomingRequest	true	"Peer identity + optional display hint"
//	@Success	204
//	@Failure	400	{object}	api.ErrorEnvelope
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Router		/spaces/one-to-one/register-incoming [post]
func (d *deps) spaceOneToOneRegisterIncoming(c echo.Context) error {
	req, ok := bindBodyStrict[api.SpaceRegisterIncomingRequest](c, "")
	if !ok {
		return nil
	}
	if req.PeerIdentity == "" {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "peerIdentity required", nil)
	}
	err := d.sdk.Spaces().RegisterIncoming(c.Request().Context(), req.PeerIdentity, space.AccountMetadata{
		Name:        req.DisplayHint.Name,
		Description: req.DisplayHint.Description,
		IconCID:     req.DisplayHint.IconCID,
	})
	if err != nil {
		return oneToOneError(c, err, "peerIdentity")
	}
	return c.NoContent(http.StatusNoContent)
}

// spaceInviteAccept handles POST /v1/spaces/:spaceId/invite/accept —
// Service.AcceptInvite. Approves a direct-add invite: the account is
// already an ACL member, so accept flips the synced status to active
// (every device converges) and loads the space. 200 with the loaded
// space, or 202 when the content isn't pullable yet — loading continues
// durably in the background; poll GET /v1/spaces/:spaceId for the flip.
// Idempotent; also overrides a prior decline.
//
//	@Summary	Accept a direct-add invite
//	@Tags		spaces
//	@Produce	json
//	@Param		spaceId	path		string	true	"Space ID (from an invite_pending row)"
//	@Success	200		{object}	api.SpaceInfo	"Accepted and loaded"
//	@Success	202		{object}	api.SpaceInfo	"Accepted; load continues in background"
//	@Failure	404		{object}	api.ErrorEnvelope
//	@Failure	409		{object}	api.ErrorEnvelope
//	@Failure	500		{object}	api.ErrorEnvelope
//	@Router		/spaces/{spaceId}/invite/accept [post]
func (d *deps) spaceInviteAccept(c echo.Context) error {
	id := c.Param("spaceId")
	sp, err := d.sdk.Spaces().AcceptInvite(c.Request().Context(), id)
	if err == nil {
		return c.JSON(http.StatusOK, d.spaceToAPI(c.Request().Context(), sp))
	}
	// spaceimpl.ErrInviteAcceptPending is internal-only; match the
	// documented error string (same pragmatic pattern as spaceJoin).
	if strings.Contains(err.Error(), "invite accepted; space load pending") {
		infos, lErr := d.sdk.Spaces().List(c.Request().Context())
		if lErr == nil {
			for _, info := range infos {
				if info.Id == id {
					return c.JSON(http.StatusAccepted, spaceInfoToAPI(info))
				}
			}
		}
		return c.JSON(http.StatusAccepted, api.SpaceInfo{
			Id:     id,
			Status: api.SpaceStatusActive,
		})
	}
	return inviteStateError(c, err, id)
}

// spaceInviteDecline handles POST /v1/spaces/:spaceId/invite/decline —
// Service.DeclineInvite. Rejects a direct-add invite: a synced sticky
// marker suppresses it on every device; a later accept overrides it. No
// ACL change happens — the account stays a member on the space's ACL.
//
//	@Summary	Decline a direct-add invite
//	@Tags		spaces
//	@Param		spaceId	path	string	true	"Space ID (from an invite_pending row)"
//	@Success	204
//	@Failure	404	{object}	api.ErrorEnvelope
//	@Failure	409	{object}	api.ErrorEnvelope
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Router		/spaces/{spaceId}/invite/decline [post]
func (d *deps) spaceInviteDecline(c echo.Context) error {
	id := c.Param("spaceId")
	if err := d.sdk.Spaces().DeclineInvite(c.Request().Context(), id); err != nil {
		return inviteStateError(c, err, id)
	}
	return c.NoContent(http.StatusNoContent)
}

// inviteStateError maps the AcceptInvite / DeclineInvite family of SDK
// errors to the canonical envelope.
//
// STOPGAP: matched on message text until the SDK exports errors.Is-able
// sentinels for this family.
func inviteStateError(c echo.Context, err error, spaceID string) error {
	msg := err.Error()
	switch {
	case errors.Is(err, space.ErrNotMember):
		return writeError(c, http.StatusConflict, "space.not_a_member",
			"the account was removed from the space; the invite is no longer valid",
			map[string]any{"spaceId": spaceID})
	case strings.Contains(msg, "is a 1-1 space"):
		return writeError(c, http.StatusBadRequest, "request.invalid_field",
			"this is a 1-1 space — use the one-to-one accept/decline endpoints",
			map[string]any{"spaceId": spaceID})
	case strings.Contains(msg, "not invite-pending"):
		return writeError(c, http.StatusConflict, "space.not_invite_pending",
			"space is not awaiting invite approval", map[string]any{"spaceId": spaceID})
	case strings.Contains(msg, "is deleted"):
		return writeError(c, http.StatusConflict, "space.deleted",
			"space is deleted", map[string]any{"spaceId": spaceID})
	default:
		return spaceError(c, err, spaceID)
	}
}

// oneToOneError maps the OneToOne / RegisterIncoming family of SDK errors
// to the canonical envelope.
//
// STOPGAP: matched on message text. The SDK rejects self-pairing and
// undecodable identities but doesn't yet export errors.Is-able sentinels
// for them (same pragmatic pattern spaceJoin uses for "join pending").
// Grow this into an errors.Is map once the SDK exports the sentinels.
// `field` is the request field the identity came from (otherIdentity /
// peerIdentity), echoed in details.
func oneToOneError(c echo.Context, err error, field string) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "cannot pair with self"):
		return writeError(c, http.StatusBadRequest, "request.invalid_field",
			"cannot open a 1-1 space with your own identity",
			map[string]any{"field": field, "reason": "self"})
	case strings.Contains(msg, "decode identity"):
		return writeError(c, http.StatusBadRequest, "request.invalid_field",
			"invalid account identity",
			map[string]any{"field": field})
	default:
		return spaceError(c, err, "")
	}
}

// spaceError maps SDK-side errors to the canonical envelope. It is
// deliberately conservative: it recognizes the exported errors.Is-able
// sentinels plus context errors and falls back to 500 + internal for
// everything else. As the SDK grows more sentinels we should grow this
// map (e.g. ErrSpaceExists → 409 space.exists).
func spaceError(c echo.Context, err error, spaceID string) error {
	var details map[string]any
	if spaceID != "" {
		details = map[string]any{"spaceId": spaceID}
	}
	return spaceErrorDetails(c, err, details)
}

// spaceErrorDetails is spaceError with the details given: the id under
// the name the request carried it by.
func spaceErrorDetails(c echo.Context, err error, details map[string]any) error {
	// Before the context case: a dial timeout in the cause matches
	// context.DeadlineExceeded too.
	if errors.Is(err, space.ErrSpaceNotAvailable) && c.Request().Context().Err() == nil {
		handlerLog.Warn("space not available", zap.Any("details", details), zap.Error(err), errkind.Field(err))
		return writeError(c, http.StatusConflict, "space.not_available",
			"the space cannot be opened on this device", details)
	}
	if networkUnreachable(c, err) {
		return writeNetworkUnreachable(c, err, details)
	}
	if requestCancelled(c, err) {
		return writeError(c, http.StatusServiceUnavailable, "server.unavailable", "request cancelled", nil)
	}
	if errors.Is(err, space.ErrPlanRequired) {
		return planRequiredError(c, details)
	}
	if resp, done := unsupportedError(c, err, details); done {
		return resp
	}
	if resp, done := childSpaceError(c, err, details); done {
		return resp
	}
	if errors.Is(err, space.ErrSpaceUnknown) {
		return writeError(c, http.StatusNotFound, "space.not_found",
			"space not found", details)
	}
	if errors.Is(err, space.ErrSpaceNotAccepted) {
		return writeError(c, http.StatusConflict, "space.not_accepted",
			"space join is pending approval; not materialized on this device", details)
	}
	if errors.Is(err, space.ErrSpaceDeleted) {
		return writeError(c, http.StatusConflict, "space.deleted",
			"space is deleted", details)
	}
	if errors.Is(err, space.ErrIsDerivedSpace) {
		return writeError(c, http.StatusConflict, "space.derived_undeletable",
			"derived spaces are permanent and cannot be deleted", details)
	}
	if errors.Is(err, space.ErrCRDTVersionNewer) {
		return crdtVersionNewerError(c, err, details)
	}
	handlerLog.Error("unclassified space error", zap.Error(err), errkind.Field(err))
	return writeError(c, http.StatusInternalServerError, "internal", "internal error", details)
}

func spaceInfoToAPI(info space.SpaceInfo) api.SpaceInfo {
	out := api.SpaceInfo{
		Id:           info.Id,
		Type:         info.Type,
		SpaceType:    info.SpaceType,
		AnySpaceType: info.AnySpaceType,
		Author:       info.Author,
		Name:         info.Name,
		Description:  info.Description,
		IconCID:      info.IconCID,
		Status:       spaceStatusString(info.Status),
		OwnRole:      spacePermissionString(info.OwnRole),
		CreatedAt:    info.CreatedAt,
		Settings:     info.Settings,
		Derived:      info.Derived,

		ParentSpaceId:   info.ParentSpaceId,
		Refusal:         spaceRefusalString(info.Refusal),
		UpgradeRequired: info.UpgradeRequired,
	}
	if pk := info.PushKeys; pk != nil {
		out.Push = &api.SpacePushKeys{
			SpaceKey: pk.SpaceKey,
			EncKey:   pk.EncKey,
			EncKeyId: pk.EncKeyId,
		}
	}
	return out
}

// spaceToAPI is the Space-handle variant of spaceInfoToAPI —
// populates SpaceIndexObjectId from the resident space handle, plus
// the derived agent config / secrets ids. Resolution is best-effort:
// on failure a field is omitted rather than failing the whole
// response (mirrors the list path's tolerance for a missing
// SpaceIndexObjectId).
//
// A space's chats are not resolved here: what a space has installed is
// the client's own declaration, read through
// GET /v1/spaces/:spaceId/bundles.
func (d *deps) spaceToAPI(ctx context.Context, sp space.Space) api.SpaceInfo {
	out := spaceInfoToAPI(sp.Info())
	out.SpaceIndexObjectId = sp.SpaceIndexObjectId()
	return out
}

func spaceStatusString(s space.Status) string {
	switch s {
	case space.StatusActive:
		return api.SpaceStatusActive
	case space.StatusJoining:
		return api.SpaceStatusJoining
	case space.StatusLeaving:
		return api.SpaceStatusLeaving
	case space.StatusDeleted:
		return api.SpaceStatusDeleted
	case space.StatusRemoteDead:
		return api.SpaceStatusRemoteDead
	case space.StatusOneToOnePending:
		return api.SpaceStatusOneToOnePending
	case space.StatusOneToOneDeclined:
		return api.SpaceStatusOneToOneDeclined
	case space.StatusInvitePending:
		return api.SpaceStatusInvitePending
	case space.StatusInviteDeclined:
		return api.SpaceStatusInviteDeclined
	case space.StatusGuestRevoked:
		return api.SpaceStatusGuestRevoked
	default:
		return api.SpaceStatusUnknown
	}
}

// spaceRefusalString is the wire label of a refusal; "" for none, so
// the field is omitted.
func spaceRefusalString(r space.Refusal) string {
	switch r {
	case space.RefusalParentNotAvailable:
		return api.SpaceRefusalParentNotAvailable
	case space.RefusalParentDeleted:
		return api.SpaceRefusalParentDeleted
	case space.RefusalParentInvalid:
		return api.SpaceRefusalParentInvalid
	case space.RefusalParentPermissionDenied:
		return api.SpaceRefusalParentPermissionDenied
	case space.RefusalChildLimitReached:
		return api.SpaceRefusalChildLimitReached
	case space.RefusalSpaceLimitReached:
		return api.SpaceRefusalSpaceLimitReached
	case space.RefusalHasChildren:
		return api.SpaceRefusalHasChildren
	default:
		return ""
	}
}

func spacePermissionString(p space.Permission) string {
	switch p {
	case space.PermissionReader:
		return api.SpacePermissionReader
	case space.PermissionGuest:
		return api.SpacePermissionGuest
	case space.PermissionWriter:
		return api.SpacePermissionWriter
	case space.PermissionAdmin:
		return api.SpacePermissionAdmin
	case space.PermissionOwner:
		return api.SpacePermissionOwner
	default:
		return api.SpacePermissionNone
	}
}
