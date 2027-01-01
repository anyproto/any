package server

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/labstack/echo/v4"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/editor"
)

// Block endpoints — writes only. Reads go through the per-object
// query primitive with dataset=editor_blocks.
//
//	POST   /v1/spaces/:spaceId/objects/:objectId/editor/blocks
//	PATCH  /v1/spaces/:spaceId/objects/:objectId/editor/blocks/:blockId
//	DELETE /v1/spaces/:spaceId/objects/:objectId/editor/blocks/:blockId
//
// Snapshot:
//
//	POST /v1/spaces/:spaceId/query
//	{ "objectId": "<oid>", "dataset": "editor_blocks",
//	  "sort": ["nav.pos", "id"] }
//
// Liveness:
//
//	POST /v1/spaces/:spaceId/query/subscribe
//	{ "objectId": "<oid>", "dataset": "editor_blocks",
//	  "sort": ["nav.pos", "id"] }

// blocksCreate handles POST .../editor/blocks.
//
//	@Summary	Create a block
//	@Tags		editor
//	@Accept		json
//	@Produce	json
//	@Param		spaceId		path		string					true	"Space ID"
//	@Param		objectId	path		string					true	"Object ID"
//	@Param		collection	path		string					true	"Editor collection (editor_blocks or <typeId>_<key>)"
//	@Param		body		body		api.BlockCreateRequest	true	"Block params (type required)"
//	@Success	201			{object}	api.ModifyResult
//	@Failure	400			{object}	api.ErrorEnvelope
//	@Failure	500			{object}	api.ErrorEnvelope
//	@Router		/spaces/{spaceId}/objects/{objectId}/editor/{collection}/blocks [post]
func (d *deps) blocksCreate(c echo.Context) error {
	sp, objectId, errResp, done := d.resolveSpaceObject(c)
	if done {
		return errResp
	}
	collection, errResp, done := d.editorCollection(c, sp)
	if done {
		return errResp
	}

	req, ok := bindBodyStrict[api.BlockCreateRequest](c, "")
	if !ok {
		return nil
	}
	if req.Type == "" {
		return writeError(c, http.StatusBadRequest, api.ErrBlockTypeMissing, "type required", nil)
	}

	in := editor.CreateInput{
		Type:  req.Type,
		Style: req.Style,
		Text:  req.Text,
	}
	if req.Nav != nil {
		in.ParentId = req.Nav.ParentId
		in.Pos = req.Nav.Pos
	}

	res, err := editor.Create(c.Request().Context(), sp, objectId, collection, in)
	if err != nil {
		return blockOpError(c, err, sp.Id(), objectId)
	}
	return c.JSON(http.StatusCreated, modifyResultToAPI(res))
}

// blocksPatch handles PATCH .../editor/blocks/:blockId.
//
//	@Summary	Patch a block (atomic set/unset)
//	@Tags		editor
//	@Accept		json
//	@Produce	json
//	@Param		spaceId		path		string					true	"Space ID"
//	@Param		objectId	path		string					true	"Object ID"
//	@Param		collection	path		string					true	"Editor collection (editor_blocks or <typeId>_<key>)"
//	@Param		blockId		path		string					true	"Block ID"
//	@Param		body		body		api.BlockPatchRequest	true	"Set/unset ops"
//	@Success	200			{object}	api.ModifyResult
//	@Failure	400			{object}	api.ErrorEnvelope
//	@Failure	404			{object}	api.ErrorEnvelope
//	@Failure	500			{object}	api.ErrorEnvelope
//	@Router		/spaces/{spaceId}/objects/{objectId}/editor/{collection}/blocks/{blockId} [patch]
func (d *deps) blocksPatch(c echo.Context) error {
	sp, objectId, errResp, done := d.resolveSpaceObject(c)
	if done {
		return errResp
	}
	collection, errResp, done := d.editorCollection(c, sp)
	if done {
		return errResp
	}
	blockId, errResp, done := blockIdParam(c)
	if done {
		return errResp
	}

	req, ok := bindBodyStrict[api.BlockPatchRequest](c, "")
	if !ok {
		return nil
	}

	res, err := editor.Patch(c.Request().Context(), sp, objectId, collection, blockId, editor.PatchInput{
		Set:   req.Set,
		Unset: req.Unset,
	})
	if err != nil {
		return blockOpError(c, err, sp.Id(), objectId)
	}
	return c.JSON(http.StatusOK, modifyResultToAPI(res))
}

// blocksDelete handles DELETE .../editor/blocks/:blockId.
//
//	@Summary	Delete a block
//	@Tags		editor
//	@Param		spaceId		path	string	true	"Space ID"
//	@Param		objectId	path	string	true	"Object ID"
//	@Param		blockId		path	string	true	"Block ID"
//	@Success	200	{object}	api.ModifyResult
//	@Failure	400	{object}	api.ErrorEnvelope
//	@Failure	404	{object}	api.ErrorEnvelope
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Router		/spaces/{spaceId}/objects/{objectId}/editor/{collection}/blocks/{blockId} [delete]
func (d *deps) blocksDelete(c echo.Context) error {
	sp, objectId, errResp, done := d.resolveSpaceObject(c)
	if done {
		return errResp
	}
	collection, errResp, done := d.editorCollection(c, sp)
	if done {
		return errResp
	}
	blockId, errResp, done := blockIdParam(c)
	if done {
		return errResp
	}
	res, err := editor.Delete(c.Request().Context(), sp, objectId, collection, blockId)
	if err != nil {
		return blockOpError(c, err, sp.Id(), objectId)
	}
	return c.JSON(http.StatusOK, modifyResultToAPI(res))
}

// blockIdParam reads the :blockId path segment. The segment is still
// percent-encoded only when the URL carries a RawPath; decoding it
// otherwise would decode twice.
func blockIdParam(c echo.Context) (blockId string, errResp error, done bool) {
	blockId = c.Param("blockId")
	if c.Request().URL.RawPath != "" {
		unescaped, err := url.PathUnescape(blockId)
		if err != nil {
			return "", writeError(c, http.StatusBadRequest, "request.invalid_field",
				"blockId must be percent-encoded", nil), true
		}
		blockId = unescaped
	}
	if blockId == "" {
		return "", writeError(c, http.StatusBadRequest, "request.missing_field", "blockId required", nil), true
	}
	return blockId, nil, false
}

// blockOpError maps blocks-package errors to the canonical envelope.
// Conservative: known sentinels get specific 4xx codes; everything
// else falls through to the shared sdkOpError (5xx internal).
func blockOpError(c echo.Context, err error, spaceId, objectId string) error {
	switch {
	case errors.Is(err, editor.ErrNotFound):
		return writeError(c, http.StatusNotFound, api.ErrBlockNotFound,
			"block not found",
			map[string]any{"spaceId": spaceId, "objectId": objectId})
	}
	return sdkOpError(c, err, map[string]any{"spaceId": spaceId, "objectId": objectId})
}
