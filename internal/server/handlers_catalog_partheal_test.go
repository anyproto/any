package server

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
)

const testCatalogPartsV1 = `
usecases:
  - id: seam-doc
    name: Doc
    bundles:
      - id: system:seam-doc/v1
        name: Doc
        type: { xKey: seam_doc }
        parts:
          - key: body
            ui: { type: document }
            datasets: [ { module: editor } ]
  - id: seam-talk
    name: Talk
    bundles:
      - id: system:seam-talk/v1
        name: Talk
        type: { xKey: seam_talk }
        parts:
          - key: body
            ui: { type: document }
            datasets: [ { module: editor } ]
`

const testCatalogPartsV2 = `
usecases:
  - id: seam-doc
    name: Doc
    bundles:
      - id: system:seam-doc/v1
        name: Doc
        type: { xKey: seam_doc }
        parts:
          - key: body
            ui: { type: document }
            datasets: [ { module: editor } ]
          - key: discussion
            name: Discussion
            ui: { type: chat }
            datasets: [ { module: chat } ]
  - id: seam-talk
    name: Talk
    bundles:
      - id: system:seam-talk/v1
        name: Talk
        type: { xKey: seam_talk }
        parts:
          - key: body
            ui: { type: document }
            datasets: [ { module: editor } ]
          - key: discussion
            name: Discussion
            ui: { type: chat }
            datasets: [ { module: chat } ]
`

func partKeys(parts []api.PartDefResponse) []string {
	keys := make([]string, len(parts))
	for i := range parts {
		keys[i] = parts[i].Key
	}
	return keys
}

// A part the catalog adds to a type that already declares parts reaches
// an existing install at the next setup, and only there: a part the
// space holds, hid or removed is left as it is, and so is a dataset it
// already declares.
func TestServer_CatalogPartHeal(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)
	sp := createSpaceInfo(t, e, "CatalogPartHeal")
	base := "/v1/spaces/" + sp.Id

	d.catalog = catalogForTest(t, testCatalogPartsV1)
	doc := setupUsecase(t, e, "seam-doc", sp.Id).Bundles[0]
	talk := setupUsecase(t, e, "seam-talk", sp.Id).Bundles[0]
	require.True(t, doc.Installed)
	require.True(t, talk.Installed)

	// The space renames the installed part and declares a chat of its own.
	var parts api.TypePartsListResponse
	decodeGet(t, e, base+"/types/"+doc.TypeId+"/parts", &parts)
	require.Equal(t, []string{"body"}, partKeys(parts.Parts))
	rec := doJSON(t, e, http.MethodPatch, base+"/types/"+doc.TypeId+"/parts/"+parts.Parts[0].Id, `{"set":{"name":"Text"}}`)
	require.Less(t, rec.Code, http.StatusBadRequest, rec.Body.String())
	rec = doJSON(t, e, http.MethodPost, base+"/types/"+talk.TypeId+"/parts", `{"key":"talk","datasets":[{"module":"chat"}]}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

	d.catalog = catalogForTest(t, testCatalogPartsV2)
	doc2 := setupUsecase(t, e, "seam-doc", sp.Id).Bundles[0]
	require.False(t, doc2.Installed)
	require.Equal(t, doc.TypeId, doc2.TypeId)
	setupUsecase(t, e, "seam-talk", sp.Id)

	// The added part landed next to the one the space edited.
	decodeGet(t, e, base+"/types/"+doc.TypeId+"/parts", &parts)
	require.Equal(t, []string{"body", "discussion"}, partKeys(parts.Parts))
	assert.Equal(t, "Text", parts.Parts[0].Name)
	assert.JSONEq(t, `{"type":"chat"}`, string(parts.Parts[1].UI))
	require.Len(t, parts.Parts[1].Datasets, 1)
	assert.Equal(t, "chat_messages", parts.Parts[1].Datasets[0].Collection)
	obj := mustCreateObject(t, e, sp.Id, `{"type":"`+doc.TypeId+`"}`)
	rec = doJSON(t, e, http.MethodPost, base+"/objects/"+obj+"/chat/messages", `{"text":"hello"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

	// A type that already declares the chat keeps its own part.
	decodeGet(t, e, base+"/types/"+talk.TypeId+"/parts", &parts)
	assert.ElementsMatch(t, []string{"body", "talk"}, partKeys(parts.Parts))

	// A further setup declares nothing twice.
	setupUsecase(t, e, "seam-doc", sp.Id)
	decodeGet(t, e, base+"/types/"+doc.TypeId+"/parts", &parts)
	require.Equal(t, []string{"body", "discussion"}, partKeys(parts.Parts))

	// A hidden part stays hidden, and a removed one stays removed.
	discussion := base + "/types/" + doc.TypeId + "/parts/" + parts.Parts[1].Id
	rec = doJSON(t, e, http.MethodPatch, discussion, `{"set":{"hidden":true}}`)
	require.Less(t, rec.Code, http.StatusBadRequest, rec.Body.String())
	setupUsecase(t, e, "seam-doc", sp.Id)
	decodeGet(t, e, base+"/types/"+doc.TypeId+"/parts", &parts)
	require.Equal(t, []string{"body", "discussion"}, partKeys(parts.Parts))
	assert.True(t, parts.Parts[1].Hidden)
	rec = doJSON(t, e, http.MethodDelete, discussion, "")
	require.Less(t, rec.Code, http.StatusBadRequest, rec.Body.String())
	setupUsecase(t, e, "seam-doc", sp.Id)
	decodeGet(t, e, base+"/types/"+doc.TypeId+"/parts", &parts)
	require.Equal(t, []string{"body"}, partKeys(parts.Parts))
}
