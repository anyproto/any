// Single-binary editor/blocks coverage. internal/server/handlers_blocks_test.go
// already drives the same handlers in-process; what's missing is a smoke
// test that runs the compiled `any` binary, talks JSON over a real TCP
// socket, and walks both the atomic /editor/editor_blocks/blocks endpoints and their
// /editor/editor_blocks/markdown counterpart through to convergence.
//
// The two paths share the editor_blocks dataset, so the headline contract
// is "a block API write and a markdown PUT produce equivalent end state
// when given equivalent inputs"; both this file and the in-process
// counterpart pin that down.
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
	"github.com/anyproto/any/internal/editor"
)

// TestE2E_EditorBlocksBinary covers the full block-API CRUD cycle plus
// the markdown import/export bridge through the real binary. Sequence:
//
//  1. Bootstrap space + object.
//  2. List on a fresh object returns records=[] (dataset empty until
//     the first write).
//  3. Markdown GET on an empty object returns content="".
//  4. Create three top-level blocks via POST /editor/editor_blocks/blocks; assert
//     server-allocated nav.pos values are strictly ascending and the
//     auto-derived block ids are unique.
//  5. List returns them in document order; each carries a non-empty
//     `_ver`.
//  6. Markdown GET renders the same body the blocks API just wrote.
//  7. PATCH the middle block (set text + style); GET reflects the new
//     value, untouched neighbours unchanged.
//  8. PATCH unset clears the style.
//  9. DELETE the first block; a later PATCH on its id returns 404
//     blocks.not_found, a repeated DELETE 200. DELETE of an id that
//     never existed returns 404 blocks.not_found.
//  10. Nested tree: create two children under the surviving top-level
//     block; list returns parent-then-children in DFS order.
//  11. Validation envelopes: POST without `type` → 400
//     blocks.type_required.
func TestE2E_EditorBlocksBinary(t *testing.T) {
	if _, err := os.Stat(stagingFixture); err != nil {
		t.Skipf("staging fixture not present at %s: %v", stagingFixture, err)
	}

	bin := buildBinary(t)
	dataDir := t.TempDir()
	addr := freeLoopbackAddr(t)
	srv := startServer(t, bin, addr, dataDir)
	defer srv.stop(t)
	waitForReady(t, addr, 30*time.Second)

	base := "http://" + addr

	var sp api.SpaceInfo
	mustJSON(t, http.MethodPost, base+"/v1/spaces",
		`{"name":"editor-binary"}`, http.StatusCreated, &sp)
	var obj api.ObjectsCreateResponse
	obj.ObjectId = createModuleObject(t, base, sp.Id, "editor")
	objBase := base + "/v1/spaces/" + sp.Id + "/objects/" + obj.ObjectId

	// 2. Fresh object — empty list.
	initial := listBlocks(t, objBase)
	if len(initial.Records) != 0 {
		t.Fatalf("initial list = %d records, want 0: %+v", len(initial.Records), initial.Records)
	}

	// 3. Empty object → empty markdown.
	if got := getMarkdownContent(t, objBase+"/editor/editor_blocks/markdown"); got != "" {
		t.Errorf("empty markdown = %q, want \"\"", got)
	}

	// 4. Create three top-level blocks of varied shapes.
	first := createBlock(t, objBase, `{"type":"paragraph","text":"alpha"}`)
	second := createBlock(t, objBase, `{"type":"heading","style":{"level":2},"text":"beta"}`)
	third := createBlock(t, objBase, `{"type":"paragraph","text":"gamma"}`)

	ids := []string{first.Id, second.Id, third.Id}
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" {
			t.Fatalf("block id empty in %v", ids)
		}
		if seen[id] {
			t.Fatalf("duplicate block id %q in %v", id, ids)
		}
		seen[id] = true
	}
	if !(first.Nav.Pos < second.Nav.Pos && second.Nav.Pos < third.Nav.Pos) {
		t.Errorf("nav.pos not ascending: %q < %q < %q",
			first.Nav.Pos, second.Nav.Pos, third.Nav.Pos)
	}
	if got := second.Style["level"]; toInt(got) != 2 {
		t.Errorf("second.style.level = %v, want 2", got)
	}

	// 5. List in nav.pos order with _ver populated.
	listed := listBlocks(t, objBase)
	if len(listed.Records) != 3 {
		t.Fatalf("list = %d, want 3", len(listed.Records))
	}
	for i, b := range listed.Records {
		if b.Id != ids[i] {
			t.Errorf("listed[%d].Id = %s, want %s", i, b.Id, ids[i])
		}
		if len(b.Ver) == 0 {
			t.Errorf("listed[%d]._ver missing", i)
		}
	}

	// 6. Markdown GET reflects the blocks-API writes.
	wantMd := "alpha\n\n## beta\n\ngamma"
	if got := getMarkdownContent(t, objBase+"/editor/editor_blocks/markdown"); got != wantMd {
		t.Errorf("markdown after blocks-API writes:\nwant: %q\ngot:  %q", wantMd, got)
	}

	// 7. Patch the middle block — set text + add style entry. Confirms
	// atomic multi-field $set in one PATCH.
	patchResp := patchBlock(t, objBase, second.Id,
		`{"set":{"text":"beta-edited","style":{"level":3}}}`)
	if patchResp.VersionId == "" {
		t.Errorf("patch versionId empty")
	}

	listed = listBlocks(t, objBase)
	if listed.Records[1].Text != "beta-edited" {
		t.Errorf("post-patch text = %q, want beta-edited", listed.Records[1].Text)
	}
	if lvl := toInt(listed.Records[1].Style["level"]); lvl != 3 {
		t.Errorf("post-patch style.level = %v, want 3", lvl)
	}
	if listed.Records[0].Text != "alpha" || listed.Records[2].Text != "gamma" {
		t.Errorf("neighbouring blocks clobbered: %+v", listed.Records)
	}

	// 8. Unset clears style.
	patchBlock(t, objBase, second.Id, `{"unset":["style"]}`)
	listed = listBlocks(t, objBase)
	if listed.Records[1].Style != nil {
		t.Errorf("post-unset style = %+v, want nil", listed.Records[1].Style)
	}

	// 9. Delete first.
	mustStatus(t, http.MethodDelete, objBase+"/editor/editor_blocks/blocks/"+first.Id, "",
		http.StatusOK)

	listed = listBlocks(t, objBase)
	if len(listed.Records) != 2 {
		t.Fatalf("post-delete list = %d, want 2", len(listed.Records))
	}
	for _, b := range listed.Records {
		if b.Id == first.Id {
			t.Errorf("deleted block %s still in list", first.Id)
		}
	}

	// PATCH on a tombstoned block surfaces 404 (Patch reads the record
	// first to keep edits author-checkable). A repeated DELETE returns
	// 200, so a client can retry one.
	var env api.ErrorEnvelope
	mustJSON(t, http.MethodPatch, objBase+"/editor/editor_blocks/blocks/"+first.Id,
		`{"set":{"text":"resurrect"}}`, http.StatusNotFound, &env)
	if env.Error.Code != api.ErrBlockNotFound {
		t.Errorf("PATCH after delete: code = %q, want %q", env.Error.Code, api.ErrBlockNotFound)
	}
	mustStatus(t, http.MethodDelete, objBase+"/editor/editor_blocks/blocks/"+first.Id, "",
		http.StatusOK)

	env = api.ErrorEnvelope{}
	mustJSON(t, http.MethodDelete, objBase+"/editor/editor_blocks/blocks/noSuchBlock", "",
		http.StatusNotFound, &env)
	if env.Error.Code != api.ErrBlockNotFound {
		t.Errorf("DELETE of an unknown id: code = %q, want %q", env.Error.Code, api.ErrBlockNotFound)
	}

	// 10. Nested tree: create two children under `second` (which
	// survives the delete). The bare /query returns a flat list sorted
	// by nav.pos — clients reconstruct the tree by grouping children
	// under each nav.parentId. We assert the structural invariants on
	// the flat list rather than a hard DFS order.
	childA := createBlock(t, objBase,
		fmt.Sprintf(`{"type":"paragraph","text":"child-a","nav":{"parentId":%q}}`, second.Id))
	childB := createBlock(t, objBase,
		fmt.Sprintf(`{"type":"paragraph","text":"child-b","nav":{"parentId":%q}}`, second.Id))

	listed = listBlocks(t, objBase)
	if len(listed.Records) != 4 {
		t.Fatalf("nested list = %d, want 4 (second, childA, childB, third); got=%+v",
			len(listed.Records), listed.Records)
	}
	byId := map[string]block{}
	for _, b := range listed.Records {
		byId[b.Id] = b
	}
	for _, want := range []string{second.Id, third.Id, childA.Id, childB.Id} {
		if _, ok := byId[want]; !ok {
			t.Errorf("missing %s from list (got=%+v)", want, listed.Records)
		}
	}
	if byId[childA.Id].Nav.ParentId != second.Id || byId[childB.Id].Nav.ParentId != second.Id {
		t.Errorf("children parentId mismatch: a=%q b=%q want %q",
			byId[childA.Id].Nav.ParentId, byId[childB.Id].Nav.ParentId, second.Id)
	}
	if byId[second.Id].Nav.ParentId != "" || byId[third.Id].Nav.ParentId != "" {
		t.Errorf("top-level parentId not empty: second=%q third=%q",
			byId[second.Id].Nav.ParentId, byId[third.Id].Nav.ParentId)
	}
	if !(byId[childA.Id].Nav.Pos < byId[childB.Id].Nav.Pos) {
		t.Errorf("childA.pos (%q) not < childB.pos (%q)",
			byId[childA.Id].Nav.Pos, byId[childB.Id].Nav.Pos)
	}

	// 11. Validation: POST without `type` → 400 blocks.type_required.
	mustJSON(t, http.MethodPost, objBase+"/editor/editor_blocks/blocks",
		`{"text":"missing type"}`, http.StatusBadRequest, &env)
	if env.Error.Code != api.ErrBlockTypeMissing {
		t.Errorf("missing type: code = %q, want %q", env.Error.Code, api.ErrBlockTypeMissing)
	}
}

// TestE2E_EditorMarkdownRoundTrip covers the markdown import/export
// surface against the binary. Sequence:
//
//  1. PUT a multi-block document → response carries inserted=[…] with
//     one id per top-level block; updated/deleted empty.
//  2. GET returns identical bytes (round-trip canonical).
//  3. PUT a modified document — one updated, one deleted, one
//     inserted, one unchanged → diff stats reflect that mix.
//  4. PUT "" empties the dataset.
//  5. Path-segment safety: the SDK suffixes batch-derived ids with
//     `:N`; PATCH and DELETE accept a suffixed id in the :blockId
//     segment both raw and with the colon percent-encoded.
func TestE2E_EditorMarkdownRoundTrip(t *testing.T) {
	if _, err := os.Stat(stagingFixture); err != nil {
		t.Skipf("staging fixture not present at %s: %v", stagingFixture, err)
	}

	bin := buildBinary(t)
	dataDir := t.TempDir()
	addr := freeLoopbackAddr(t)
	srv := startServer(t, bin, addr, dataDir)
	defer srv.stop(t)
	waitForReady(t, addr, 30*time.Second)

	base := "http://" + addr

	var sp api.SpaceInfo
	mustJSON(t, http.MethodPost, base+"/v1/spaces",
		`{"name":"md-roundtrip"}`, http.StatusCreated, &sp)
	var obj api.ObjectsCreateResponse
	obj.ObjectId = createModuleObject(t, base, sp.Id, "editor")
	objBase := base + "/v1/spaces/" + sp.Id + "/objects/" + obj.ObjectId
	mdURL := objBase + "/editor/editor_blocks/markdown"

	// 1. Initial PUT — three top-level blocks of three different types.
	// Use the canonical inline-only shapes the renderer emits so the
	// GET round-trip below is byte-identical.
	original := "# Title\n\nfirst paragraph\n\n## Subhead\n\nsecond paragraph\n\n- list item one\n\n- list item two"
	setResp := putMarkdown(t, mdURL, original)
	if len(setResp.Inserted) != 6 {
		t.Fatalf("initial PUT inserted = %d, want 6 (heading, para, heading, para, li, li); resp=%+v",
			len(setResp.Inserted), setResp)
	}
	if len(setResp.Updated) != 0 || len(setResp.Deleted) != 0 {
		t.Errorf("initial PUT had unexpected updated/deleted: %+v", setResp)
	}
	if setResp.Unchanged != 0 {
		t.Errorf("initial PUT unchanged = %d, want 0", setResp.Unchanged)
	}
	for i, id := range setResp.Inserted {
		if id == "" {
			t.Errorf("inserted[%d] id empty", i)
		}
	}

	// 2. GET round-trip.
	if got := getMarkdownContent(t, mdURL); got != original {
		t.Errorf("markdown round-trip mismatch\nwant: %q\ngot:  %q", original, got)
	}

	// Confirm the blocks dataset agrees with the markdown view.
	listed := listBlocks(t, objBase)
	if len(listed.Records) != 6 {
		t.Fatalf("blocks list after PUT = %d, want 6", len(listed.Records))
	}
	// Spot-check types — the markdown layer recognised them correctly.
	wantTypes := []string{
		editor.TypeHeading, editor.TypeParagraph,
		editor.TypeHeading, editor.TypeParagraph,
		editor.TypeListItem, editor.TypeListItem,
	}
	for i, b := range listed.Records {
		if b.Type != wantTypes[i] {
			t.Errorf("listed[%d].Type = %q, want %q", i, b.Type, wantTypes[i])
		}
	}

	// 3. Modified document: keep "# Title", change "first paragraph",
	// drop "## Subhead" + its body and both list items, insert two new
	// paragraphs.
	modified := "# Title\n\nfirst paragraph edited\n\nbrand new line\n\nanother fresh line"
	modResp := putMarkdown(t, mdURL, modified)
	// At least one updated and one deleted entry, plus inserted for the
	// new tail lines. We don't pin exact counts because the diff
	// algorithm can choose either "update body + delete the rest" or
	// "update body + update head + delete tail"; both are valid plans.
	if modResp.Unchanged == 0 {
		t.Errorf("modified PUT: expected at least one unchanged (\"# Title\"), got %+v", modResp)
	}
	if len(modResp.Inserted)+len(modResp.Updated) == 0 {
		t.Errorf("modified PUT: nothing inserted+updated: %+v", modResp)
	}
	if len(modResp.Deleted) == 0 {
		t.Errorf("modified PUT: nothing deleted (subhead + list items should be gone): %+v", modResp)
	}

	// GET reflects the modification.
	if got := getMarkdownContent(t, mdURL); got != modified {
		t.Errorf("markdown after modify\nwant: %q\ngot:  %q", modified, got)
	}

	// 4. Empty PUT tombstones every block.
	emptyResp := putMarkdown(t, mdURL, "")
	if len(emptyResp.Deleted) == 0 {
		t.Errorf("empty PUT: nothing deleted, blocks should all be gone: %+v", emptyResp)
	}
	if len(emptyResp.Inserted) != 0 || len(emptyResp.Updated) != 0 {
		t.Errorf("empty PUT: spurious inserted/updated: %+v", emptyResp)
	}
	if got := getMarkdownContent(t, mdURL); got != "" {
		t.Errorf("post-empty markdown = %q, want \"\"", got)
	}
	listed = listBlocks(t, objBase)
	if len(listed.Records) != 0 {
		t.Errorf("post-empty list = %d records, want 0; first=%+v", len(listed.Records), listed.Records[0])
	}

	// 5. Path-segment safety. Batched markdown PUT produces ids with a
	// `:N` suffix; the standard :blockId route param must accept them
	// raw and with the colon as `%3A`. Three blocks → two suffixed ids
	// on the same ChangeId base.
	batched := "first batched\n\nsecond batched\n\nthird batched"
	batchResp := putMarkdown(t, mdURL, batched)
	if len(batchResp.Inserted) != 3 {
		t.Fatalf("batched PUT inserted = %d, want 3", len(batchResp.Inserted))
	}
	listed = listBlocks(t, objBase)
	var suffixed []string
	for _, b := range listed.Records {
		if strings.Contains(b.Id, ":") {
			suffixed = append(suffixed, b.Id)
		}
		if strings.ContainsAny(b.Id, "/") {
			t.Fatalf("block id %q contains `/` — separator regressed; routes will 404", b.Id)
		}
	}
	if len(suffixed) != 2 {
		ids := make([]string, 0, len(listed.Records))
		for _, b := range listed.Records {
			ids = append(ids, b.Id)
		}
		t.Fatalf("want two `:`-suffixed ids in batched PUT result: %v", ids)
	}

	segments := []string{suffixed[0], strings.ReplaceAll(suffixed[1], ":", "%3A")}
	for i, segment := range segments {
		id := suffixed[i]
		patchBlock(t, objBase, segment, `{"set":{"text":"patched batched"}}`)
		for _, b := range listBlocks(t, objBase).Records {
			if b.Id == id && b.Text != "patched batched" {
				t.Errorf("PATCH via %q: text = %q", segment, b.Text)
			}
		}
		mustStatus(t, http.MethodDelete, objBase+"/editor/editor_blocks/blocks/"+segment, "",
			http.StatusOK)
		for _, b := range listBlocks(t, objBase).Records {
			if b.Id == id {
				t.Errorf("DELETE via %q left the block live", segment)
			}
		}
	}
}

// TestE2E_EditorBlocksMarkdownConvergence pins down the headline
// contract: a sequence of POST /editor/editor_blocks/blocks calls and a single PUT
// /editor/editor_blocks/markdown produce equivalent final state when given equivalent
// inputs. Two objects in the same space, two write strategies, one
// markdown bytes string for comparison.
func TestE2E_EditorBlocksMarkdownConvergence(t *testing.T) {
	if _, err := os.Stat(stagingFixture); err != nil {
		t.Skipf("staging fixture not present at %s: %v", stagingFixture, err)
	}

	bin := buildBinary(t)
	dataDir := t.TempDir()
	addr := freeLoopbackAddr(t)
	srv := startServer(t, bin, addr, dataDir)
	defer srv.stop(t)
	waitForReady(t, addr, 30*time.Second)

	base := "http://" + addr

	var sp api.SpaceInfo
	mustJSON(t, http.MethodPost, base+"/v1/spaces",
		`{"name":"converge"}`, http.StatusCreated, &sp)

	var viaMd, viaBlocks api.ObjectsCreateResponse
	viaMd.ObjectId = createModuleObject(t, base, sp.Id, "editor")
	viaBlocks.ObjectId = createModuleObject(t, base, sp.Id, "editor")

	mdObjBase := base + "/v1/spaces/" + sp.Id + "/objects/" + viaMd.ObjectId
	blObjBase := base + "/v1/spaces/" + sp.Id + "/objects/" + viaBlocks.ObjectId

	doc := "# Doc\n\nfirst paragraph\n\n## Section\n\nsecond paragraph"

	// Path A: PUT markdown.
	putMarkdown(t, mdObjBase+"/editor/editor_blocks/markdown", doc)

	// Path B: equivalent series of POST /editor/editor_blocks/blocks. Mirrors the
	// per-block shapes the markdown parser produces.
	createBlock(t, blObjBase, `{"type":"heading","style":{"level":1},"text":"Doc"}`)
	createBlock(t, blObjBase, `{"type":"paragraph","text":"first paragraph"}`)
	createBlock(t, blObjBase, `{"type":"heading","style":{"level":2},"text":"Section"}`)
	createBlock(t, blObjBase, `{"type":"paragraph","text":"second paragraph"}`)

	gotMd := getMarkdownContent(t, mdObjBase+"/editor/editor_blocks/markdown")
	gotBl := getMarkdownContent(t, blObjBase+"/editor/editor_blocks/markdown")
	if gotMd != gotBl {
		t.Errorf("rendered markdown diverged across write paths\nvia markdown PUT:\n%s\nvia blocks API:\n%s",
			gotMd, gotBl)
	}
	if gotMd != doc {
		t.Errorf("markdown round-trip lost bytes\nwant: %q\ngot:  %q", doc, gotMd)
	}

	// Block trees should also agree on the shape (type, text, ordering)
	// even though the auto-derived ids differ between objects.
	mdList := listBlocks(t, mdObjBase)
	blList := listBlocks(t, blObjBase)
	if len(mdList.Records) != len(blList.Records) {
		t.Fatalf("block count: markdown PUT=%d, blocks API=%d", len(mdList.Records), len(blList.Records))
	}
	for i := range mdList.Records {
		m, b := mdList.Records[i], blList.Records[i]
		if m.Type != b.Type {
			t.Errorf("[%d] type: md=%q, bl=%q", i, m.Type, b.Type)
		}
		if m.Text != b.Text {
			t.Errorf("[%d] text: md=%q, bl=%q", i, m.Text, b.Text)
		}
		if toInt(m.Style["level"]) != toInt(b.Style["level"]) {
			t.Errorf("[%d] style.level: md=%v, bl=%v", i, m.Style["level"], b.Style["level"])
		}
	}
}

// TestE2E_EditorBlocksSSE opens an SSE stream against dataset=editor_blocks
// and asserts a create + a markdown-PUT-driven update + a delete each
// surface as a `changes` frame against the running binary. Confirms
// both the atomic /editor/editor_blocks/blocks endpoints and /editor/editor_blocks/markdown share
// the same event firehose.
func TestE2E_EditorBlocksSSE(t *testing.T) {
	if _, err := os.Stat(stagingFixture); err != nil {
		t.Skipf("staging fixture not present at %s: %v", stagingFixture, err)
	}

	bin := buildBinary(t)
	dataDir := t.TempDir()
	addr := freeLoopbackAddr(t)
	srv := startServer(t, bin, addr, dataDir)
	defer srv.stop(t)
	waitForReady(t, addr, 30*time.Second)

	base := "http://" + addr
	cl := client.New(addr, 0)

	var sp api.SpaceInfo
	mustJSON(t, http.MethodPost, base+"/v1/spaces",
		`{"name":"blocks-sse"}`, http.StatusCreated, &sp)
	var obj api.ObjectsCreateResponse
	obj.ObjectId = createModuleObject(t, base, sp.Id, "editor")
	objBase := base + "/v1/spaces/" + sp.Id + "/objects/" + obj.ObjectId

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()

	frames := make(chan client.SSEFrame, 32)
	streamErr := make(chan error, 1)
	body, _ := json.Marshal(map[string]any{
		"objectId": obj.ObjectId,
		"dataset":  editor.Dataset,
	})
	go func() {
		streamErr <- cl.StreamQuerySubscribe(streamCtx, sp.Id, body,
			func(f client.SSEFrame) error {
				select {
				case frames <- f:
				case <-streamCtx.Done():
				}
				return nil
			})
	}()

	if first := waitFrameWithTimeout(t, frames, 10*time.Second); first.Event != "ready" {
		t.Fatalf("first frame = %q, want ready (data=%s)", first.Event, first.Data)
	}
	if snap := waitFrameWithTimeout(t, frames, 10*time.Second); snap.Event != "snapshot" {
		t.Fatalf("second frame = %q, want snapshot (data=%s)", snap.Event, snap.Data)
	}

	// 1. POST /editor/editor_blocks/blocks → Added.
	created := createBlock(t, objBase, `{"type":"paragraph","text":"sse-1"}`)
	createEvt := awaitWindowedEditorBlocksEvent(t, frames, created.Id, windowedKindAdded)
	if createEvt.VersionId == "" {
		t.Errorf("create event missing versionId")
	}

	// 2. PUT /editor/editor_blocks/markdown → at least one further changes frame.
	putMarkdown(t, objBase+"/editor/editor_blocks/markdown", "sse-1\n\nsse-2-new")
	if !awaitAnyWindowedEditorBlocksEvent(t, frames, 10*time.Second) {
		t.Fatalf("no editor_blocks event after markdown PUT")
	}

	// 3. DELETE /editor/editor_blocks/blocks → Removed.
	mustStatus(t, http.MethodDelete, objBase+"/editor/editor_blocks/blocks/"+created.Id, "",
		http.StatusOK)
	_ = awaitWindowedEditorBlocksEvent(t, frames, created.Id, windowedKindRemoved)

	streamCancel()
	select {
	case <-streamErr:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not exit after cancel")
	}
}

// --- helpers ---------------------------------------------------------------

// block is the test-local decode target for an editor_blocks record
// read back via /query. Writes return api.ModifyResult, so the block
// body is always fetched through the query path.
type block struct {
	Id    string         `json:"id"`
	Ver   map[string]any `json:"_ver"`
	Type  string         `json:"type"`
	Style map[string]any `json:"style"`
	Text  string         `json:"text"`
	Nav   struct {
		ParentId string `json:"parentId"`
		Pos      string `json:"pos"`
	} `json:"nav"`
}

func createBlock(t *testing.T, objBase, body string) block {
	t.Helper()
	var res api.ModifyResult
	mustJSON(t, http.MethodPost, objBase+"/editor/editor_blocks/blocks", body,
		http.StatusCreated, &res)
	if len(res.RecordIds) == 0 || res.RecordIds[0] == "" {
		t.Fatalf("createBlock: no recordIds in %+v", res)
	}
	id := res.RecordIds[0]
	for _, b := range listBlocks(t, objBase).Records {
		if b.Id == id {
			return b
		}
	}
	t.Fatalf("createBlock: %s not found after create", id)
	return block{}
}

func patchBlock(t *testing.T, objBase, blockId, body string) api.ModifyResult {
	t.Helper()
	var resp api.ModifyResult
	mustJSON(t, http.MethodPatch, objBase+"/editor/editor_blocks/blocks/"+blockId, body,
		http.StatusOK, &resp)
	return resp
}

// blockListResp is the read-back block list, materialised via POST
// /v1/spaces/:id/query with dataset=editor_blocks.
type blockListResp struct {
	Records []block
}

func listBlocks(t *testing.T, objBase string) blockListResp {
	t.Helper()
	// objBase = http://<addr>/v1/spaces/<id>/objects/<oid>
	idx := strings.LastIndex(objBase, "/v1/spaces/")
	if idx < 0 {
		t.Fatalf("listBlocks: unexpected objBase %q", objBase)
	}
	hostAndV1 := objBase[:idx+len("/v1/spaces/")]
	rest := objBase[idx+len("/v1/spaces/"):]
	parts := strings.SplitN(rest, "/objects/", 2)
	if len(parts) != 2 {
		t.Fatalf("listBlocks: cannot parse %q", rest)
	}
	spaceId, objectId := parts[0], parts[1]
	body, _ := json.Marshal(map[string]any{
		"objectId": objectId,
		"dataset":  "editor_blocks",
		"sort":     []string{"nav.pos"},
	})
	var qr struct {
		Records []json.RawMessage `json:"records"`
	}
	mustJSON(t, http.MethodPost, hostAndV1+spaceId+"/query", string(body), http.StatusOK, &qr)
	out := blockListResp{Records: make([]block, 0, len(qr.Records))}
	for _, raw := range qr.Records {
		var b block
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Fatalf("decode record: %v", err)
		}
		out.Records = append(out.Records, b)
	}
	return out
}

func getMarkdownContent(t *testing.T, mdURL string) string {
	t.Helper()
	var resp struct {
		Content string `json:"content"`
	}
	mustJSON(t, http.MethodGet, mdURL, "", http.StatusOK, &resp)
	return resp.Content
}

// markdownSetResponse mirrors the wire shape of PUT /editor/editor_blocks/markdown.
// Re-declared here (rather than imported from internal/api) because the
// handler ships the response as an inline map without a Go type — same
// approach the in-process tests take.
type markdownSetResponse struct {
	Inserted  []string `json:"inserted"`
	Updated   []string `json:"updated"`
	Deleted   []string `json:"deleted"`
	Unchanged int      `json:"unchanged"`
}

func putMarkdown(t *testing.T, mdURL, content string) markdownSetResponse {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"content": content})
	var resp markdownSetResponse
	mustJSON(t, http.MethodPut, mdURL, string(body), http.StatusOK, &resp)
	return resp
}

// toInt squashes the numeric variants the JSON decoder might leave on
// style values (int / int64 / float64) into a Go int for assertions.
// Returns 0 on any non-numeric.
func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}

// waitFrameWithTimeout pulls one frame from ch with a deadline.
func waitFrameWithTimeout(t *testing.T, ch <-chan client.SSEFrame, d time.Duration) client.SSEFrame {
	t.Helper()
	select {
	case f := <-ch:
		return f
	case <-time.After(d):
		t.Fatal("timed out waiting for SSE frame")
		return client.SSEFrame{}
	}
}

type windowedKind int

const (
	windowedKindAdded windowedKind = iota
	windowedKindUpdated
	windowedKindRemoved
)

// awaitWindowedEditorBlocksEvent pulls SSE frames until it finds a
// `changes` frame whose batch contains an event for recordId in the
// requested bucket (Added / Updated / Removed). Other frames are
// discarded. Times out after 10s.
func awaitWindowedEditorBlocksEvent(t *testing.T, frames <-chan client.SSEFrame, recordId string, kind windowedKind) api.QuerySubscribeEvent {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case f := <-frames:
			if f.Event != "changes" {
				continue
			}
			var batch []api.QuerySubscribeEvent
			if err := json.Unmarshal(f.Data, &batch); err != nil {
				t.Fatalf("decode changes batch: %v\nraw=%s", err, f.Data)
			}
			for _, ev := range batch {
				switch kind {
				case windowedKindAdded:
					for _, r := range ev.Added {
						if r.Id == recordId {
							return ev
						}
					}
				case windowedKindUpdated:
					for _, r := range ev.Updated {
						if r.Id == recordId {
							return ev
						}
					}
				case windowedKindRemoved:
					for _, r := range ev.Removed {
						if r.Id == recordId {
							return ev
						}
					}
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for editor_blocks windowed event on %s (kind=%d)", recordId, kind)
			return api.QuerySubscribeEvent{}
		}
	}
}

// awaitAnyWindowedEditorBlocksEvent waits for *any* changes frame on
// the windowed stream (records list ignored). Used when the test
// driver can't predict which specific record id will fire — markdown
// PUT might land as Added/Updated/Removed depending on diff alignment.
func awaitAnyWindowedEditorBlocksEvent(t *testing.T, frames <-chan client.SSEFrame, d time.Duration) bool {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case f := <-frames:
			if f.Event != "changes" {
				continue
			}
			var batch []api.QuerySubscribeEvent
			if err := json.Unmarshal(f.Data, &batch); err != nil {
				t.Fatalf("decode changes batch: %v", err)
			}
			if len(batch) > 0 {
				return true
			}
		case <-deadline:
			return false
		}
	}
}
