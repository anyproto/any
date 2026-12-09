package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/anyproto/any-sync-sdk/space"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/bin"
)

func TestServer_NestedCollections(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)
	sp := createSpaceInfo(t, e, "NestedCollections")

	grand := mustCreateCollection(t, e, sp.Id, `{"name":"Grand","xKey":"grand"}`)
	parent := mustCreateCollection(t, e, sp.Id, fmt.Sprintf(`{"name":"Parent","xKey":"parent","parentId":%q}`, grand))
	child := mustCreateCollection(t, e, sp.Id, fmt.Sprintf(`{"name":"Child","xKey":"child","parentId":%q}`, parent))
	altParent := mustCreateCollection(t, e, sp.Id, `{"name":"AltParent","xKey":"alt_parent"}`)

	// GET /collections/:id and GET /collections report parentId.
	rec := doJSON(t, e, http.MethodGet, "/v1/spaces/"+sp.Id+"/collections/"+child, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get child collection: %d %s", rec.Code, rec.Body.String())
	}
	var childInfo api.CollectionInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &childInfo); err != nil {
		t.Fatalf("decode child info: %v", err)
	}
	if childInfo.ParentId != parent {
		t.Fatalf("child.ParentId = %q, want %q", childInfo.ParentId, parent)
	}

	rec = doJSON(t, e, http.MethodGet, "/v1/spaces/"+sp.Id+"/collections", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list collections: %d %s", rec.Code, rec.Body.String())
	}
	var listResp api.CollectionsListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode collections list: %v", err)
	}
	foundChild := false
	for _, col := range listResp.Collections {
		if col.Id == child {
			foundChild = true
			if col.ParentId != parent {
				t.Errorf("listed child.ParentId = %q, want %q", col.ParentId, parent)
			}
		}
	}
	if !foundChild {
		t.Fatal("child collection missing from list")
	}

	// Add properties on parent and grand; filing an object under child admits both.
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/collections/"+parent+"/properties",
		`{"xKey":"color","name":"Color","kind":"string"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("add parent property: %d %s", rec.Code, rec.Body.String())
	}
	var parentProp api.AddPropertyResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &parentProp)

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/collections/"+grand+"/properties",
		`{"xKey":"tier","name":"Tier","kind":"string"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("add grand property: %d %s", rec.Code, rec.Body.String())
	}
	var grandProp api.AddPropertyResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &grandProp)

	obj := mustCreateObject(t, e, sp.Id, fmt.Sprintf(
		`{"type":"page","collections":[%q],"initialProperties":{%q:{%q:"blue"},%q:{%q:"gold"}}}`,
		child, parent, parentProp.PropId, grand, grandProp.PropId,
	))

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/properties/"+obj+"/set/"+parent,
		fmt.Sprintf(`{"patch":{%q:"green"}}`, parentProp.PropId))
	if rec.Code != http.StatusOK {
		t.Fatalf("set ancestor collection property: %d %s", rec.Code, rec.Body.String())
	}

	// Query by grand returns obj, and properties GET shows directCollections=[child], collections=[child, parent, grand].
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/objects/query",
		fmt.Sprintf(`{"filter":{"any.collections":%q}}`, grand))
	if rec.Code != http.StatusOK {
		t.Fatalf("query by ancestor collection: %d %s", rec.Code, rec.Body.String())
	}
	var qResp api.QueryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &qResp); err != nil {
		t.Fatalf("decode query: %v", err)
	}
	if len(qResp.Records) != 1 {
		t.Fatalf("query records = %d, want 1", len(qResp.Records))
	}

	cols := objectCollections(t, e, sp.Id, obj)
	if !slices.Equal(cols, []string{child, parent, grand}) {
		t.Fatalf("any.collections = %v, want [%s %s %s]", cols, child, parent, grand)
	}
	rawRow := propertiesRecord(t, e, sp.Id, obj)
	anyMap, _ := rawRow["any"].(map[string]any)
	directAny, _ := anyMap["directCollections"].([]any)
	if len(directAny) != 1 || directAny[0] != child {
		t.Fatalf("any.directCollections = %v, want [%s]", directAny, child)
	}

	// Reparenting child to altParent updates transitive membership; clearing parentId shrinks to [child].
	rec = doJSON(t, e, http.MethodPatch, "/v1/spaces/"+sp.Id+"/collections/"+child,
		fmt.Sprintf(`{"parentId":%q}`, altParent))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("reparent child: %d %s", rec.Code, rec.Body.String())
	}
	if cols = objectCollections(t, e, sp.Id, obj); !slices.Equal(cols, []string{child, altParent}) {
		t.Fatalf("after reparent any.collections = %v, want [%s %s]", cols, child, altParent)
	}

	rec = doJSON(t, e, http.MethodPatch, "/v1/spaces/"+sp.Id+"/collections/"+child, `{"parentId":""}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("clear child parentId: %d %s", rec.Code, rec.Body.String())
	}
	if cols = objectCollections(t, e, sp.Id, obj); !slices.Equal(cols, []string{child}) {
		t.Fatalf("after clear any.collections = %v, want [%s]", cols, child)
	}

	// Restore child -> parent -> grand and check cycle, invalid parent, and bin attach/detach.
	rec = doJSON(t, e, http.MethodPatch, "/v1/spaces/"+sp.Id+"/collections/"+child,
		fmt.Sprintf(`{"parentId":%q}`, parent))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("restore child parentId: %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, e, http.MethodPatch, "/v1/spaces/"+sp.Id+"/collections/"+grand,
		fmt.Sprintf(`{"parentId":%q}`, child))
	assertStatusCode(t, rec, http.StatusConflict, "collection.cycle")

	rec = doJSON(t, e, http.MethodPatch, "/v1/spaces/"+sp.Id+"/collections/"+child,
		fmt.Sprintf(`{"parentId":%q}`, child))
	assertStatusCode(t, rec, http.StatusConflict, "collection.cycle")

	typeRec := doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/types", `{"name":"Chore","xKey":"chore"}`)
	if typeRec.Code != http.StatusCreated {
		t.Fatalf("create type: %d %s", typeRec.Code, typeRec.Body.String())
	}
	var taskType api.TypesCreateResponse
	_ = json.Unmarshal(typeRec.Body.Bytes(), &taskType)

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/collections",
		fmt.Sprintf(`{"name":"Bad","xKey":"bad_type","parentId":%q}`, taskType.TypeId))
	assertStatusCode(t, rec, http.StatusBadRequest, "collection.not_a_collection")

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/collections",
		`{"name":"Bad","xKey":"bad_missing","parentId":"no_such_collection"}`)
	assertStatusCode(t, rec, http.StatusNotFound, "collection.not_found")

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/collections",
		`{"name":"Bad","xKey":"bad_meta","parentId":"collection"}`)
	assertStatusCode(t, rec, http.StatusBadRequest, "membership.meta_type")

	// Built-in registered collections (bin, template, miniapp) are refused as parentId across all write routes.
	for _, builtInParent := range []string{bin.Id, "template", "miniapp"} {
		rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/collections",
			fmt.Sprintf(`{"name":"Bad","xKey":"bad_%s","parentId":%q}`, builtInParent, builtInParent))
		assertStatusCode(t, rec, http.StatusBadRequest, "collection.registered")

		rec = doJSON(t, e, http.MethodPatch, "/v1/spaces/"+sp.Id+"/collections/"+child,
			fmt.Sprintf(`{"parentId":%q}`, builtInParent))
		assertStatusCode(t, rec, http.StatusBadRequest, "collection.registered")

		rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/properties/"+child+"/set/collection",
			fmt.Sprintf(`{"patch":{"parentId":%q}}`, builtInParent))
		assertStatusCode(t, rec, http.StatusBadRequest, "collection.registered")

		rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/modify",
			fmt.Sprintf(`{"objectId":%q,"dataset":"objects","records":[{"id":%q,"ops":[{"type":"$set","path":"collection.parentId","value":%q}]}]}`,
				child, child, builtInParent))
		assertStatusCode(t, rec, http.StatusBadRequest, "collection.registered")
	}

	// Generic property/modify routes enforce cycle, type, meta, and missing parent validation on collection.parentId too.
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/properties/"+grand+"/set/collection",
		fmt.Sprintf(`{"patch":{"parentId":%q}}`, child))
	assertStatusCode(t, rec, http.StatusConflict, "collection.cycle")

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/modify",
		fmt.Sprintf(`{"objectId":%q,"dataset":"objects","records":[{"id":%q,"ops":[{"type":"$set","path":"collection.parentId","value":%q}]}]}`,
			grand, grand, child))
	assertStatusCode(t, rec, http.StatusConflict, "collection.cycle")

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/properties/"+child+"/set/collection",
		fmt.Sprintf(`{"patch":{"parentId":%q}}`, taskType.TypeId))
	assertStatusCode(t, rec, http.StatusBadRequest, "collection.not_a_collection")

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/properties/"+child+"/set/collection",
		`{"patch":{"parentId":"collection"}}`)
	assertStatusCode(t, rec, http.StatusBadRequest, "membership.meta_type")

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/properties/"+child+"/set/collection",
		`{"patch":{"parentId":"no_such_collection"}}`)
	assertStatusCode(t, rec, http.StatusNotFound, "collection.not_found")

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/collections",
		`{"name":"Bad","xKey":"bad_nil","parentId":"null"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("serialized nil parentId: %d %s, want 400", rec.Code, rec.Body.String())
	}

	// Move to bin and restore while filed under a nested collection.
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/properties/"+obj+"/collections/"+bin.Id, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("move to bin: %d %s", rec.Code, rec.Body.String())
	}
	if cols = objectCollections(t, e, sp.Id, obj); !slices.Contains(cols, bin.Id) || !slices.Contains(cols, grand) {
		t.Fatalf("in bin any.collections = %v, want both %s and %s", cols, bin.Id, grand)
	}
	rec = doJSON(t, e, http.MethodDelete, "/v1/spaces/"+sp.Id+"/properties/"+obj+"/collections/"+bin.Id, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("restore from bin: %d %s", rec.Code, rec.Body.String())
	}
	if cols = objectCollections(t, e, sp.Id, obj); slices.Contains(cols, bin.Id) || !slices.Contains(cols, grand) {
		t.Fatalf("after restore any.collections = %v, want %s gone and %s kept", cols, bin.Id, grand)
	}

	// Depth cap refuses >16 ancestors with 400 collection.depth_exceeded.
	prev := ""
	var lastRecCode int
	var refusedAt int
	for i := range 20 {
		body := fmt.Sprintf(`{"name":"D%d","xKey":"depth_%d"`, i, i)
		if prev != "" {
			body += fmt.Sprintf(`,"parentId":%q`, prev)
		}
		body += `}`
		r := doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/collections", body)
		if r.Code != http.StatusCreated {
			assertStatusCode(t, r, http.StatusBadRequest, "collection.depth_exceeded")
			lastRecCode = r.Code
			refusedAt = i
			break
		}
		var out api.CollectionsCreateResponse
		_ = json.Unmarshal(r.Body.Bytes(), &out)
		prev = out.CollectionId
	}
	if lastRecCode != http.StatusBadRequest || refusedAt != 17 {
		t.Fatalf("expected collection.depth_exceeded at >16 ancestors (i=17), got status=%d at i=%d", lastRecCode, refusedAt)
	}
}

func TestSDKOpError_NotFoundPrecedence(t *testing.T) {
	e := echo.New()
	cases := []struct {
		name     string
		err      error
		details  map[string]any
		wantCode string
	}{
		{
			name:     "object_not_found_wrapping_not_found",
			err:      fmt.Errorf("%w: CreateObjectOpts.From missing: %w", space.ErrObjectNotFound, space.ErrNotFound),
			details:  map[string]any{"spaceId": "sp1"},
			wantCode: "object.not_found",
		},
		{
			name:     "object_not_found_wrapping_not_found_with_objects_dataset",
			err:      fmt.Errorf("%w: CreateObjectOpts.From missing: %w", space.ErrObjectNotFound, space.ErrNotFound),
			details:  map[string]any{"dataset": objectsDataset},
			wantCode: "object.not_found",
		},
		{
			name:     "collection_not_found_by_type_id",
			err:      fmt.Errorf("parent: %w", space.ErrNotFound),
			details:  map[string]any{"typeId": metaCollectionId},
			wantCode: "collection.not_found",
		},
		{
			name:     "collection_not_found_by_objects_dataset",
			err:      fmt.Errorf("parent: %w", space.ErrNotFound),
			details:  map[string]any{"dataset": objectsDataset},
			wantCode: "collection.not_found",
		},
		{
			name:     "collection_not_found_by_collection_id",
			err:      fmt.Errorf("parent: %w", space.ErrNotFound),
			details:  map[string]any{"collectionId": "col1"},
			wantCode: "collection.not_found",
		},
		{
			name:     "sdk_not_found_fallback",
			err:      fmt.Errorf("definition: %w", space.ErrNotFound),
			details:  map[string]any{"typeId": "page"},
			wantCode: "sdk.not_found",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/spaces/sp1/objects", nil)
			rec := httptest.NewRecorder()
			c := e.NewContext(req, rec)
			if err := sdkOpError(c, tc.err, tc.details); err != nil {
				t.Fatalf("sdkOpError: %v", err)
			}
			assertStatusCode(t, rec, http.StatusNotFound, tc.wantCode)
		})
	}
}

func TestServer_DirectCollectionLimit(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)
	sp := createSpaceInfo(t, e, "DirectCollectionLimit")

	cols := make([]string, 65)
	for i := range cols {
		cols[i] = mustCreateCollection(t, e, sp.Id, fmt.Sprintf(`{"name":"C%02d","xKey":"col_%02d"}`, i, i))
	}
	cols64JSON, err := json.Marshal(cols[:64])
	require.NoError(t, err)
	cols65JSON, err := json.Marshal(cols)
	require.NoError(t, err)

	// Object create with 65 collections answers 400 collection.limit_exceeded.
	rec := doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/objects",
		fmt.Sprintf(`{"type":"page","collections":%s}`, cols65JSON))
	assertStatusCode(t, rec, http.StatusBadRequest, "collection.limit_exceeded")

	// Object create with 64 collections answers 201.
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/objects",
		fmt.Sprintf(`{"type":"page","collections":%s}`, cols64JSON))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var created api.ObjectsCreateResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))

	// Idempotent re-attach of an already-attached collection passes; 65th attach and raw modify fail.
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/properties/"+created.ObjectId+"/collections/"+cols[0], "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/properties/"+created.ObjectId+"/collections/"+cols[64], "")
	assertStatusCode(t, rec, http.StatusBadRequest, "collection.limit_exceeded")

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/modify", fmt.Sprintf(
		`{"objectId":%q,"dataset":"objects","records":[{"id":%q,"ops":[{"type":"$set","path":"any.directCollections","value":%s}]}]}`,
		created.ObjectId, created.ObjectId, cols65JSON))
	assertStatusCode(t, rec, http.StatusBadRequest, "collection.limit_exceeded")

	// Detach brings count back to 63, after which attaching cols[64] succeeds.
	rec = doJSON(t, e, http.MethodDelete, "/v1/spaces/"+sp.Id+"/properties/"+created.ObjectId+"/collections/"+cols[0], "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/properties/"+created.ObjectId+"/collections/"+cols[64], "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}
