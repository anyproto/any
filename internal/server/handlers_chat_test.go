package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/anyproto/any/internal/api"
)

// TestServer_Chat_RoundTrip drives the full chat surface through
// echo against a real SDK: send → list → edit → react → delete →
// list. Verifies server-stamped fields, ordering, edit semantics
// (modifiedAt > createdAt), and the reactions transpose.
func TestServer_Chat_RoundTrip(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)

	spaceId, objectId := setupChatFixture(t, e)
	base := "/v1/spaces/" + spaceId + "/objects/" + objectId

	// Send three messages, oldest first.
	first := chatSend(t, e, base, "first", "")
	second := chatSend(t, e, base, "second", first.Id)
	third := chatSend(t, e, base, "third", "")

	for _, msg := range []chatMsg{first, second, third} {
		if msg.Id == "" {
			t.Fatalf("message id empty: %+v", msg)
		}
		if msg.Creator == "" {
			t.Errorf("creator unstamped on %s", msg.Id)
		}
		if msg.CreatedAt == 0 {
			t.Errorf("createdAt unstamped on %s", msg.Id)
		}
		// On a freshly-created (never-edited) message, modifiedAt
		// equals createdAt — clients compare the two to detect edits.
		if msg.ModifiedAt != msg.CreatedAt {
			t.Errorf("freshly-created %s: modifiedAt %d != createdAt %d",
				msg.Id, msg.ModifiedAt, msg.CreatedAt)
		}
	}
	if second.ReplyToMessageId != first.Id {
		t.Errorf("second.replyToMessageId = %q, want %q", second.ReplyToMessageId, first.Id)
	}

	// List returns all three in send order.
	listed := chatList(t, e, base)
	if len(listed.Messages) != 3 {
		t.Fatalf("list: got %d messages, want 3", len(listed.Messages))
	}
	if listed.Messages[0].Text != "first" || listed.Messages[1].Text != "second" || listed.Messages[2].Text != "third" {
		t.Errorf("list order = [%s, %s, %s], want [first, second, third]",
			listed.Messages[0].Text, listed.Messages[1].Text, listed.Messages[2].Text)
	}

	// Edit second message — write returns a ModifyResult; the edited
	// record is read back via query.
	body := `{"text":"second-edited"}`
	rec := doJSON(t, e, http.MethodPatch, base+"/chat/messages/"+second.Id, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH: %d %s", rec.Code, rec.Body.String())
	}
	if res := decodeModifyResult(t, rec.Body.Bytes()); res.VersionId == "" {
		t.Errorf("edit: empty versionId in %+v", res)
	}
	edited := getChatMsg(t, e, base, second.Id)
	if edited.Text != "second-edited" {
		t.Errorf("edited.Text = %q, want second-edited", edited.Text)
	}
	if edited.ModifiedAt == 0 || edited.ModifiedAt < edited.CreatedAt {
		t.Errorf("modifiedAt should be set and >= createdAt: %+v", edited)
	}

	// React with 👍 (add) — write returns a ModifyResult; reactions are
	// read back via query.
	rxRec := doJSON(t, e, http.MethodPost, base+"/chat/messages/"+second.Id+"/reactions/"+url.PathEscape("👍"), "")
	if rxRec.Code != http.StatusOK {
		t.Fatalf("POST react add: %d %s", rxRec.Code, rxRec.Body.String())
	}
	if res := decodeModifyResult(t, rxRec.Body.Bytes()); res.VersionId == "" {
		t.Errorf("react add: empty versionId in %+v", res)
	}
	if reacted := getChatMsg(t, e, base, second.Id); func() bool {
		_, ok := reacted.Reactions["👍"][d.account]
		return len(reacted.Reactions["👍"]) != 1 || !ok
	}() {
		t.Errorf("after add: reactions = %+v, want {👍: {%s: ts}}",
			getChatMsg(t, e, base, second.Id).Reactions, d.account)
	}

	// React again toggles off.
	rxRec = doJSON(t, e, http.MethodPost, base+"/chat/messages/"+second.Id+"/reactions/"+url.PathEscape("👍"), "")
	if rxRec.Code != http.StatusOK {
		t.Fatalf("POST react toggle off: %d %s", rxRec.Code, rxRec.Body.String())
	}
	if got := getChatMsg(t, e, base, second.Id).Reactions["👍"]; len(got) != 0 {
		t.Errorf("after toggle off: reactions[👍] = %v, want empty", got)
	}

	// Delete first message — now returns 200 with a ModifyResult.
	delRec := doJSON(t, e, http.MethodDelete, base+"/chat/messages/"+first.Id, "")
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", delRec.Code, delRec.Body.String())
	}
	if res := decodeModifyResult(t, delRec.Body.Bytes()); res.VersionId == "" {
		t.Errorf("delete: empty versionId in %+v", res)
	}

	// List after delete: two messages remain.
	listed = chatList(t, e, base)
	if len(listed.Messages) != 2 {
		t.Errorf("list after delete: got %d, want 2", len(listed.Messages))
	}
	for _, m := range listed.Messages {
		if m.Id == first.Id {
			t.Errorf("deleted message %s still in list", first.Id)
		}
	}
}

// Pagination via before/after/limit moved off the API surface — the
// HTTP GET endpoint that exposed it is gone. Clients now paginate by
// chaining /query calls with filters on `_ver.id` (the chronological
// marker). See docs/03-api.md § Chat for the recipe.

// TestServer_Chat_AttachmentOnlyMessage pins the attachment-only send:
// a photo with no caption is an ordinary message. Text is required only
// when the message would otherwise carry nothing at all — the empty
// case below, and TestServer_Chat_Validation's bare `{"text":""}`.
func TestServer_Chat_AttachmentOnlyMessage(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)

	spaceId, objectId := setupChatFixture(t, e)
	base := "/v1/spaces/" + spaceId + "/objects/" + objectId

	body := `{"text":"","attachments":{"f0":{"type":"image","link":"any://f/` + spaceId + `/file1"}}}`
	rec := doJSON(t, e, http.MethodPost, base+"/chat/messages", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("attachment-only send: %d %s", rec.Code, rec.Body.String())
	}
	res := decodeModifyResult(t, rec.Body.Bytes())
	if len(res.RecordIds) == 0 {
		t.Fatalf("attachment-only send: no record id in %+v", res)
	}

	// The message round-trips: empty text, attachment intact.
	msg := getChatMsg(t, e, base, res.RecordIds[0])
	if msg.Text != "" {
		t.Errorf("text = %q, want empty", msg.Text)
	}
	att, ok := msg.Attachments["f0"]
	if !ok {
		t.Fatalf("attachment f0 missing from %+v", msg.Attachments)
	}
	if att.Type != "image" {
		t.Errorf("attachment type = %q, want %q", att.Type, "image")
	}

	// Neither text nor attachments — that message carries nothing, and
	// stays rejected with the same code as before.
	rec = doJSON(t, e, http.MethodPost, base+"/chat/messages", `{"text":"","attachments":{}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty message: %d %s", rec.Code, rec.Body.String())
	}
	var env api.ErrorEnvelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env.Error.Code != api.ErrChatTextRequired {
		t.Errorf("empty message code = %q, want %q", env.Error.Code, api.ErrChatTextRequired)
	}
}

// TestServer_Chat_Validation exercises the API-layer 400/403/404
// envelope.
func TestServer_Chat_Validation(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)

	spaceId, objectId := setupChatFixture(t, e)
	base := "/v1/spaces/" + spaceId + "/objects/" + objectId

	// Empty text → 400 chat.text_required
	rec := doJSON(t, e, http.MethodPost, base+"/chat/messages", `{"text":""}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty text: %d %s", rec.Code, rec.Body.String())
	}
	var env api.ErrorEnvelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env.Error.Code != api.ErrChatTextRequired {
		t.Errorf("empty text code = %q, want %q", env.Error.Code, api.ErrChatTextRequired)
	}

	// Edit / delete / react against a missing id → 404 chat.not_found.
	rec = doJSON(t, e, http.MethodPatch, base+"/chat/messages/missing", `{"text":"x"}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing edit: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, e, http.MethodDelete, base+"/chat/messages/missing", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing delete: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, e, http.MethodPost, base+"/chat/messages/missing/reactions/"+url.PathEscape("👍"), "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing react: %d %s", rec.Code, rec.Body.String())
	}
}

// TestServer_Chat_Attachments rounds the attachments field through
// send → list, verifying entries are returned as-stored. Also covers
// the 400 path on a bad attachment id so the http-layer fast-path is
// exercised.
func TestServer_Chat_Context(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)

	spaceId, objectId := setupChatFixture(t, e)
	base := "/v1/spaces/" + spaceId + "/objects/" + objectId

	// the sender's view rides the message and reads back as sent
	body := `{"text":"do it here","context":{"spaceId":"sp1","objectId":"ob1","view":"object"}}`
	rec := doJSON(t, e, http.MethodPost, base+"/chat/messages", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", rec.Code, rec.Body.String())
	}
	res := decodeModifyResult(t, rec.Body.Bytes())
	msg := getChatMsg(t, e, base, res.RecordIds[0])
	if msg.Context == nil || *msg.Context != (api.ChatMessageContext{SpaceId: "sp1", ObjectId: "ob1", View: "object"}) {
		t.Fatalf("context = %+v, want {sp1 ob1 object}", msg.Context)
	}

	// optional keys stay absent; no context = no group at all
	rec = doJSON(t, e, http.MethodPost, base+"/chat/messages", `{"text":"listing","context":{"spaceId":"sp1","view":"mail"}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", rec.Code, rec.Body.String())
	}
	msg = getChatMsg(t, e, base, decodeModifyResult(t, rec.Body.Bytes()).RecordIds[0])
	if msg.Context == nil || msg.Context.ObjectId != "" || msg.Context.View != "mail" {
		t.Fatalf("context = %+v, want {sp1 _ mail}", msg.Context)
	}
	rec = doJSON(t, e, http.MethodPost, base+"/chat/messages", `{"text":"nowhere"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", rec.Code, rec.Body.String())
	}
	if msg = getChatMsg(t, e, base, decodeModifyResult(t, rec.Body.Bytes()).RecordIds[0]); msg.Context != nil {
		t.Fatalf("context = %+v, want nil", msg.Context)
	}

	// shape errors answer 400 chat.context_invalid; a stray sub-key is
	// the strict-bind 400 like any other unknown field
	for _, bad := range []string{
		`{"text":"x","context":{"view":"object"}}`,
		`{"text":"x","context":{"spaceId":""}}`,
	} {
		rec = doJSON(t, e, http.MethodPost, base+"/chat/messages", bad)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s, want 400", bad, rec.Code, rec.Body.String())
		}
		if e := decodeErr(t, rec.Body.Bytes()); e.Code != api.ErrChatContextInvalid {
			t.Fatalf("%s: code %q, want %q", bad, e.Code, api.ErrChatContextInvalid)
		}
	}
	rec = doJSON(t, e, http.MethodPost, base+"/chat/messages", `{"text":"x","context":{"spaceId":"sp1","updatedAt":1}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("stray sub-key: %d %s, want 400", rec.Code, rec.Body.String())
	}
}

func TestServer_Chat_Attachments(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)

	spaceId, objectId := setupChatFixture(t, e)
	base := "/v1/spaces/" + spaceId + "/objects/" + objectId

	body := `{
		"text":"with attachments",
		"attachments":{
			"a1":{"type":"link","link":"any://abc/def"},
			"a2":{"type":"image","link":"https://example.com/x.png"}
		}
	}`
	rec := doJSON(t, e, http.MethodPost, base+"/chat/messages", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", rec.Code, rec.Body.String())
	}
	res := decodeModifyResult(t, rec.Body.Bytes())
	if len(res.RecordIds) == 0 {
		t.Fatalf("send: no recordIds in %+v", res)
	}
	msg := getChatMsg(t, e, base, res.RecordIds[0])
	if len(msg.Attachments) != 2 {
		t.Fatalf("attachments len = %d, want 2: %+v", len(msg.Attachments), msg.Attachments)
	}
	if a := msg.Attachments["a1"]; a.Type != "link" || a.Link != "any://abc/def" {
		t.Errorf("a1 = %+v, want {type:link, link:any://abc/def}", a)
	}
	if a := msg.Attachments["a2"]; a.Type != "image" || a.Link != "https://example.com/x.png" {
		t.Errorf("a2 = %+v, want {type:image, link:https://example.com/x.png}", a)
	}

	// Round-trip through list as well.
	listed := chatList(t, e, base)
	if len(listed.Messages) != 1 {
		t.Fatalf("list: got %d messages, want 1", len(listed.Messages))
	}
	if got := listed.Messages[0]; len(got.Attachments) != 2 {
		t.Errorf("list: attachments len = %d, want 2", len(got.Attachments))
	}

	// 400 on a bad id (contains '.').
	badBody := `{"text":"x","attachments":{"a.bad":{"type":"link","link":"any://x"}}}`
	rec = doJSON(t, e, http.MethodPost, base+"/chat/messages", badBody)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad id: expected 400, got %d %s", rec.Code, rec.Body.String())
	}
	var env api.ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode err: %v", err)
	}
	if env.Error.Code != api.ErrChatAttachmentsInvalid {
		t.Errorf("err code = %q, want %q", env.Error.Code, api.ErrChatAttachmentsInvalid)
	}
}

// TestServer_Chat_Agent rounds the agent group through send → list,
// verifying it is returned as-stored, plus the 400 fast-path on a
// nameless group.
func TestServer_Chat_Agent(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)

	spaceId, objectId := setupChatFixture(t, e)
	base := "/v1/spaces/" + spaceId + "/objects/" + objectId

	body := `{
		"text":"working on it",
		"agent":{"name":"bao","debugLink":"any://sp/dbg#turn_2","done":false}
	}`
	rec := doJSON(t, e, http.MethodPost, base+"/chat/messages", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", rec.Code, rec.Body.String())
	}
	res := decodeModifyResult(t, rec.Body.Bytes())
	if len(res.RecordIds) == 0 {
		t.Fatalf("send: no recordIds in %+v", res)
	}
	msg := getChatMsg(t, e, base, res.RecordIds[0])
	if msg.Agent == nil {
		t.Fatalf("agent missing on read-back: %+v", msg)
	}
	if msg.Agent.Name != "bao" || msg.Agent.DebugLink != "any://sp/dbg#turn_2" || msg.Agent.Done {
		t.Errorf("agent = %+v, want {bao any://sp/dbg#turn_2 false}", msg.Agent)
	}

	// Minimal group — debugLink omitted.
	rec = doJSON(t, e, http.MethodPost, base+"/chat/messages", `{"text":"done","agent":{"name":"bao","done":true}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send minimal: %d %s", rec.Code, rec.Body.String())
	}
	res = decodeModifyResult(t, rec.Body.Bytes())
	msg = getChatMsg(t, e, base, res.RecordIds[0])
	if msg.Agent == nil || msg.Agent.Name != "bao" || msg.Agent.DebugLink != "" || !msg.Agent.Done {
		t.Errorf("minimal agent = %+v, want {bao  true}", msg.Agent)
	}

	// Terminal bubble of a stopped run — outcome + debugLink round-trip.
	rec = doJSON(t, e, http.MethodPost, base+"/chat/messages",
		`{"text":"Stopped.","agent":{"name":"bao","done":true,"outcome":"interrupted","debugLink":"run_0123abcd"}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send outcome: %d %s", rec.Code, rec.Body.String())
	}
	res = decodeModifyResult(t, rec.Body.Bytes())
	msg = getChatMsg(t, e, base, res.RecordIds[0])
	if msg.Agent == nil || msg.Agent.Outcome != "interrupted" || msg.Agent.DebugLink != "run_0123abcd" || !msg.Agent.Done {
		t.Errorf("outcome agent = %+v, want {bao run_0123abcd true interrupted}", msg.Agent)
	}

	// A job's result the agent must answer — react round-trips.
	rec = doJSON(t, e, http.MethodPost, base+"/chat/messages",
		`{"text":"Job done.","agent":{"name":"bao","done":true,"react":true}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send react: %d %s", rec.Code, rec.Body.String())
	}
	res = decodeModifyResult(t, rec.Body.Bytes())
	msg = getChatMsg(t, e, base, res.RecordIds[0])
	if msg.Agent == nil || !msg.Agent.React || !msg.Agent.Done {
		t.Errorf("react agent = %+v, want react and done", msg.Agent)
	}

	// A break signal: control group, no text — accepted and read back.
	rec = doJSON(t, e, http.MethodPost, base+"/chat/messages", `{"text":"","control":{"kind":"break","hard":true}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send control: %d %s", rec.Code, rec.Body.String())
	}
	res = decodeModifyResult(t, rec.Body.Bytes())
	msg = getChatMsg(t, e, base, res.RecordIds[0])
	if msg.Control == nil || msg.Control.Kind != "break" || !msg.Control.Hard || msg.Agent != nil {
		t.Errorf("control = %+v (agent %+v), want {break true}, no agent", msg.Control, msg.Agent)
	}
	// …but an empty kind is 400 chat.control_invalid, not a text_required
	rec = doJSON(t, e, http.MethodPost, base+"/chat/messages", `{"text":"","control":{"kind":""}}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), api.ErrChatControlInvalid) {
		t.Fatalf("send empty control kind: %d %s", rec.Code, rec.Body.String())
	}

	// Human message — no agent on read-back.
	rec = doJSON(t, e, http.MethodPost, base+"/chat/messages", `{"text":"hi"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send human: %d %s", rec.Code, rec.Body.String())
	}
	res = decodeModifyResult(t, rec.Body.Bytes())
	if msg = getChatMsg(t, e, base, res.RecordIds[0]); msg.Agent != nil {
		t.Errorf("human message carries agent: %+v", msg.Agent)
	}

	// 400 on a nameless group.
	rec = doJSON(t, e, http.MethodPost, base+"/chat/messages", `{"text":"x","agent":{"done":true}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("nameless agent: expected 400, got %d %s", rec.Code, rec.Body.String())
	}
	var env api.ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode err: %v", err)
	}
	if env.Error.Code != api.ErrChatAgentInvalid {
		t.Errorf("err code = %q, want %q", env.Error.Code, api.ErrChatAgentInvalid)
	}
}

// TestServer_Chat_ReactionsRead_NoOp exercises the reactions-read route
// against a real single-account SDK. Own reactions are born read
// (docs/16-chat.md), so single-account this is genuinely the no-op path:
// the message has no unread reaction to clear. The route must still
// return 204 (idempotent contract — no 404) and must not move the chat
// row's unreadReactionsCount off zero. The cross-account clearing proof
// lives in internal/e2e (TestE2E_ChatReactionsRead) — a single account
// can't hold an unread reaction. Also covers the objectId/msgId param
// guards, which need a real SDK because resolveSpace runs first.
func TestServer_Chat_ReactionsRead_NoOp(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)

	spaceId, objectId := setupChatFixture(t, e)
	base := "/v1/spaces/" + spaceId + "/objects/" + objectId

	msg := chatSend(t, e, base, "hello", "")

	// No-op reactions-read: 204, and the reaction counter stays 0.
	rec := doJSON(t, e, http.MethodPost, base+"/chat/messages/"+msg.Id+"/reactions-read", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("reactions-read: %d %s", rec.Code, rec.Body.String())
	}
	if got := chatRowUnreadReactions(t, e, spaceId, objectId); got != 0 {
		t.Errorf("unreadReactionsCount = %d after no-op reactions-read, want 0", got)
	}

	// Idempotent: a second call is also a clean 204.
	rec = doJSON(t, e, http.MethodPost, base+"/chat/messages/"+msg.Id+"/reactions-read", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("second reactions-read: %d %s", rec.Code, rec.Body.String())
	}

	// Param guards (resolveSpace succeeds on the real space, then the
	// handler's own objectId/msgId check fires). Echo matches empty
	// middle path params, so these reach the handler.
	rec = doJSON(t, e, http.MethodPost,
		"/v1/spaces/"+spaceId+"/objects//chat/messages/"+msg.Id+"/reactions-read", "")
	if rec.Code != http.StatusBadRequest || errEnvCode(t, rec.Body.Bytes()) != "request.missing_field" {
		t.Errorf("empty objectId: got %d %s, want 400 request.missing_field", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, e, http.MethodPost,
		base+"/chat/messages//reactions-read", "")
	if rec.Code != http.StatusBadRequest || errEnvCode(t, rec.Body.Bytes()) != "request.missing_field" {
		t.Errorf("empty msgId: got %d %s, want 400 request.missing_field", rec.Code, rec.Body.String())
	}
}

// TestServer_Chat_ReactionsRead_Routing proves the route is registered
// without a live SDK: with a bare deps (ready=true clears the auth
// guard) an empty spaceId reaches resolveSpace and returns 400
// request.missing_field — a 404 would mean the route isn't wired. Never
// skips, so it guards the wiring even when the staging fixture is
// absent. Mirrors the handlers_onetoone_test.go pattern.
func TestServer_Chat_ReactionsRead_Routing(t *testing.T) {
	d := &deps{}
	d.ready.Store(true)
	e := buildEcho(d)

	rec := doJSON(t, e, http.MethodPost,
		"/v1/spaces//objects/o1/chat/messages/m1/reactions-read", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if got := errEnvCode(t, rec.Body.Bytes()); got != "request.missing_field" {
		t.Errorf("code = %q, want request.missing_field", got)
	}
}

// chatRowCounters reads the chat object's row via POST /objects/query
// and returns its unreadCount / unreadReactionsCount counters (stored
// under the chat type's xKey). Absent decodes as 0.
func chatRowCounters(t *testing.T, e http.Handler, spaceId, objectId string) (messages, reactions int) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"filter": map[string]any{"id": objectId}})
	rec := doJSON(t, e, http.MethodPost, "/v1/spaces/"+spaceId+"/objects/query", string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("objects/query: %d %s", rec.Code, rec.Body.String())
	}
	var qr struct {
		Records []struct {
			Chat struct {
				UnreadCount          float64 `json:"unreadCount"`
				UnreadReactionsCount float64 `json:"unreadReactionsCount"`
			} `json:"chat"`
		} `json:"records"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &qr); err != nil {
		t.Fatalf("decode objects/query: %v", err)
	}
	if len(qr.Records) == 0 {
		return 0, 0
	}
	return int(qr.Records[0].Chat.UnreadCount), int(qr.Records[0].Chat.UnreadReactionsCount)
}

func chatRowUnreadReactions(t *testing.T, e http.Handler, spaceId, objectId string) int {
	t.Helper()
	_, reactions := chatRowCounters(t, e, spaceId, objectId)
	return reactions
}

// pollChatUnreadCount waits for the row's chat.unreadCount to reach
// want — counter materialization is local but debounced.
func pollChatUnreadCount(t *testing.T, e http.Handler, spaceId, objectId string, want int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		got, _ := chatRowCounters(t, e, spaceId, objectId)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("chat.unreadCount = %d, want %d", got, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestServer_Chat_AgentDoneUnread pins the agent carve-out end to end on
// ONE account — the shape no multipeer test can reach: a human message
// and a streaming agent bubble are born read, the agent's done:true
// message counts unread for its own author (per-message `unread` flag
// and the row's chat.unreadCount), read-all clears it, and an
// upsert-flagged edit of the agent message does not re-flag it. The
// SDK's unread snapshot is the synchronous truth; flags and the row
// counter are its debounced materialization.
func TestServer_Chat_AgentDoneUnread(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)

	spaceId, objectId := setupChatFixture(t, e)
	base := "/v1/spaces/" + spaceId + "/objects/" + objectId

	unreadIds := func() []string {
		t.Helper()
		ctx := context.Background()
		sp, err := d.sdk.Spaces().Get(ctx, spaceId)
		if err != nil {
			t.Fatalf("Spaces().Get: %v", err)
		}
		snap, _, err := sp.ReadState().UnreadSnapshot(ctx, objectId)
		if err != nil {
			t.Fatalf("UnreadSnapshot: %v", err)
		}
		var ids []string
		for _, ch := range snap {
			ids = append(ids, ch.RecordIds...)
		}
		return ids
	}

	send := func(body string) string {
		t.Helper()
		rec := doJSON(t, e, http.MethodPost, base+"/chat/messages", body)
		if rec.Code != http.StatusCreated {
			t.Fatalf("send %s: %d %s", body, rec.Code, rec.Body.String())
		}
		return decodeModifyResult(t, rec.Body.Bytes()).RecordIds[0]
	}
	flags := func() map[string]bool {
		t.Helper()
		out := map[string]bool{}
		for _, m := range chatList(t, e, base).Messages {
			out[m.Id] = m.Unread
		}
		return out
	}

	humanId := send(`{"text":"do the thing"}`)
	streamId := send(`{"text":"working on it","agent":{"name":"bao","done":false}}`)
	doneId := send(`{"text":"done: here it is","agent":{"name":"bao","done":true}}`)
	followUpId := send(`{"text":"thanks"}`)

	if ids := unreadIds(); len(ids) != 1 || ids[0] != doneId {
		t.Fatalf("unread entries = %v, want exactly [%s]", ids, doneId)
	}
	pollChatUnreadCount(t, e, spaceId, objectId, 1)
	got := flags()
	want := map[string]bool{humanId: false, streamId: false, doneId: true, followUpId: false}
	for id, u := range want {
		if got[id] != u {
			t.Errorf("unread[%s] = %v, want %v (all: %v)", id, got[id], u, got)
		}
	}

	rec := doJSON(t, e, http.MethodPost, base+"/chat/read-all", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("read-all: %d %s", rec.Code, rec.Body.String())
	}
	if ids := unreadIds(); len(ids) != 0 {
		t.Fatalf("unread entries after read-all = %v, want none", ids)
	}
	pollChatUnreadCount(t, e, spaceId, objectId, 0)
	if got := flags(); got[doneId] {
		t.Errorf("read-all left the agent message unread: %v", got)
	}

	// An upsert-flagged edit through the generic modify route is an
	// edit, not a create: the agent message must not be re-flagged.
	body, _ := json.Marshal(map[string]any{
		"objectId": objectId, "dataset": "chat_messages",
		"records": []any{map[string]any{"id": doneId, "upsert": true,
			"ops": []any{map[string]any{"type": "$set", "path": "text", "value": "done: edited"}}}},
	})
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+spaceId+"/modify", string(body))
	if rec.Code/100 != 2 {
		t.Fatalf("upsert edit: %d %s", rec.Code, rec.Body.String())
	}
	if msg := getChatMsg(t, e, base, doneId); msg.Text != "done: edited" {
		t.Fatalf("upsert edit did not land: text = %q", msg.Text)
	}
	if ids := unreadIds(); len(ids) != 0 {
		t.Errorf("upsert edit re-flagged the agent message: unread entries = %v", ids)
	}
}

// --- helpers ---------------------------------------------------------------

// setupChatFixture creates a space and a chat object on it: an object
// carrying a user type whose part shares the chat module (the
// production shape is the chat/v1 bundle; the test mints a plain type).
func setupChatFixture(t *testing.T, e http.Handler) (spaceId, objectId string) {
	t.Helper()

	rec := doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"ChatTest"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create space: %d %s", rec.Code, rec.Body.String())
	}
	var sp api.SpaceInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &sp); err != nil {
		t.Fatalf("decode space: %v", err)
	}
	spaceId = sp.Id

	objectId = mustCreateModuleObject(t, e, spaceId, "chat")
	return spaceId, objectId
}

// chatMsg is the test-local decode target for a chat_messages record
// read back via /query. Writes now return api.ModifyResult, so the
// message body is always fetched through the query path.
type chatMsg struct {
	Id               string
	Creator          string
	CreatedAt        int64
	ModifiedAt       int64
	ReplyToMessageId string
	Agent            *api.ChatAgentMeta
	Text             string
	Mentions         []string
	Attachments      map[string]api.ChatAttachment
	Context          *api.ChatMessageContext
	Control          *api.ChatMessageControl
	Reactions        map[string]map[string]int64
	Unread           bool
}

// chatSend posts a message and returns the read-back record. recordIds[0]
// from the ModifyResult is the server-derived message id, which we
// re-query to surface creator/createdAt/replyTo/etc.
func chatSend(t *testing.T, e http.Handler, base, text, replyTo string) chatMsg {
	t.Helper()
	body := fmt.Sprintf(`{"text":%q`, text)
	if replyTo != "" {
		body += fmt.Sprintf(`,"replyToMessageId":%q`, replyTo)
	}
	body += `}`
	rec := doJSON(t, e, http.MethodPost, base+"/chat/messages", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send %q: %d %s", text, rec.Code, rec.Body.String())
	}
	res := decodeModifyResult(t, rec.Body.Bytes())
	if res.VersionId == "" {
		t.Errorf("send %q: empty versionId in %+v", text, res)
	}
	if len(res.RecordIds) == 0 || res.RecordIds[0] == "" {
		t.Fatalf("send %q: no recordIds in %+v", text, res)
	}
	return getChatMsg(t, e, base, res.RecordIds[0])
}

// decodeModifyResult decodes a write response into api.ModifyResult.
func decodeModifyResult(t *testing.T, raw []byte) api.ModifyResult {
	t.Helper()
	var res api.ModifyResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("decode ModifyResult: %v\nraw=%s", err, raw)
	}
	return res
}

// getChatMsg queries one message by id and returns it; fails if absent.
func getChatMsg(t *testing.T, e http.Handler, base, id string) chatMsg {
	t.Helper()
	for _, m := range chatList(t, e, base).Messages {
		if m.Id == id {
			return m
		}
	}
	t.Fatalf("getChatMsg: message %s not found", id)
	return chatMsg{}
}

// chatListResp is the read-back message list, materialised via POST
// /v1/spaces/:id/query with dataset=chat_messages.
type chatListResp struct {
	Messages []chatMsg
}

func chatList(t *testing.T, e http.Handler, base string) chatListResp {
	t.Helper()
	parts := strings.SplitN(strings.TrimPrefix(base, "/v1/spaces/"), "/objects/", 2)
	if len(parts) != 2 {
		t.Fatalf("chatList: cannot parse spaceId/objectId from %q", base)
	}
	spaceId, objectId := parts[0], parts[1]
	body, _ := json.Marshal(map[string]any{
		"objectId": objectId,
		"dataset":  "chat_messages",
		"sort":     []string{"_ver.id"},
	})
	rec := doJSON(t, e, http.MethodPost, "/v1/spaces/"+spaceId+"/query", string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("query chat: %d %s", rec.Code, rec.Body.String())
	}
	var qr struct {
		Records []json.RawMessage `json:"records"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &qr); err != nil {
		t.Fatalf("decode query: %v", err)
	}
	out := chatListResp{Messages: make([]chatMsg, 0, len(qr.Records))}
	for _, raw := range qr.Records {
		out.Messages = append(out.Messages, decodeChatMsg(t, raw))
	}
	return out
}

// decodeChatMsg rehydrates one record from the query wire shape into
// chatMsg. Server-stamped times are instants — `{"$date": "<RFC 3339>"}`
// — including the reaction leaves, which store the moment an account
// reacted. Reactions ship in storage layout (emoji → {accountId: ts}) —
// the same shape the write path no longer transposes.
func decodeChatMsg(t *testing.T, raw []byte) chatMsg {
	t.Helper()
	var f struct {
		Id               string                        `json:"id"`
		Creator          string                        `json:"creator"`
		CreatedAt        extDate                       `json:"createdAt"`
		ModifiedAt       extDate                       `json:"modifiedAt"`
		ReplyToMessageId string                        `json:"replyToMessageId"`
		Agent            *api.ChatAgentMeta            `json:"agent"`
		Text             string                        `json:"text"`
		Mentions         []string                      `json:"mentions"`
		Attachments      map[string]api.ChatAttachment `json:"attachments"`
		Context          *api.ChatMessageContext       `json:"context"`
		Control          *api.ChatMessageControl       `json:"control"`
		Reactions        map[string]map[string]extDate `json:"reactions"`
		Unread           bool                          `json:"unread"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("decode message: %v\nraw=%s", err, raw)
	}
	var reactions map[string]map[string]int64
	if len(f.Reactions) > 0 {
		reactions = make(map[string]map[string]int64, len(f.Reactions))
		for emoji, byAcct := range f.Reactions {
			inner := make(map[string]int64, len(byAcct))
			for acct, ts := range byAcct {
				inner[acct] = ts.seconds()
			}
			reactions[emoji] = inner
		}
	}
	return chatMsg{
		Id:               f.Id,
		Creator:          f.Creator,
		CreatedAt:        f.CreatedAt.seconds(),
		ModifiedAt:       f.ModifiedAt.seconds(),
		ReplyToMessageId: f.ReplyToMessageId,
		Agent:            f.Agent,
		Text:             f.Text,
		Mentions:         f.Mentions,
		Attachments:      f.Attachments,
		Context:          f.Context,
		Control:          f.Control,
		Reactions:        reactions,
		Unread:           f.Unread,
	}
}

// extDate decodes an extended-JSON instant — `{"$date": "<RFC 3339>"}`,
// or `{"$date": <unix millis>}` for years outside RFC 3339's range.
type extDate struct {
	iso    string
	millis float64
}

func (d *extDate) UnmarshalJSON(raw []byte) error {
	var obj struct {
		Date json.RawMessage `json:"$date"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return err
	}
	if len(obj.Date) == 0 {
		return nil // absent or null — a zero stamp, not a decode failure
	}
	if err := json.Unmarshal(obj.Date, &d.iso); err == nil {
		return nil
	}
	return json.Unmarshal(obj.Date, &d.millis)
}

// seconds renders the instant as unix seconds — what the chat tests
// compare, since the stamps come from a change's second-resolution
// timestamp. Zero for an absent stamp.
func (d extDate) seconds() int64 {
	if d.iso != "" {
		ts, err := time.Parse(time.RFC3339, d.iso)
		if err != nil {
			return 0
		}
		return ts.Unix()
	}
	return int64(d.millis) / 1000
}

func TestServer_Chat_EditAttachments(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)

	spaceId, objectId := setupChatFixture(t, e)
	base := "/v1/spaces/" + spaceId + "/objects/" + objectId

	send := func(body string) string {
		t.Helper()
		rec := doJSON(t, e, http.MethodPost, base+"/chat/messages", body)
		if rec.Code != http.StatusCreated {
			t.Fatalf("send: %d %s", rec.Code, rec.Body.String())
		}
		return decodeModifyResult(t, rec.Body.Bytes()).RecordIds[0]
	}
	patch := func(id, body string, want int) api.ErrorEnvelope {
		t.Helper()
		rec := doJSON(t, e, http.MethodPatch, base+"/chat/messages/"+id, body)
		if rec.Code != want {
			t.Fatalf("PATCH %s: %d %s, want %d", body, rec.Code, rec.Body.String(), want)
		}
		var env api.ErrorEnvelope
		if want != http.StatusOK {
			_ = json.Unmarshal(rec.Body.Bytes(), &env)
		}
		return env
	}

	id := send(`{"text":"hi","attachments":{"a1":{"type":"link","link":"https://example.com/a"}}}`)

	t.Run("absent leaves attachments", func(t *testing.T) {
		patch(id, `{"text":"hi edited"}`, http.StatusOK)
		msg := getChatMsg(t, e, base, id)
		if msg.Text != "hi edited" || len(msg.Attachments) != 1 || msg.Attachments["a1"].Link != "https://example.com/a" {
			t.Errorf("got %+v", msg)
		}
	})

	t.Run("replace", func(t *testing.T) {
		patch(id, `{"text":"hi edited","attachments":{"b1":{"type":"image","link":"https://example.com/b.png"},"b2":{"type":"link","link":"any://x/y"}}}`, http.StatusOK)
		msg := getChatMsg(t, e, base, id)
		if len(msg.Attachments) != 2 {
			t.Fatalf("attachments = %+v, want b1, b2", msg.Attachments)
		}
		if _, ok := msg.Attachments["a1"]; ok {
			t.Errorf("a1 survived a replace: %+v", msg.Attachments)
		}
		if a := msg.Attachments["b1"]; a.Type != "image" || a.Link != "https://example.com/b.png" {
			t.Errorf("b1 = %+v", a)
		}
	})

	t.Run("attachments only, empty text", func(t *testing.T) {
		patch(id, `{"text":""}`, http.StatusOK)
		msg := getChatMsg(t, e, base, id)
		if msg.Text != "" || len(msg.Attachments) != 2 {
			t.Errorf("got %+v", msg)
		}
		// The kept attachments are re-written in the same change, so a
		// concurrent edit removing them can't win one path but not both.
		body, _ := json.Marshal(map[string]any{"objectId": objectId, "dataset": "chat_messages", "filter": map[string]any{"id": id}})
		rec := doJSON(t, e, http.MethodPost, "/v1/spaces/"+spaceId+"/query", string(body))
		var qr struct {
			Records []struct {
				Ver map[string]any `json:"_ver"`
			} `json:"records"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &qr); err != nil || len(qr.Records) != 1 {
			t.Fatalf("query: %d %s", rec.Code, rec.Body.String())
		}
		if v := qr.Records[0].Ver; v["text"] == nil || v["attachments"] != v["text"] {
			t.Errorf("_ver.attachments = %v, _ver.text = %v; want the same change", v["attachments"], v["text"])
		}
		patch(id, `{"text":"","attachments":{"c1":{"type":"link","link":"https://example.com/c"}}}`, http.StatusOK)
		if msg := getChatMsg(t, e, base, id); len(msg.Attachments) != 1 || msg.Attachments["c1"].Type != "link" {
			t.Errorf("got %+v", msg)
		}
	})

	t.Run("empty text and no attachments", func(t *testing.T) {
		env := patch(id, `{"text":"","attachments":{}}`, http.StatusBadRequest)
		if env.Error.Code != api.ErrChatTextRequired {
			t.Errorf("code = %q, want %q", env.Error.Code, api.ErrChatTextRequired)
		}
		plain := send(`{"text":"plain"}`)
		env = patch(plain, `{"text":""}`, http.StatusBadRequest)
		if env.Error.Code != api.ErrChatTextRequired {
			t.Errorf("code = %q, want %q", env.Error.Code, api.ErrChatTextRequired)
		}
	})

	t.Run("remove all with text", func(t *testing.T) {
		patch(id, `{"text":"caption back","attachments":{}}`, http.StatusOK)
		msg := getChatMsg(t, e, base, id)
		if msg.Text != "caption back" || len(msg.Attachments) != 0 {
			t.Errorf("got %+v", msg)
		}
	})

	t.Run("invalid attachments", func(t *testing.T) {
		env := patch(id, `{"text":"x","attachments":{"bad id":{"type":"link","link":"https://e"}}}`, http.StatusBadRequest)
		if env.Error.Code != api.ErrChatAttachmentsInvalid {
			t.Errorf("code = %q, want %q", env.Error.Code, api.ErrChatAttachmentsInvalid)
		}
		patch(id, `{"text":"x","attachments":{"a1":{"type":"link","link":"https://e","order":1}}}`, http.StatusBadRequest)
		for _, body := range []string{`{"text":"x","attachments":[]}`, `{"text":"x","attachments":{"a1":{"type":5,"link":"https://e"}}}`} {
			env := patch(id, body, http.StatusBadRequest)
			if !strings.Contains(env.Error.Message, "attachments") || strings.Contains(env.Error.Message, "must be a JSON object") {
				t.Errorf("%s: message %q doesn't name the attachments field", body, env.Error.Message)
			}
		}
	})

	t.Run("null attachments refused", func(t *testing.T) {
		withAtt := send(`{"text":"cap","attachments":{"a1":{"type":"link","link":"https://example.com/a"}}}`)
		patch(withAtt, `{"text":"x","attachments":null}`, http.StatusBadRequest)
		if msg := getChatMsg(t, e, base, withAtt); msg.Text != "cap" || len(msg.Attachments) != 1 {
			t.Errorf("refused edit landed: %+v", msg)
		}
	})

	t.Run("raw modify can't empty a message", func(t *testing.T) {
		plain := send(`{"text":"plain"}`)
		withAtt := send(`{"text":"","attachments":{"a1":{"type":"link","link":"https://example.com/a"}}}`)
		modify := func(id, ops string) {
			t.Helper()
			body := `{"objectId":"` + objectId + `","dataset":"chat_messages","records":[{"id":"` + id + `","ops":` + ops + `}]}`
			doJSON(t, e, http.MethodPost, "/v1/spaces/"+spaceId+"/modify", body)
		}
		modify(plain, `[{"type":"$set","path":"text","value":"plain 2"}]`)
		if msg := getChatMsg(t, e, base, plain); msg.Text != "plain 2" {
			t.Fatalf("control edit through /modify didn't land: %+v", msg)
		}
		modify(plain, `[{"type":"$set","path":"text","value":""}]`)
		modify(withAtt, `[{"type":"$unset","path":"attachments"}]`)
		// A third op that fails on its own must not let the empty text land.
		modify(plain, `[{"type":"$set","path":"text","value":""},`+
			`{"type":"$set","path":"attachments","value":{"a1":{"type":"link","link":"https://example.com/a"}}},`+
			`{"type":"$set","path":"text","value":"`+strings.Repeat("x", 33*1024)+`"}]`)
		if msg := getChatMsg(t, e, base, plain); msg.Text != "plain 2" {
			t.Errorf("plain message emptied: %+v", msg)
		}
		if msg := getChatMsg(t, e, base, withAtt); len(msg.Attachments) != 1 {
			t.Errorf("attachment-only message emptied: %+v", msg)
		}
	})

	t.Run("text required", func(t *testing.T) {
		withAtt := send(`{"text":"cap","attachments":{"a1":{"type":"link","link":"https://example.com/a"}}}`)
		for _, body := range []string{`{"attachments":{"b1":{"type":"link","link":"https://example.com/b"}}}`, `{}`, ``} {
			env := patch(withAtt, body, http.StatusBadRequest)
			if env.Error.Code != api.ErrChatTextRequired {
				t.Errorf("%q: code = %q, want %q", body, env.Error.Code, api.ErrChatTextRequired)
			}
		}
		if msg := getChatMsg(t, e, base, withAtt); msg.Text != "cap" || msg.Attachments["a1"].Link == "" {
			t.Errorf("caption or attachment lost: %+v", msg)
		}
	})
}
