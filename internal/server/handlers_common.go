package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/anyproto/any-store/v2/query"
	"github.com/anyproto/any-sync/app/logger"
	"github.com/labstack/echo/v4"
	"github.com/valyala/fastjson"
	"go.uber.org/zap"

	"github.com/anyproto/any-sync-sdk/handler"
	"github.com/anyproto/any-sync-sdk/space"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/errkind"
)

// handlerLog carries the raw errors behind sanitized 500 bodies —
// clients get code "internal" + a generic message, the log gets the
// full error.
var handlerLog = logger.NewNamed("handlers")

// readBody slurps the request body. Echo's BodyLimit middleware enforces
// the upper bound; we just need the bytes for fastjson's ParseBytes.
func readBody(c echo.Context) ([]byte, error) {
	r := c.Request().Body
	if r == nil {
		return nil, nil
	}
	defer r.Close()
	return io.ReadAll(r)
}

// bindBody decodes the JSON request body into T. On failure it writes
// the canonical 400 request.bad_json envelope itself; the caller just
// returns nil when ok is false. The message names what failed to parse
// and the expected body shape — a mute "invalid request body" leaves
// the caller (human or agent) guessing which part of the call was
// wrong.
func bindBody[T any](c echo.Context) (*T, bool) {
	return decodeBody[T](c, false, "")
}

// bindBodyStrict is bindBody with unknown top-level keys rejected
// (400 request.unknown_field naming the accepted set). Use it on
// endpoints where a misplaced key silently loses the caller's intent —
// e.g. inline `properties` on type create, which no SDK surface
// accepts. hint, when non-empty, is appended to the unknown-field
// message to point at the right home for the value.
func bindBodyStrict[T any](c echo.Context, hint string) (*T, bool) {
	return decodeBody[T](c, true, hint)
}

type decodeJSONError struct {
	details map[string]any
	code    string
	message string
}

func decodeBody[T any](c echo.Context, strict bool, hint string) (*T, bool) {
	body, err := readBody(c)
	if err != nil {
		_ = writeError(c, http.StatusBadRequest, "request.bad_json", "read body: "+err.Error(), nil)
		return nil, false
	}
	req, decErr := decodeJSONBytes[T](body, strict, hint)
	if decErr != nil {
		_ = writeError(c, http.StatusBadRequest, decErr.code, decErr.message, decErr.details)
		return nil, false
	}
	return req, true
}

func decodeJSONBytes[T any](body []byte, strict bool, hint string) (*T, *decodeJSONError) {
	req := new(T)
	if len(body) == 0 {
		return req, nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(req); err != nil {
		return nil, classifyDecodeError[T](err, hint, "")
	}
	return req, nil
}

func classifyDecodeError[T any](err error, hint, prefix string) *decodeJSONError {
	if rest, ok := strings.CutPrefix(err.Error(), `json: unknown field `); ok {
		unknown := []string{strings.Trim(rest, `"`)}
		accepted := jsonFieldNames(reflect.TypeFor[T]())
		msg, details := unknownFieldPayload(unknown, accepted, hint)
		return &decodeJSONError{code: "request.unknown_field", message: msg, details: details}
	}
	return &decodeJSONError{code: "request.bad_json", message: prefix + bindErrorMessage[T](err)}
}

// strictDecodeFailed renders a JSON decode failure with the shared
// envelope: under DisallowUnknownFields, the unknown field by name plus the
// accepted list (from acceptedType's json tags), or request.bad_json
// via msg. encoding/json exports no sentinel for the unknown-field
// rejection; the message form `json: unknown field "x"` is its
// documented shape. prefix, when non-empty, prefixes the bad-json
// message (e.g. the body field being decoded).
func strictDecodeFailed(c echo.Context, err error, acceptedType reflect.Type, hint, prefix string, msg func(error) string) error {
	if rest, ok := strings.CutPrefix(err.Error(), `json: unknown field `); ok {
		return unknownFieldRejected(c, []string{strings.Trim(rest, `"`)},
			jsonFieldNames(acceptedType), hint)
	}
	return writeError(c, http.StatusBadRequest, "request.bad_json", prefix+msg(err), nil)
}

// bindErrorMessage renders a JSON bind failure into a message that says
// what failed and what shape was expected. Never leaks Go type names —
// the expected shape is described by T's json field names.
func bindErrorMessage[T any](err error) string {
	fields := strings.Join(jsonFieldNames(reflect.TypeFor[T]()), ", ")
	var ute *json.UnmarshalTypeError
	if errors.As(err, &ute) {
		if ute.Field != "" {
			return fmt.Sprintf("field %q expects JSON %s, got %s; expected body shape: {%s}",
				ute.Field, jsonTypeName(ute.Type), ute.Value, fields)
		}
		return fmt.Sprintf("request body must be a JSON object with fields {%s}, got JSON %s", fields, ute.Value)
	}
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return fmt.Sprintf("request body is not valid JSON (byte %d); expected a JSON object with fields {%s}",
			se.Offset, fields)
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return fmt.Sprintf("request body is not valid JSON (unexpected end of input); expected a JSON object with fields {%s}", fields)
	}
	return fmt.Sprintf("invalid request body; expected a JSON object with fields {%s}", fields)
}

// jsonFieldNames lists a struct type's wire field names (json tags),
// the vocabulary bind/strict-bind errors echo back to the caller.
func jsonFieldNames(t reflect.Type) []string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	var names []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if f.Anonymous && name == "" {
			names = append(names, jsonFieldNames(f.Type)...)
			continue
		}
		if name == "" {
			name = f.Name
		}
		names = append(names, name)
	}
	return names
}

// jsonTypeName maps a Go type onto the JSON vocabulary for error
// messages ("string", "number", "array", "object", "boolean").
func jsonTypeName(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Slice, reflect.Array:
		return "array"
	default:
		return "object"
	}
}

// checkUnknownFields rejects request-body keys outside the accepted
// set. Positive-extraction handlers (fastjson) never visit unknown
// keys, so without this gate a misplaced or misspelled field reads as
// success with the caller's intent silently dropped — a `filters` typo
// turns a filtered query into the whole space. A non-object body is
// rejected on the same grounds: no field of it would ever be read.
// hint, when non-empty, is appended to the unknown-field message to
// name the right home for the value. Returns (errResp, done=true) on
// rejection, mirroring the resolve* convention.
func checkUnknownFields(c echo.Context, root *fastjson.Value, hint string, accepted ...string) (error, bool) {
	if root == nil {
		return nil, false
	}
	obj, err := root.Object()
	if err != nil {
		return writeError(c, http.StatusBadRequest, "request.schema",
			"request body must be a JSON object; accepted fields: "+strings.Join(accepted, ", "),
			nil), true
	}
	var unknown []string
	obj.Visit(func(key []byte, _ *fastjson.Value) {
		if !slices.Contains(accepted, string(key)) {
			unknown = append(unknown, string(key))
		}
	})
	if len(unknown) == 0 {
		return nil, false
	}
	return unknownFieldRejected(c, unknown, accepted, hint), true
}

func unknownFieldPayload(unknown, accepted []string, hint string) (msg string, details map[string]any) {
	noun := "field"
	if len(unknown) > 1 {
		noun = "fields"
	}
	msg = fmt.Sprintf(`unknown %s "%s"; accepted fields: %s`, noun,
		strings.Join(unknown, `", "`), strings.Join(accepted, ", "))
	if hint != "" {
		msg += "; " + hint
	}
	return msg, map[string]any{"fields": unknown, "accepted": accepted}
}

// unknownFieldRejected writes the 400 request.unknown_field envelope
// shared by checkUnknownFields (fastjson handlers) and bindBodyStrict
// (encoding/json handlers): every rejected key named, the accepted
// vocabulary enumerated, and the callsite hint pointing at where the
// value belongs.
func unknownFieldRejected(c echo.Context, unknown, accepted []string, hint string) error {
	msg, details := unknownFieldPayload(unknown, accepted, hint)
	return writeError(c, http.StatusBadRequest, "request.unknown_field", msg, details)
}

// resolveSpace fetches the Space for the :spaceId path param. On error
// returns a written response — the caller propagates it directly.
func (d *deps) resolveSpace(c echo.Context) (space.Space, error, bool) {
	id := c.Param("spaceId")
	if id == "" {
		return nil, writeError(c, http.StatusBadRequest, "request.missing_field", "spaceId required", nil), true
	}
	sp, err := d.sdk.Spaces().Get(c.Request().Context(), id)
	if err != nil {
		return nil, spaceError(c, err, id), true
	}
	return sp, nil, false
}

// objectsDataset is the per-space objects collection — the one dataset
// every object has a row in, holding `any.*` and every type namespace.
const objectsDataset = "objects"

// resolveSpaceObject is resolveSpace plus the :objectId param, which may
// be a short id: the returned id is always the full one.
func (d *deps) resolveSpaceObject(c echo.Context) (space.Space, string, error, bool) {
	objectId := c.Param("objectId")
	if objectId == "" {
		return nil, "", writeError(c, http.StatusBadRequest, "request.missing_field", "objectId required", nil), true
	}
	if isSerializedNil(objectId) {
		return nil, "", serializedNilIdError(c, "objectId", objectId), true
	}
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return nil, "", errResp, true
	}
	fullId, err := resolveObjectId(c.Request().Context(), sp, objectId)
	if err != nil {
		return nil, "", objectIdRefused(c, sp, objectId, err), true
	}
	return sp, fullId, nil, false
}

// resolveSpaceObjectMsg is resolveSpaceObject plus the :msgId param
// check (the chat message routes).
func (d *deps) resolveSpaceObjectMsg(c echo.Context) (space.Space, string, string, error, bool) {
	objectId, msgId := c.Param("objectId"), c.Param("msgId")
	if objectId == "" || msgId == "" {
		return nil, "", "", writeError(c, http.StatusBadRequest, "request.missing_field", "objectId and msgId required", nil), true
	}
	sp, objectId, errResp, done := d.resolveSpaceObject(c)
	if done {
		return nil, "", "", errResp, true
	}
	return sp, objectId, msgId, nil, false
}

// isSerializedNil reports whether id is a stringified nil from a client
// runtime — Python's None, JSON/JS null and undefined, Go's <nil> —
// interpolated into a path or body by a caller whose id variable was
// unset. Such a value is never a real id, and letting it through reads
// as "object not found", sending the caller to investigate deletion
// instead of the unset variable.
func isSerializedNil(id string) bool {
	switch strings.ToLower(id) {
	case "none", "null", "nil", "undefined", "<nil>", "[object object]":
		return true
	}
	return false
}

// serializedNilIdError answers a serialized-nil id with a 400 that
// names the actual fault — the caller's variable, not the store.
func serializedNilIdError(c echo.Context, field, got string) error {
	return writeError(c, http.StatusBadRequest, "object.id_required",
		serializedNilIdMessage(field, got), map[string]any{"field": field, "got": got})
}

func serializedNilIdMessage(field, got string) string {
	return fmt.Sprintf("%s is %q — a serialized nil, not an id; the caller's %s variable was unset."+
		" Pass the id returned by create or query.", field, got, field)
}

// modifyResultToAPI normalises space.ModifyResult onto the wire shape.
// Always returns a non-nil RecordIds slice so the JSON output keeps
// the [] zero-value rather than null. Rejections is omitted (omitempty)
// when nothing was dropped — present and non-empty signals partial
// success.
func modifyResultToAPI(r space.ModifyResult) api.ModifyResult {
	ids := r.RecordIds
	if ids == nil {
		ids = []string{}
	}
	out := api.ModifyResult{
		VersionId: string(r.VersionId),
		ChangeId:  r.ChangeId,
		RecordIds: ids,
	}
	if len(r.Rejections) > 0 {
		out.Rejections = make([]api.OpRejection, 0, len(r.Rejections))
		for _, rej := range r.Rejections {
			out.Rejections = append(out.Rejections, api.OpRejection{
				RecordIndex: rej.RecordIndex,
				RecordId:    rej.RecordId,
				OpIndex:     rej.OpIndex,
				Reason:      rej.Reason,
			})
		}
	}
	return out
}

const (
	readOnlyMessage     = "space is read-only for this account (guest access, reader role, or no longer a member)"
	planRequiredMessage = "a sync plan is required to write to the network"
	noReadKeyMessage    = "the object needs a read key this device does not hold; it becomes readable once the key syncs"
)

func planRequiredError(c echo.Context, details map[string]any) error {
	return writeError(c, http.StatusConflict, api.ErrAccountPlanRequired, planRequiredMessage, details)
}

// writeRefused reports a synced write this account may not make: the
// SDK's gate refuses guests and readers, and any-sync's ACL check
// refuses a member removed from the space.
func writeRefused(err error) bool {
	return errors.Is(err, space.ErrReadOnlySpace) || errors.Is(err, space.ErrInsufficientPermissions)
}

// sdkOpError maps SDK-side errors from object/type/property surfaces to
// the canonical envelope. Conservative mirror of spaceError until
// the SDK exports comparable sentinels.
func sdkOpError(c echo.Context, err error, details map[string]any) error {
	if networkUnreachable(c, err) {
		return writeNetworkUnreachable(c, err, details)
	}
	if requestCancelled(c, err) {
		return writeError(c, http.StatusServiceUnavailable, "server.unavailable", "request cancelled", nil)
	}
	if writeRefused(err) {
		return writeError(c, http.StatusForbidden, "space.read_only", readOnlyMessage, details)
	}
	if resp, done := unsupportedError(c, err, details); done {
		return resp
	}
	if resp, done := childSpaceError(c, err, details); done {
		return resp
	}
	// The coordinator refuses for the space owner's plan: shared spaces
	// on make-shareable, readers or writers on an ACL record. A derived
	// space never gets here: derivedUnshareable answers for it.
	if errors.Is(err, space.ErrCoordinatorLimitReached) {
		return writeError(c, http.StatusConflict, "acl.limit_reached",
			"the space owner's plan is at its limit of shared spaces, or of this space's readers or writers", details)
	}
	if errors.Is(err, space.ErrTypeRequired) {
		return writeError(c, http.StatusBadRequest, "membership.type_required",
			"an object needs a type: any.type cannot be cleared", details)
	}
	if errors.Is(err, space.ErrWrongSlot) {
		// A known collection id written as the type, or a known type id
		// filed as a collection — the SDK's pre-flight refused it.
		return writeError(c, http.StatusBadRequest, "membership.wrong_slot",
			"a type goes in any.type, a collection in any.directCollections", details)
	}
	if errors.Is(err, space.ErrMetaType) {
		return writeError(c, http.StatusBadRequest, "membership.meta_type",
			"any, type, collection and spaceIndex are not an object's type", details)
	}
	if errors.Is(err, space.ErrCollectionCycle) {
		return writeError(c, http.StatusConflict, "collection.cycle",
			"collection parent creates a cycle", details)
	}
	if errors.Is(err, space.ErrCollectionDepth) {
		return writeError(c, http.StatusBadRequest, "collection.depth_exceeded",
			"collection parent exceeds max ancestor depth", details)
	}
	if errors.Is(err, space.ErrTooManyCollections) {
		return writeError(c, http.StatusBadRequest, "collection.limit_exceeded",
			"object exceeds max direct collections", details)
	}
	if errors.Is(err, space.ErrTypeRegistered) {
		return writeError(c, http.StatusBadRequest, "collection.registered",
			"built-in and registered collections cannot be modified or used as a parent collection", details)
	}
	if errors.Is(err, space.ErrNotACollection) {
		return writeError(c, http.StatusBadRequest, "collection.not_a_collection",
			"the id names a type — use the …/types routes", details)
	}
	if errors.Is(err, space.ErrRecordDeleted) {
		// A write addressed a tombstoned record: the id is burned for
		// good (docs/24-data-views.md), so the rejection is permanent.
		return writeError(c, http.StatusGone, "record.deleted",
			"the record was deleted; its id cannot be reused", details)
	}
	if errors.Is(err, space.ErrDatasetUndeletable) {
		// The dataset declares deleteBy none: the SDK refused before a
		// change existed, so the record stays live.
		return writeError(c, http.StatusConflict, "dataset.undeletable",
			"the dataset refuses record deletes (deleteBy none); nothing was written", details)
	}
	if errors.Is(err, space.ErrObjectDeleted) {
		return writeError(c, http.StatusGone, codeObjectDeleted, "object is deleted", details)
	}
	if errors.Is(err, space.ErrNoReadKey) {
		return writeError(c, http.StatusConflict, codeObjectNoReadKey, noReadKeyMessage, details)
	}
	// Read-state marks racing a space delete/removal (the space is
	// unknown, deleted, or pending at mark time) — a caller-visible
	// state, not a server fault.
	if errors.Is(err, space.ErrSpaceNotTracked) {
		return writeError(c, http.StatusNotFound, "space.not_found",
			"space is not tracked on this device (unknown, deleted, or join pending)", details)
	}
	// Deleted or unknown tree on a per-object op: the caller named an
	// object this space doesn't have (e.g. a stale search hit) — 404,
	// not a server fault.
	if errors.Is(err, space.ErrObjectNotFound) {
		return writeError(c, http.StatusNotFound, "object.not_found",
			"object not found in this space (unknown or deleted)", details)
	}
	// The account's data was written by a newer release: the SDK is
	// read-only until this server is upgraded (GET /v1/health reports
	// the versions).
	if errors.Is(err, space.ErrCRDTVersionNewer) {
		return crdtVersionNewerError(c, err, details)
	}
	// A write to a storage collection the object's type does not declare:
	// no write sets a type, the caller sets a declaring type first.
	if errors.Is(err, space.ErrDatasetNotDeclared) {
		return writeError(c, http.StatusBadRequest, "dataset.not_declared",
			"no part of the object's type declares this collection — set a declaring type "+
				"(POST /v1/spaces/{spaceId}/properties/{objectId}/type/{typeId}) or declare the dataset on its type",
			details)
	}
	// A read across objects of a dataset that keeps its records per
	// object, or that the space does not hold.
	if errors.Is(err, space.ErrDatasetNotShared) {
		return writeError(c, http.StatusBadRequest, "dataset.not_shared",
			"the dataset is not a shared dataset of this space — read it per object (POST /v1/spaces/{spaceId}/query)",
			details)
	}
	// A write named a record of another object: on a shared dataset a
	// record id is `<objectId>/<recordId>`.
	if errors.Is(err, space.ErrRecordIdOfAnotherObject) {
		return writeError(c, http.StatusBadRequest, "record.wrong_object",
			"the record id belongs to another object — pass the plain record id, or `<objectId>/<recordId>` of the request's own object",
			details)
	}
	if errors.Is(err, handler.ErrValidation) {
		return sdkValidationError(c, err, details)
	}
	// A read or a write named a dataset the space does not have.
	if errors.Is(err, space.ErrDatasetUnknown) {
		name, _ := details["dataset"].(string)
		return writeError(c, http.StatusBadRequest, "dataset.unknown",
			fmt.Sprintf("this space has no dataset %q — check the name (GET /v1/spaces/{spaceId}/datasets "+
				"lists the space's datasets) or declare it under a part of a type "+
				"(POST /v1/spaces/{spaceId}/types/{typeId}/parts)", name),
			details)
	}
	if resp, done := unknownDatasetError(c, err, details); done {
		return resp
	}
	if errors.Is(err, space.ErrNotFound) {
		if details["collectionId"] != nil || details["typeId"] == metaCollectionId || details["dataset"] == objectsDataset {
			return writeError(c, http.StatusNotFound, "collection.not_found", "collection not found", details)
		}
		return writeError(c, http.StatusNotFound, "sdk.not_found", "definition not found", details)
	}
	// Filters are parsed at the request boundary (checkFilter), but a
	// ParseError can still ride an SDK op for filters assembled past it
	// — keep the mapping here as the fallback.
	var pe *query.ParseError
	if errors.As(err, &pe) {
		return filterParseError(c, pe, details)
	}
	handlerLog.Error("unclassified sdk error", zap.Error(err), errkind.Field(err))
	return writeError(c, http.StatusInternalServerError, "internal", "internal error", details)
}

// filterOperators enumerates the filter grammar, derived from the
// grammar owner (query.Operators(), any-store#152) so the message
// cannot drift when any-store adds operators.
var filterOperators = strings.Join(query.Operators(), ", ")

// filterParseError answers a structured filter-parse rejection
// (query.ParseError, any-store#152) with a typed 400. A filter is
// caller-supplied, so a grammar violation is a client fault and must
// not surface as 500 internal — a 500 reads as "the server broke", so
// callers retry or report a server fault instead of fixing the filter.
//
// An operator-vocabulary miss keeps the documented
// filter.unknown_operator code, naming the offending token, the full
// grammar, and the array rule — the common way to arrive there is
// reaching for a $contains that does not exist: a scalar already
// compares against array elements, so {"tags": "x"} *is* contains
// (any-store Comp.Ok; docs/09-query.md § Arrays). Every other grammar
// violation is filter.invalid, located by the parser's path.
func filterParseError(c echo.Context, pe *query.ParseError, details map[string]any) error {
	if details == nil {
		details = map[string]any{}
	}
	if pe.Path != "" {
		details["path"] = pe.Path
	}
	if pe.Op != "" {
		details["operator"] = pe.Op
	}
	if errors.Is(pe, query.ErrUnknownOperator) {
		msg := "unsupported filter operator " + pe.Op
		if pe.Path != "" {
			msg += " (at " + pe.Path + ")"
		}
		msg += "; supported: " + filterOperators +
			"; note a scalar compares against array elements, so {\"field\": \"value\"}" +
			" already matches any record whose array field contains that value"
		return writeError(c, http.StatusBadRequest, "filter.unknown_operator", msg, details)
	}
	msg := "invalid filter"
	if pe.Path != "" {
		msg += " at " + pe.Path
	}
	return writeError(c, http.StatusBadRequest, "filter.invalid", msg+": "+pe.Reason, details)
}

func crdtVersionNewerError(c echo.Context, err error, details map[string]any) error {
	var newer *space.CRDTVersionNewerError
	if errors.As(err, &newer) && newer.SpaceId != "" {
		return writeError(c, http.StatusConflict, "sdk.crdt_version_newer",
			"this space's data was written by a newer version — this space is read-only until this server is upgraded",
			crdtVersionDetails(err, details))
	}
	return writeError(c, http.StatusConflict, "sdk.crdt_version_newer",
		"the account's data was written by a newer version — this server is read-only until it is upgraded",
		crdtVersionDetails(err, details))
}

// crdtVersionDetails adds the stored/supported CRDT versions (and space scope when applicable)
// carried by a space.CRDTVersionNewerError to an error's details.
func crdtVersionDetails(err error, details map[string]any) map[string]any {
	var newer *space.CRDTVersionNewerError
	if !errors.As(err, &newer) {
		return details
	}
	out := make(map[string]any, len(details)+4)
	maps.Copy(out, details)
	if newer.SpaceId != "" {
		out["spaceId"] = newer.SpaceId
		out["scope"] = "space"
		if newer.Stored > 0 {
			out["stored"] = newer.Stored
		}
	} else {
		out["stored"] = newer.Stored
	}
	out["supported"] = newer.Supported
	return out
}

// unknownDatasetError maps the remaining record-write refusals to
// dataset.unknown, never a server fault: a dataset the object's
// controller has no handler for, an upsert that names no records
// dataset (a mistyped name or a module's collection) and the
// SDK-internal guard. STOPGAP: the last two are matched on message
// text ("unknown dataset", "SDK-internal") until the SDK exports
// sentinels for them.
func unknownDatasetError(c echo.Context, err error, details map[string]any) (error, bool) {
	msg := err.Error()
	if !errors.Is(err, handler.ErrUnknownDataset) &&
		!strings.Contains(msg, "unknown dataset") &&
		!strings.Contains(msg, "SDK-internal") {
		return nil, false
	}
	name, _ := details["dataset"].(string)
	return writeError(c, http.StatusBadRequest, "dataset.unknown",
		fmt.Sprintf("dataset %q is not a records dataset this space declares; declare it under a part of "+
			"the object's type (POST /v1/spaces/{spaceId}/types/{typeId}/parts) or check the name "+
			"(GET /v1/spaces/{spaceId}/datasets lists what the space has)", name),
		details), true
}

// sdkValidationError maps the SDK's write-time property schema rejection
// (handler.ErrValidation) onto a 400. A rejected write is a caller error,
// not a server fault, so it must not surface as 500. The SDK's message is
// agent-readable and carries only caller-supplied type/property ids and
// JSON kind names — no internal Go types or filesystem paths — so it is
// safe to surface verbatim; only type.reserved_carrier carries the
// server's own wording.
//
// The specific code comes from the SDK's structural classifier
// (handler.ClassifyValidation), yielding the documented codes in
// docs/06-errors.md. The status is always 400; an unclassifiable or
// unmapped reason falls back to the generic dataset.validation.
func sdkValidationError(c echo.Context, err error, details map[string]any) error {
	code := "dataset.validation"
	if reason, ok := handler.ClassifyValidation(err); ok {
		switch reason {
		case handler.ReasonKindMismatch:
			code = "property.kind_mismatch"
		case handler.ReasonUnknownProperty:
			code = "property.not_found"
		case handler.ReasonTypeNotImplemented:
			// A value under an owner the object does not have: no write
			// sets a type or files a collection. The SDK's message names
			// the owner and the object's members.
			code = "dataset.not_declared"
		case handler.ReasonReservedCarrier:
			// The server's own wording: the SDK's names the write path.
			return writeError(c, http.StatusBadRequest, "type.reserved_carrier", reservedCarrierMessage, details)
		case handler.ReasonTooManyCollections:
			return writeError(c, http.StatusBadRequest, "collection.limit_exceeded",
				"object exceeds max direct collections", details)
		}
	}
	return writeError(c, http.StatusBadRequest, code, err.Error(), details)
}

// requestCancelled reports a dead request or a context error in err. A
// dead request whose dial was cut reads as "unable to connect" alone.
func requestCancelled(c echo.Context, err error) bool {
	return c.Request().Context().Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// networkUnreachable reports a call the network could not take while the
// request is alive. Checked before the context case: a timeout in the
// cause matches context.DeadlineExceeded too.
func networkUnreachable(c echo.Context, err error) bool {
	return errors.Is(err, space.ErrOffline) && c.Request().Context().Err() == nil
}

// writeNetworkUnreachable answers 503 network.unreachable. The message is
// fixed: the cause names hosts and addresses.
func writeNetworkUnreachable(c echo.Context, err error, details map[string]any) error {
	handlerLog.Warn("network unreachable", zap.Error(err), errkind.Field(err))
	return writeError(c, http.StatusServiceUnavailable, "network.unreachable",
		"the network could not be reached or did not complete the call; a call cut mid-way may have landed, so read the state before retrying", details)
}
