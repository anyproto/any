package server

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/client"
	"github.com/anyproto/any/internal/config"
)

// filledSpace makes a space with one of everything a tool works with, each
// carrying text, and returns the ids by the name of their path parameter.
func (s *tokenServer) filledSpace(t *testing.T, app map[string]string, text string) map[string]string {
	t.Helper()
	id := s.space(t, text, app)
	base := "/v1/spaces/" + id
	post := func(path, body, field string) string {
		t.Helper()
		out := s.ok(t, http.MethodPost, base+path, strings.ReplaceAll(body, "TEXT", text), app)
		require.IsType(t, "", out[field], "%s: %v", path, out)
		return out[field].(string)
	}
	ids := map[string]string{"spaceId": id, "collection": "editor_blocks", "emoji": "x", "dataset": "chat_messages", "identity": s.d.account}
	ids["typeId"] = post("/types", `{"name":"TEXT","xKey":"note","layout":{"type":"page"}}`, "typeId")
	typePath := "/types/" + ids["typeId"]
	ids["propId"] = post(typePath+"/properties", `{"name":"mood","xKey":"mood","kind":"string"}`, "propId")
	ids["partId"] = post(typePath+"/parts", `{"key":"body","name":"TEXT","datasets":[{"module":"editor"}]}`, "partId")
	post(typePath+"/parts", `{"key":"chat","name":"TEXT","datasets":[{"module":"chat"}]}`, "partId")
	post(typePath+"/parts", `{"key":"lab","name":"TEXT","datasets":[{"key":"rows","shared":true,"idRule":"user","fields":[{"key":"label","kind":"string","mutableBy":"any"},{"key":"note","kind":"string"}]}]}`, "partId")
	ids["rows"] = ids["typeId"] + "_rows"
	ids["collectionId"] = post("/collections", `{"name":"TEXT","xKey":"shelf"}`, "collectionId")
	ids["shelfPropId"] = post("/collections/"+ids["collectionId"]+"/properties", `{"name":"TEXT","xKey":"row","kind":"string"}`, "propId")
	ids["objectId"] = post("/objects", `{"type":"`+ids["typeId"]+`","initialProperties":{"any":{"name":"TEXT"},"`+ids["typeId"]+`":{"`+ids["propId"]+`":"TEXT"}}}`, "objectId")
	object := "/objects/" + ids["objectId"]
	first := func(path, body string) string {
		t.Helper()
		out := s.ok(t, http.MethodPost, base+object+path, strings.ReplaceAll(body, "TEXT", text), app)
		require.NotEmpty(t, out["recordIds"], "%s: %v", path, out)
		return out["recordIds"].([]any)[0].(string)
	}
	// An agent's finished message counts as unread for its own author.
	ids["msgId"] = first("/chat/messages", `{"text":"TEXT","agent":{"name":"bao","done":true}}`)
	first("/chat/messages/"+ids["msgId"]+"/reactions/x", "")
	ids["lateMsgId"] = first("/chat/messages", `{"text":"TEXT"}`)
	ids["blockId"] = first("/editor/editor_blocks/blocks", `{"type":"paragraph","text":"TEXT"}`)
	s.ok(t, http.MethodPost, base+"/upsert", `{"objectId":"`+ids["objectId"]+`","dataset":"`+ids["rows"]+`","records":[{"id":"one","fields":{"label":"`+text+`"}}]}`, app)
	ids["fileId"] = post(object+"/files?name="+url.QueryEscape(text), `{"file":"TEXT"}`, "fileId")
	ids["bundleId"] = "test%2Fv1"
	bundle := s.ok(t, http.MethodPost, base+"/bundles", `{"id":"test/v1","rootType":"page","rootProperties":{"any":{"name":"`+text+`"}}}`, app)
	ids["rootId"] = bundle["bundle"].(map[string]any)["rootId"].(string)
	ids["version"] = s.ok(t, http.MethodGet, base+object+"/history", "", app)["changes"].([]any)[0].(map[string]any)["version"].(string)
	defs := s.ok(t, http.MethodGet, base+typePath+"/datasets", "", app)["datasets"].([]any)
	last := defs[len(defs)-1].(map[string]any)
	ids["defId"], ids["fieldId"] = last["id"].(string), last["fields"].([]any)[0].(map[string]any)["id"].(string)
	ids["indexId"] = post(typePath+"/datasets/"+ids["defId"]+"/indexes", `{"key":"note","fields":["note"]}`, "indexDefId")
	ids["recordId"] = ids["msgId"]
	// The unread flags of the rows come a moment after the message.
	require.Eventually(t, func() bool {
		return strings.Contains(s.call(t, http.MethodGet, base+object, "", app).Body.String(), `"unreadCount"`)
	}, 10*time.Second, 10*time.Millisecond)
	return ids
}

// foreignCalls are the calls a tool makes in one space, without the
// "/v1/spaces/:spaceId" they begin with. A name after a colon stands for the
// id of that name, in the path, the query and the body.
var foreignCalls = []string{
	`GET /objects/:objectId/history?dataset=chat_messages&recordId=:msgId`,
	`GET /objects/:objectId/history/diff?version=:version`,
	`GET /objects/:objectId/history/diff?version=:version&base=:version&dataset=chat_messages&recordIds=:msgId`,
	`GET /objects/:objectId/history/:version?dataset=chat_messages`,
	`GET /files?objectId=:objectId`,
	`POST /objects {"type":":typeId"}`,
	`POST /objects {"type":"page","collections":[":collectionId"]}`,
	`POST /objects {"type":":typeId","initialProperties":{":typeId":{":propId":"x"}}}`,
	`POST /objects {"from":":objectId"}`,
	`POST /objects/query {"filter":{"id":":objectId"}}`,
	`POST /objects/query/subscribe {"filter":{"id":":objectId"}}`,
	`POST /objects/aggregate {"pipeline":[{"$match":{"id":":objectId"}}]}`,
	`POST /properties/:objectId/set/:typeId {"patch":{":propId":"x"}}`,
	`POST /objects/:objectId/editor/:collection/blocks {"type":"paragraph","text":"y"}`,
	`PATCH /objects/:objectId/editor/:collection/blocks/:blockId {"set":{"text":"x"}}`,
	`POST /objects/:objectId/editor/:collection/markdown/append {"content":"end"}`,
	`PATCH /objects/:objectId/editor/:collection/markdown {"edits":[{"oldText":"end","newText":"tail"}]}`,
	`PUT /objects/:objectId/editor/:collection/markdown {"content":"x"}`,
	`POST /objects/:objectId/chat/messages {"text":"x","replyToMessageId":":msgId"}`,
	`POST /objects/:objectId/chat/messages {"text":"x","context":{"spaceId":":spaceId","objectId":":objectId"}}`,
	`POST /objects/:objectId/chat/messages {"text":"x","attachments":{"a":{"type":"object","link":"any://o/:spaceId/:objectId"}}}`,
	`PATCH /objects/:objectId/chat/messages/:msgId {"text":"x"}`,
	`POST /objects/:objectId/files?name=x {"file":"x"}`,
	`POST /objects/:objectId/files?name=x&variant=thumb&variantOf=:fileId {"file":"x"}`,
	`POST /objects/:objectId/files/query {}`,
	`POST /objects/:objectId/files/query/subscribe {}`,
	`POST /query {"objectId":":objectId","dataset":"chat_messages"}`,
	`POST /query {"objectId":":objectId","dataset":"editor_blocks"}`,
	`POST /query/subscribe {"objectId":":objectId","dataset":"chat_messages"}`,
	`POST /aggregate {"objectId":":objectId","dataset":"chat_messages","pipeline":[{"$match":{}}]}`,
	`POST /datasets/query {"dataset":":rows"}`,
	`POST /datasets/query/subscribe {"dataset":":rows"}`,
	`POST /datasets/aggregate {"dataset":":rows","pipeline":[{"$match":{}}]}`,
	`POST /modify {"objectId":":objectId","dataset":"objects","records":[{"id":":objectId","ops":[{"type":"$set","path":"any.name","value":"x"}]}]}`,
	`POST /modify {"objectId":":objectId","dataset":"chat_messages","scope":"local","records":[{"id":":msgId","ops":[{"type":"$set","path":"unread","value":false}]}]}`,
	`POST /modify {"objectId":":objectId","dataset":"chat_messages","records":[{"id":":msgId","ops":[{"type":"$set","path":"text","value":"x"}]}]}`,
	`POST /modify {"objectId":":objectId","dataset":"editor_blocks","records":[{"id":":blockId","ops":[{"type":"$set","path":"text","value":"x"}]}]}`,
	`POST /modify {"objectId":":objectId","dataset":":rows","records":[{"id":"one","ops":[{"type":"$set","path":"label","value":"x"}]}]}`,
	`POST /upsert {"objectId":":objectId","dataset":":rows","records":[{"id":"one","fields":{"label":"x"}}]}`,
	`POST /search {"query":"filled"}`,
	`POST /search {"query":"filled","filter":{"objectId":":objectId"}}`,
	`PATCH  {"name":"x"}`,
	`POST /types {"name":"x","xKey":"x"}`,
	`PATCH /types/:typeId {"name":"x"}`,
	`POST /types/:typeId/properties {"name":"x","xKey":"x","kind":"string"}`,
	`PATCH /types/:typeId/properties/:propId {"set":{"name":"x"}}`,
	`POST /types/:typeId/parts {"key":"x","name":"x","datasets":[{"key":"more","fields":[{"key":"label","kind":"string"}]}]}`,
	`PATCH /types/:typeId/parts/:partId {"set":{"name":"x"}}`,
	`POST /types/:typeId/parts/:partId/datasets {"key":"extra","fields":[{"key":"label","kind":"string"}]}`,
	`PATCH /types/:typeId/datasets/:defId {"set":{"displayName":"x"}}`,
	`POST /types/:typeId/datasets/:defId/fields {"key":"x","kind":"string"}`,
	`PATCH /types/:typeId/datasets/:defId/fields/:fieldId {"set":{"name":"x"}}`,
	`POST /types/:typeId/datasets/:defId/indexes {"key":"more","fields":["-note"]}`,
	`POST /collections {"name":"x","xKey":"box","parentId":":collectionId"}`,
	`PATCH /collections/:collectionId {"name":"x"}`,
	`POST /collections/:collectionId/properties {"name":"x","xKey":"x","kind":"string"}`,
	`PATCH /collections/:collectionId/properties/:shelfPropId {"set":{"name":"x"}}`,
	`DELETE /collections/:collectionId/properties/:shelfPropId`,
	`POST /bundles {"id":"a/v1","rootType":":typeId"}`,
	`POST /bundles {"id":"b/v1","rootType":"page","rootCollections":[":collectionId"]}`,
	`POST /bundles {"id":"c/v1","rootType":":typeId","rootProperties":{":typeId":{":propId":"x"}}}`,
	`POST /bundles/:bundleId/children {"seed":"a","type":":typeId"}`,
	`POST /bundles/:bundleId/children {"seed":"b","type":"page","collections":[":collectionId"]}`,
	`POST /bundles/:bundleId/resolve {"loserRootId":":rootId"}`,
	`POST /delete-records {"objectId":":objectId","dataset":"chat_messages","recordIds":[":lateMsgId"]}`,
	`POST /delete-records {"objectId":":objectId","dataset":"editor_blocks","recordIds":[":blockId"]}`,
	`POST /delete-records {"objectId":":objectId","dataset":":rows","recordIds":["one"]}`,
}

var idName = regexp.MustCompile(`:[a-zA-Z]+`)

// contents is all that a change to the space would show in.
func (s *tokenServer) contents(t *testing.T, app, ids map[string]string) string {
	t.Helper()
	var out strings.Builder
	for _, call := range []string{
		"GET ", "GET /types?includeHidden=true", "GET /types/:typeId", "GET /types/:typeId/properties", "GET /types/:typeId/parts",
		"GET /types/:typeId/datasets", "GET /collections?includeHidden=true", "GET /collections/:collectionId/properties",
		"GET /bundles", "GET /files", "GET /objects/:objectId/history", `POST /objects/query {"sort":["id"]}`,
		`POST /query {"objectId":":objectId","dataset":"chat_messages","includeDeleted":true}`,
		`POST /query {"objectId":":objectId","dataset":"editor_blocks","includeDeleted":true}`,
		`POST /datasets/query {"dataset":":rows"}`,
	} {
		rec := s.callSpace(t.Context(), ids["spaceId"], fillIds(call, ids), app)
		require.Equal(t, http.StatusOK, rec.Code, "%s: %s", call, rec.Body)
		fmt.Fprintf(&out, "%s\n%s\n", call, rec.Body)
	}
	// What is unread, before it shows in the rows.
	sp, err := s.d.sdk.Spaces().Get(t.Context(), ids["spaceId"])
	require.NoError(t, err)
	unread, _, err := sp.ReadState().UnreadSnapshot(t.Context(), ids["objectId"])
	require.NoError(t, err)
	fmt.Fprintf(&out, "unread: %v\n", unread)
	return out.String()
}

func fillIds(call string, ids map[string]string) string {
	return idName.ReplaceAllStringFunc(call, func(name string) string { return cmp.Or(ids[name[1:]], name) })
}

// callSpace makes a call as foreignCalls writes them.
func (s *tokenServer) callSpace(ctx context.Context, spaceId, call string, headers map[string]string) *httptest.ResponseRecorder {
	method, rest, _ := strings.Cut(call, " ")
	path, body, _ := strings.Cut(rest, " ")
	req := httptest.NewRequestWithContext(ctx, method, "/v1/spaces/"+spaceId+path, strings.NewReader(body))
	req.Host = "127.0.0.1:2046"
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	req.Header.Set(echo.HeaderAuthorization, headers[echo.HeaderAuthorization])
	rec := httptest.NewRecorder()
	s.e.ServeHTTP(rec, req)
	return rec
}

// TestKey_ForeignIds: a key that writes one space sends the ids of another,
// one at a time and all at once, wherever a call takes an id. No reply has the
// other space's content or an id that was not sent, and nothing changes there.
func TestKey_ForeignIds(t *testing.T) {
	s := newTokenServer(t, config.ModeStandalone, true)
	s.d.cfg.Index.Enabled, s.d.cfg.Index.Embedder = true, "none"
	s.login(t, `{}`)
	app := bearer(s.d.tokens.issue(&apiToken{}))
	own, other := s.filledSpace(t, app, "filled OWNTEXT"), s.filledSpace(t, app, "filled SECRET")
	key, _ := s.key(t, oneSpace(own["spaceId"], "write"))
	before := s.contents(t, app, other)
	for _, ids := range []map[string]string{own, other} {
		require.Eventually(t, func() bool {
			rec := s.call(t, http.MethodPost, "/v1/spaces/"+ids["spaceId"]+"/search", `{"query":"filled"}`, app)
			return strings.Contains(rec.Body.String(), ids["objectId"])
		}, 30*time.Second, 20*time.Millisecond, "the search index never had the space")
	}

	// Every other route of a space is called without a query and a body: a new
	// one that needs either fails here until foreignCalls has it.
	calls := slices.Clone(foreignCalls)
	for _, route := range slices.Sorted(maps.Keys(routeAccessRules)) {
		method, path, inSpace := strings.Cut(route, " /v1/spaces/:spaceId")
		bare := method + " " + path
		listed := func(call string) bool {
			rest, found := strings.CutPrefix(strings.Replace(call, ":shelfPropId", ":propId", 1), bare)
			return found && (rest == "" || rest[0] == ' ' || rest[0] == '?')
		}
		if inSpace && isSpaceRule(routeAccessRules[route]) && !slices.ContainsFunc(foreignCalls, listed) {
			calls = append(calls, bare)
		}
	}
	// Deletes come last, and what is inside before what holds it.
	deletes := func(call string) bool { return strings.HasPrefix(call, "DELETE ") }
	last := func(call string) int {
		if deletes(call) {
			return 100 - strings.Count(call, "/")
		}
		return 0
	}
	slices.SortStableFunc(calls, func(a, b string) int { return last(a) - last(b) })

	for _, call := range calls {
		var names []string
		for _, name := range idName.FindAllString(call, -1) {
			if name = name[1:]; own[name] != other[name] && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
		// The foreign ids come first: once a call has created something, the
		// next one like it is not judged by its ids. Deletes go the other way.
		tries := slices.Collect(slices.Chunk(names, 1))
		if len(names) > 1 {
			tries = append(tries, names)
		}
		tries = append(tries, nil)
		if deletes(call) {
			slices.Reverse(tries)
		}
		for _, foreign := range tries {
			ids := maps.Clone(own)
			for _, name := range foreign {
				ids[name] = other[name]
			}
			ctx, cancel := t.Context(), func() {}
			if strings.Contains(call, "/subscribe") {
				ctx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
			}
			rec := s.callSpace(ctx, own["spaceId"], fillIds(call, ids), key)
			cancel()
			what := fmt.Sprintf("%s with foreign %v: %d %s", call, foreign, rec.Code, rec.Body)
			assert.NotContains(t, rec.Body.String(), "SECRET", what)
			for _, name := range []string{"propId", "shelfPropId", "partId", "defId", "fieldId", "fileId", "version"} {
				if ids[name] != other[name] { // the call does not send it
					assert.NotContains(t, rec.Body.String(), other[name], what)
				}
			}
			assert.NotEqual(t, http.StatusInternalServerError, rec.Code, what)
			assert.Empty(t, refusal(rec), "the check let it through, so the handler has to refuse: %s", what)
			switch {
			case foreign != nil:
			case strings.Contains(call, "/resolve "):
				assert.Equal(t, http.StatusConflict, rec.Code, "a root is a loser only after a second device: %s", what)
			default:
				assert.Equal(t, 2, rec.Code/100, what)
				assert.NotContains(t, rec.Body.String(), "rejections", what)
			}
		}
	}
	assert.Equal(t, before, s.contents(t, app, other))

	// Without the check these answer 204 and clear the other chat's badge.
	for _, call := range []string{"/read-all", "/messages/" + other["msgId"] + "/reactions-read"} {
		rec := s.callSpace(t.Context(), own["spaceId"], "POST /objects/"+other["objectId"]+"/chat"+call, key)
		assert.Equal(t, http.StatusNotFound, rec.Code, call)
	}

	// A stream on an object of the other space opens empty and stays empty.
	srv := httptest.NewServer(s.e)
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel() // before Close, which waits for the streams
	watch := func(spaceId string, headers map[string]string) (<-chan client.SSEFrame, <-chan error) {
		body := fillIds(`{"objectId":":objectId","dataset":"chat_messages"}`, other)
		return openStream(ctx, clientOf(srv, headers).StreamQuerySubscribe, spaceId, body)
	}
	theirs, theirsDone := watch(other["spaceId"], app)
	ours, oursDone := watch(own["spaceId"], key)
	assert.NotEmpty(t, readSnapshot(t, theirs).Records)
	assert.Empty(t, readSnapshot(t, ours).Records)
	s.callSpace(ctx, other["spaceId"], fillIds(`POST /objects/:objectId/chat/messages {"text":"late"}`, other), app)
	assert.Equal(t, "changes", waitFrame(t, theirs, 10*time.Second).Event)
	assert.Never(t, func() bool { return len(ours) > 0 }, 300*time.Millisecond, 10*time.Millisecond)
	cancel()
	<-theirsDone
	<-oursDone
}
