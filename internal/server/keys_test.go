package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anyproto/any-store/v2/anyenc"
	"github.com/anyproto/any-sync/app/logger"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
	"github.com/anyproto/any/internal/config"
)

// newKeyServer is an offline server that requires tokens, with a fresh
// account open. app is a token with full access.
func newKeyServer(t *testing.T, mode string) (s *tokenServer, app map[string]string) {
	t.Helper()
	s = newTokenServer(t, mode, true)
	s.login(t, `{}`)
	return s, bearer(s.d.tokens.issue(&apiToken{}))
}

// ok makes a call that has to succeed and returns the decoded reply.
func (s *tokenServer) ok(t testing.TB, method, path, body string, headers map[string]string) map[string]any {
	t.Helper()
	rec := s.call(t, method, path, body, headers)
	require.Equal(t, 2, rec.Code/100, "%s %s: %d %s", method, path, rec.Code, rec.Body)
	out := map[string]any{}
	if rec.Body.Len() > 0 {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	}
	return out
}

func (s *tokenServer) space(t testing.TB, name string, headers map[string]string) string {
	t.Helper()
	return s.ok(t, http.MethodPost, "/v1/spaces", `{"name":"`+name+`"}`, headers)["id"].(string)
}

// key creates a key from the fields that follow the name.
func (s *tokenServer) key(t testing.TB, fields string) (headers map[string]string, id string) {
	t.Helper()
	made := s.ok(t, http.MethodPost, "/v1/keys", `{"name":"a tool"`+fields+`}`, s.owner)
	require.Regexp(t, "^[0-9a-f]{64}$", made["key"])
	return bearer(made["key"].(string)), made["id"].(string)
}

func oneSpace(spaceId, access string) string {
	return fmt.Sprintf(`,"spaces":[{"spaceId":%q,"access":%q}]`, spaceId, access)
}

// TestKey_EveryRoute sends every route of the access table a key for one
// space, on that space, on another and on the tech space, and the wider keys.
func TestKey_EveryRoute(t *testing.T) {
	for _, mode := range []string{config.ModeStandalone, config.ModeManaged} {
		s, app := newKeyServer(t, mode)
		own, other, tech := s.space(t, "own", app), s.space(t, "other", app), s.d.sdk.TechSpaceId()
		read, _ := s.key(t, oneSpace(own, "read"))
		write, _ := s.key(t, oneSpace(own, "write"))
		none, _ := s.key(t, "")
		allRead, _ := s.key(t, `,"allSpaces":"read"`)
		allWrite, _ := s.key(t, `,"allSpaces":"write"`)
		mixed, _ := s.key(t, `,"allSpaces":"write"`+oneSpace(own, "read"))
		full, _ := s.key(t, `,"fullAccess":true`)

		noOwner := forbidden
		if mode == config.ModeManaged {
			noOwner = noControl
		}
		for route, access := range routeAccessRules {
			method, pattern, _ := strings.Cut(route, " ")
			if strings.HasPrefix(pattern, "/ui") {
				continue // not registered
			}
			call := func(headers map[string]string, spaceId string) string {
				path := strings.NewReplacer(":spaceId", spaceId, ":usecaseId", "wiki", "/debug/pprof/*", "/debug/pprof/cmdline").Replace(pattern)
				body := `{"nope":1}` // a field no body has
				req := httptest.NewRequest(method, path, strings.NewReader(body))
				req.Host = "127.0.0.1:2046"
				req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
				req.Header.Set(echo.HeaderAuthorization, headers[echo.HeaderAuthorization])
				// The client has left: a stream ends, and nothing is done.
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				rec := httptest.NewRecorder()
				s.e.ServeHTTP(rec, req.WithContext(ctx))
				return refusal(rec)
			}
			// want: what a key gets that has no access to the space, one that
			// reads it, and one that writes it.
			var want [3]string
			switch access.rule {
			case accessPublic, accessAnyToken:
			case accessSpaceRead:
				want = [3]string{forbidden, "", ""}
			case accessSpaceWrite:
				want = [3]string{forbidden, forbidden, ""}
			case accessControl:
				want = [3]string{noOwner, noOwner, noOwner}
			default:
				want = [3]string{forbidden, forbidden, forbidden}
			}
			for name, c := range map[string]struct {
				key     map[string]string
				spaceId string
				want    string
			}{
				"no spaces":             {none, own, want[0]},
				"read, own":             {read, own, want[1]},
				"read, other":           {read, other, want[0]},
				"write, own":            {write, own, want[2]},
				"write, other":          {write, other, want[0]},
				"write, tech":           {write, tech, want[0]},
				"write, unknown":        {write, "nope", want[0]},
				"all spaces read":       {allRead, other, want[1]},
				"all spaces write":      {allWrite, other, want[2]},
				"all spaces, tech":      {allWrite, tech, want[0]},
				"all spaces, but one":   {mixed, own, want[1]},
				"all spaces, the other": {mixed, other, want[2]},
			} {
				assert.Equal(t, c.want, call(c.key, c.spaceId), "%s: %s", route, name)
			}
			wantFull := ""
			if access.rule == accessControl {
				wantFull = noOwner
			}
			assert.Equal(t, wantFull, call(full, other), "%s: full access", route)
		}
	}
}

func TestKey_Routes(t *testing.T) {
	s, app := newKeyServer(t, config.ModeManaged)
	own, other := s.space(t, "own", app), s.space(t, "other", app)

	long := strings.Repeat("a", 65)
	for body, code := range map[string]string{
		`{}`:                                    "request.missing_field",
		`{"name":" "}`:                          "request.missing_field",
		`{"name":"a","expiresAt":"now"}`:        "request.unknown_field",
		`{"name":"a","app":"Any"}`:              "request.invalid_field",
		`{"name":"a","app":"a_b"}`:              "request.invalid_field",
		`{"name":"a","app":"a b"}`:              "request.invalid_field",
		`{"name":"a","app":"a\n"}`:              "request.invalid_field",
		`{"name":"a","app":"` + long + `"}`:     "request.invalid_field",
		`{"name":"a","app":"any"}`:              "request.invalid_field",
		`{"name":"a","app":"any-ui"}`:           "request.invalid_field",
		`{"name":"a","app":"bao"}`:              "request.invalid_field",
		`{"name":"a","allSpaces":"all"}`:        "request.invalid_field",
		`{"name":"a"` + oneSpace(own, "") + `}`: "request.invalid_field",
		`{"name":"a","spaces":[{"spaceId":"` + own + `","access":"read"},{"spaceId":"` + own + `","access":"write"}]}`: "request.invalid_field",
		`{"name":"a","fullAccess":true,"allSpaces":"read"}`:                                                            "request.invalid_field",
		`{"name":"a","fullAccess":true` + oneSpace(own, "read") + `}`:                                                  "request.invalid_field",
		`{"name":"a"` + oneSpace("nope", "read") + `}`:                                                                 "space.not_found",
		`{"name":"a"` + oneSpace(s.d.sdk.TechSpaceId(), "read") + `}`:                                                  "space.not_found",
	} {
		rec := s.call(t, http.MethodPost, "/v1/keys", body, s.owner)
		assert.Equal(t, code, errCode(t, rec.Body.Bytes()), body)
	}
	assert.Equal(t, map[string]any{"keys": []any{}}, s.ok(t, http.MethodGet, "/v1/keys", "", s.owner))

	made := s.ok(t, http.MethodPost, "/v1/keys", `{"name":"Any Agents","app":"any-agents"`+oneSpace(own, "read")+`}`, s.owner)
	key, path := bearer(made["key"].(string)), "/v1/keys/"+made["id"].(string)
	delete(made, "key")
	assert.Equal(t, map[string]any{
		"id": made["id"], "name": "Any Agents", "app": "any-agents", "createdAt": made["createdAt"],
		"spaces": []any{map[string]any{"spaceId": own, "access": "read"}},
	}, made)
	listed := s.ok(t, http.MethodGet, "/v1/keys", "", s.owner)["keys"].([]any)
	assert.Equal(t, []any{made}, listed, "never used")

	me := s.ok(t, http.MethodGet, "/v1/keys/me", "", key)
	assert.NotEmpty(t, me["lastUsedAt"])
	delete(me, "lastUsedAt")
	assert.Equal(t, made, me)
	assert.Equal(t, map[string]any{"fullAccess": true}, s.ok(t, http.MethodGet, "/v1/keys/me", "", app))
	s.d.cfg.Auth.RequireTokens = false
	assert.Equal(t, invalid, refusal(s.call(t, http.MethodGet, "/v1/keys/me", "", nil)))
	s.d.cfg.Auth.RequireTokens = true

	// A change replaces the name and the access, from the next call on.
	read := func(spaceId string) string {
		return refusal(s.call(t, http.MethodGet, "/v1/spaces/"+spaceId, "", key))
	}
	require.Equal(t, []string{"", forbidden}, []string{read(own), read(other)})
	changed := s.ok(t, http.MethodPut, path, `{"name":"Agents"`+oneSpace(other, "write")+`}`, s.owner)
	assert.Equal(t, "Agents", changed["name"])
	assert.Equal(t, "any-agents", changed["app"])
	assert.Equal(t, made["createdAt"], changed["createdAt"])
	assert.Equal(t, []string{forbidden, ""}, []string{read(own), read(other)})
	for body, code := range map[string]string{
		`{"name":"Agents","app":"another"}`:              "request.unknown_field",
		`{"name":"Agents","allSpaces":"x"}`:              "request.invalid_field",
		`{"allSpaces":"read"}`:                           "request.missing_field",
		`{"name":"Agents"` + oneSpace("x", "read") + `}`: "space.not_found",
	} {
		rec := s.call(t, http.MethodPut, path, body, s.owner)
		assert.Equal(t, code, errCode(t, rec.Body.Bytes()), body)
	}
	assert.Equal(t, []string{forbidden, ""}, []string{read(own), read(other)}, "a refused change changes nothing")

	s.ok(t, http.MethodDelete, path, "", s.owner)
	assert.Equal(t, invalid, read(other))
	for _, method := range []string{http.MethodDelete, http.MethodPut} {
		rec := s.call(t, method, path, `{"name":"a"}`, s.owner)
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Equal(t, "key.not_found", errCode(t, rec.Body.Bytes()))
	}
}

// TestKey_Restart: the keys are there after a restart as they were, and a
// revoked one is not.
func TestKey_Restart(t *testing.T) {
	s, app := newKeyServer(t, config.ModeStandalone)
	own, other := s.space(t, "own", app), s.space(t, "other", app)
	key, id := s.key(t, oneSpace(own, "read"))
	revoked, revokedId := s.key(t, `,"allSpaces":"write"`)
	unused, _ := s.key(t, `,"fullAccess":true`)
	s.ok(t, http.MethodPut, "/v1/keys/"+id, `{"name":"renamed"`+oneSpace(other, "write")+`}`, s.owner)
	s.ok(t, http.MethodDelete, "/v1/keys/"+revokedId, "", s.owner)
	created := s.space(t, "made by the key", key)
	// A key that only reads: its last use is saved when the account closes.
	reader, _ := s.key(t, oneSpace(own, "read"))
	me := s.ok(t, http.MethodGet, "/v1/keys/me", "", reader)
	require.NotNil(t, me["lastUsedAt"])
	before := s.ok(t, http.MethodGet, "/v1/keys", "", s.owner)

	restart := func() {
		notOpen := func(when string) {
			for _, headers := range []map[string]string{key, revoked} {
				assert.Equal(t, unchecked, refusal(s.call(t, http.MethodGet, "/v1/keys/me", "", headers)), when)
			}
		}
		// A request that still runs holds the closing up.
		session, leave, closed := s.d.keys.Load().session, enterStraggler(t, s.d), make(chan struct{})
		go func() {
			s.d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
			close(closed)
		}()
		<-session.Done()
		notOpen("the account closes")
		leave()
		<-closed
		notOpen("no account is open")
		assert.Nil(t, s.d.keys.Load())
		identity, err := ResolveIdentity(s.d.cfg, s.d.root)
		require.NoError(t, err)
		_, err = s.d.bootAccount(identity, fileCredential(s.d.cfg, identity.WalletPath, walletSeed{}))
		require.NoError(t, err)
	}
	restart()
	after := s.ok(t, http.MethodGet, "/v1/keys", "", s.owner)
	assert.Equal(t, before, after)
	assert.Len(t, after["keys"], 3)
	assert.Contains(t, after["keys"], me)

	for spaceId, want := range map[string]string{own: forbidden, other: "", created: ""} {
		assert.Equal(t, want, refusal(s.call(t, http.MethodPatch, "/v1/spaces/"+spaceId, `{"name":"x"}`, key)))
	}
	assert.Equal(t, invalid, refusal(s.call(t, http.MethodGet, "/v1/spaces/"+own, "", revoked)))
	assert.Equal(t, http.StatusOK, s.call(t, http.MethodGet, "/v1/devices", "", unused).Code)

	// The end of a key is checked, though no route sets one.
	tok := s.d.keys.Load().byId(id)
	endIn := func(d time.Duration) string {
		rec, at := tok.key.record(), time.Now().Add(d)
		rec.ExpiresAt = &at
		require.NoError(t, s.d.keys.Load().save(t.Context(), rec, tok))
		return refusal(s.call(t, http.MethodGet, "/v1/keys/me", "", key))
	}
	assert.Empty(t, endIn(time.Hour))
	assert.Equal(t, invalid, endIn(-time.Second))
	restart()
	assert.Equal(t, invalid, refusal(s.call(t, http.MethodGet, "/v1/keys/me", "", key)), "the end is kept")

	// The text of a key is nowhere on disk. Windows locks the files of an open database.
	s.d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
	require.NoError(t, filepath.WalkDir(s.d.root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		for _, headers := range []map[string]string{key, revoked, unused} {
			assert.NotContains(t, string(raw), strings.TrimPrefix(headers[echo.HeaderAuthorization], "Bearer "), path)
		}
		return nil
	}))
}

// TestKey_NotReadable: no read or write by dataset name reaches the keys.
func TestKey_NotReadable(t *testing.T) {
	s, app := newKeyServer(t, config.ModeStandalone)
	own := s.space(t, "own", app)
	_, id := s.key(t, `,"allSpaces":"write"`)
	coll, err := s.d.sdk.Store().Collection(t.Context(), keysCollection)
	require.NoError(t, err)
	count, err := coll.Count(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, count, "the row is where this test looks")

	// A collection of an object is named "<object>_<dataset>".
	object := s.ok(t, http.MethodPost, "/v1/spaces/"+own+"/objects", `{"type":"page"}`, app)["objectId"].(string)
	prefix, suffix, _ := strings.Cut(keysCollection, "_")
	for _, target := range [][2]string{{object, keysCollection}, {prefix, suffix}} {
		for _, call := range []string{
			`POST /query {"objectId":"OBJECT","dataset":"DATASET"}`,
			`POST /aggregate {"objectId":"OBJECT","dataset":"DATASET","pipeline":[]}`,
			`POST /modify {"objectId":"OBJECT","dataset":"DATASET","records":[{"id":"ID","ops":[{"type":"$set","path":"name","value":"x"}]}]}`,
			`POST /upsert {"objectId":"OBJECT","dataset":"DATASET","records":[{"id":"ID","fields":{"name":"x"}}]}`,
			`POST /delete-records {"objectId":"OBJECT","dataset":"DATASET","recordIds":["ID"]}`,
			`POST /datasets/query {"dataset":"DATASET"}`,
			`POST /datasets/aggregate {"dataset":"DATASET","pipeline":[]}`,
		} {
			call = strings.NewReplacer("OBJECT", target[0], "DATASET", target[1], "ID", id).Replace(call)
			for _, spaceId := range []string{own, s.d.sdk.TechSpaceId()} {
				rec := s.callSpace(t.Context(), spaceId, call, app)
				assert.Equal(t, 4, rec.Code/100, "%s: %d %s", call, rec.Code, rec.Body)
			}
		}
	}
	for _, name := range []string{keysCollection, "l_" + keysCollection, "../" + keysCollection} {
		for _, call := range []string{"query", "get", "delete"} {
			body := `{"coll":{"name":"` + name + `","scope":"account"}` + map[string]string{"get": `,"id":"` + id + `"`, "delete": `,"filter":{}`}[call] + `}`
			rec := s.call(t, http.MethodPost, "/v1/local/"+call, body, app)
			assert.Equal(t, 4, rec.Code/100, "%s %s: %d %s", call, name, rec.Code, rec.Body)
		}
	}
	count, err = coll.Count(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	row, err := coll.FindId(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, "a tool", string(row.Value().GetStringBytes("name")))
	assert.Equal(t, anyenc.TypeString, row.Value().Get("hash").Type())
}

// clientOf calls srv with the token of these headers.
func clientOf(srv *httptest.Server, headers map[string]string) *client.Client {
	return client.New(strings.TrimPrefix(srv.URL, "http://"), 0).WithToken(strings.TrimPrefix(headers[echo.HeaderAuthorization], "Bearer "))
}

// TestKey_Streams: a revoked or changed key loses its open streams at once,
// with a reason, and nobody else's end.
func TestKey_Streams(t *testing.T) {
	s, app := newKeyServer(t, config.ModeManaged)
	own := s.space(t, "own", app)
	object := s.ok(t, http.MethodPost, "/v1/spaces/"+own+"/objects", `{"type":"page"}`, app)["objectId"].(string)
	srv := httptest.NewServer(s.e)
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// open starts one stream of each driver and returns their frames.
	open := func(headers map[string]string) map[string]chan client.SSEFrame {
		cl := clientOf(srv, headers)
		out := map[string]chan client.SSEFrame{}
		for name, stream := range map[string]func(fn func(client.SSEFrame) error) error{
			"objects": func(fn func(client.SSEFrame) error) error {
				return cl.StreamObjectsQuerySubscribe(ctx, own, []byte(`{}`), fn)
			},
			"members": func(fn func(client.SSEFrame) error) error { return cl.StreamSubscribeMembers(ctx, own, fn) },
			"files":   func(fn func(client.SSEFrame) error) error { return cl.StreamFileStatusSubscribe(ctx, own, fn) },
			"sync":    func(fn func(client.SSEFrame) error) error { return cl.StreamSyncStatusObject(ctx, own, object, fn) },
		} {
			frames := make(chan client.SSEFrame, 64)
			go func() {
				_ = stream(func(f client.SSEFrame) error { frames <- f; return nil })
				close(frames)
			}()
			require.Equal(t, "ready", waitFrame(t, frames, 10*time.Second).Event, name)
			out[name] = frames
		}
		return out
	}
	ends := func(streams map[string]chan client.SSEFrame) {
		t.Helper()
		for name, frames := range streams {
			last := waitFrame(t, frames, 10*time.Second)
			for last.Event == "snapshot" || last.Event == "changes" || last.Event == "status" {
				last = waitFrame(t, frames, 10*time.Second)
			}
			assert.Equal(t, "closed", last.Event, name)
			assert.JSONEq(t, `{"reason":"deauthorized"}`, string(last.Data), name)
		}
	}
	stay := func(streams map[string]chan client.SSEFrame) {
		t.Helper()
		added := s.ok(t, http.MethodPost, "/v1/spaces/"+own+"/objects", `{"type":"page"}`, app)
		awaitWindowedEvent(t, streams["objects"], added["objectId"].(string), windowedAdded)
	}

	revoked, revokedId := s.key(t, oneSpace(own, "read"))
	changed, changedId := s.key(t, oneSpace(own, "read"))
	kept, keptId := s.key(t, `,"allSpaces":"read"`)
	revokedStreams, changedStreams, keptStreams, appStreams := open(revoked), open(changed), open(kept), open(app)

	s.ok(t, http.MethodDelete, "/v1/keys/"+revokedId, "", s.owner)
	ends(revokedStreams)
	stay(changedStreams)
	s.ok(t, http.MethodPut, "/v1/keys/"+changedId, `{"name":"a tool"}`, s.owner)
	ends(changedStreams)
	stay(keptStreams)
	stay(appStreams)

	// The key changes on its own too, by its last use and by a space it
	// creates: its streams stay, and still end with it.
	s.d.keys.Load().saveLastUsed(ctx)
	s.space(t, "made by the key", kept)
	stay(keptStreams)
	s.ok(t, http.MethodDelete, "/v1/keys/"+keptId, "", s.owner)
	ends(keptStreams)

	last, _ := s.key(t, `,"allSpaces":"read"`)
	lastStreams := open(last)
	require.Equal(t, http.StatusNoContent, s.call(t, http.MethodDelete, "/v1/auth", "", s.owner).Code)
	ends(lastStreams)
	ends(appStreams)
}

// TestKey_Limits: what a limited key gets only a part of.
func TestKey_Limits(t *testing.T) {
	s, app := newKeyServer(t, config.ModeStandalone)
	own := s.space(t, "own", app)
	other := s.ok(t, http.MethodPost, "/v1/spaces", `{"name":"other","spaceType":"any.organization"}`, app)["id"].(string)
	child := s.ok(t, http.MethodPost, "/v1/spaces", `{"name":"child","parentSpaceId":"`+other+`"}`, app)["id"].(string)
	s.ok(t, http.MethodPatch, "/v1/spaces/"+own+"/settings", `{"set":{"pinned":true}}`, app)
	marked := s.ok(t, http.MethodPost, "/v1/spaces", `{"name":"used","anySpaceType":"meetings"}`, app)["id"].(string)
	key, _ := s.key(t, `,"app":"any-agents","spaces":[{"spaceId":"`+own+`","access":"write"},{"spaceId":"`+marked+`","access":"read"},{"spaceId":"`+child+`","access":"read"}]`)
	all, _ := s.key(t, `,"allSpaces":"read"`)
	full, _ := s.key(t, `,"fullAccess":true`)

	// The list and the info: own spaces, without the keys and the settings.
	ids := func(headers map[string]string, query string) []string {
		out := []string{}
		for _, sp := range s.ok(t, http.MethodGet, "/v1/spaces"+query, "", headers)["spaces"].([]any) {
			out = append(out, sp.(map[string]any)["id"].(string))
		}
		return out
	}
	everything := ids(app, "?status=all")
	require.Subset(t, everything, []string{own, other, marked, child})
	assert.ElementsMatch(t, []string{own, marked, child}, ids(key, ""))
	assert.ElementsMatch(t, []string{own, marked, child}, ids(key, "?status=all"))
	assert.ElementsMatch(t, everything, ids(all, "?status=all"))
	assert.ElementsMatch(t, everything, ids(full, "?status=all"))
	hidden := []string{"push", "settings", "anySpaceType"}
	shown := func(headers map[string]string) map[string]bool {
		found := map[string]bool{}
		look := func(sp map[string]any) {
			for _, field := range append(hidden, "parentSpaceId") {
				found[field] = found[field] || sp[field] != nil
			}
		}
		for _, sp := range s.ok(t, http.MethodGet, "/v1/spaces", "", headers)["spaces"].([]any) {
			look(sp.(map[string]any))
		}
		for _, spaceId := range []string{own, marked, child} {
			look(s.ok(t, http.MethodGet, "/v1/spaces/"+spaceId, "", headers))
		}
		return found
	}
	for _, headers := range []map[string]string{app, full} {
		assert.Equal(t, map[string]bool{"push": true, "settings": true, "anySpaceType": true, "parentSpaceId": true}, shown(headers))
	}
	assert.Equal(t, map[string]bool{"push": false, "settings": false, "anySpaceType": false, "parentSpaceId": false}, shown(key))
	assert.Equal(t, map[string]bool{"push": false, "settings": false, "anySpaceType": false, "parentSpaceId": true}, shown(all),
		"the parent is one of its spaces")
	assert.Contains(t, s.ok(t, http.MethodGet, "/v1/account", "", full), "techSpaceId")
	for _, headers := range []map[string]string{key, all} {
		assert.Equal(t, map[string]any{"id": s.d.account}, s.ok(t, http.MethodGet, "/v1/account", "", headers))
	}

	// A created space is an ordinary one and joins the key, to read and write.
	for _, body := range []string{
		`{"name":"x","parentSpaceId":"` + other + `"}`, `{"name":"x","parentSpaceId":"` + own + `"}`,
		`{"name":"x","anySpaceType":"meetings"}`, `{"name":"x","anySpaceType":"bao"}`,
		`{"name":"x","spaceType":"any.organization"}`, `{"name":"x","spaceType":"any.organization.space"}`,
	} {
		assert.Equal(t, forbidden, refusal(s.call(t, http.MethodPost, "/v1/spaces", body, key)), body)
	}
	assert.Len(t, ids(app, "?status=all"), len(everything), "nothing was created")
	made := s.ok(t, http.MethodPost, "/v1/spaces", `{"name":"x","spaceType":"any.space"}`, key)
	created := made["id"].(string)
	for _, field := range hidden {
		assert.NotContains(t, made, field)
	}
	assert.Contains(t, ids(key, ""), created)
	assert.Contains(t, s.ok(t, http.MethodGet, "/v1/keys/me", "", key)["spaces"], map[string]any{"spaceId": created, "access": "write"})
	s.ok(t, http.MethodPost, "/v1/catalog/wiki/setup", `{"spaceId":"`+created+`"}`, key)
	created = s.space(t, "made by a key that reads all", all)
	assert.Empty(t, refusal(s.call(t, http.MethodPatch, "/v1/spaces/"+created, `{"name":"y"}`, all)))
	assert.Equal(t, forbidden, refusal(s.call(t, http.MethodPatch, "/v1/spaces/"+own, `{"name":"y"}`, all)))

	// The catalog goes into the space the handler decoded.
	for _, body := range []string{
		`{"spaceId":"` + other + `"}`, `{"spaceId":"` + marked + `"}`, `{"spaceId":"` + s.d.sdk.TechSpaceId() + `"}`,
		`{"spaceId":"` + own + `","SpaceId":"` + other + `"}`, `{"SpaceId":"` + own + `","spaceId":"` + other + `"}`,
	} {
		assert.Equal(t, forbidden, refusal(s.call(t, http.MethodPost, "/v1/catalog/wiki/setup", body, key)), body)
	}
	bundles := s.ok(t, http.MethodGet, "/v1/spaces/"+other+"/bundles", "", app)["bundles"]
	assert.NotContains(t, fmt.Sprint(bundles), "wiki")

	// This device: its own app and nothing else.
	device := func() map[string]any {
		return s.ok(t, http.MethodGet, "/v1/devices", "", app)["devices"].([]any)[0].(map[string]any)
	}
	s.ok(t, http.MethodPut, "/v1/devices/me", `{"name":"laptop","apps":{"bao":{"version":"1"}}}`, app)
	before := device()
	for _, body := range []string{
		`{}`, `{"name":"x"}`, `{"apps":{}}`, `{"apps":{"bao":{"version":"2"}}}`, `{"apps":{"bao":null}}`,
		`{"name":"x","apps":{"any-agents":{"version":"2"}}}`, `{"apps":{"any-agents":{"version":"2"},"bao":null}}`,
		`{"apps":{"any-agents":null}}`, `{"apps":{"Any-Agents":{"version":"2"}}}`, `{"apps":{"any-agents.x":{"version":"2"}}}`,
	} {
		assert.Equal(t, forbidden, refusal(s.call(t, http.MethodPut, "/v1/devices/me", body, key)), body)
	}
	assert.Equal(t, before, device())
	s.ok(t, http.MethodPut, "/v1/devices/me", `{"apps":{"any-agents":{"version":"2"}}}`, key)
	assert.Equal(t, map[string]any{"bao": map[string]any{"version": "1"}, "any-agents": map[string]any{"version": "2"}}, device()["apps"])
	assert.Equal(t, forbidden, refusal(s.call(t, http.MethodPut, "/v1/devices/me", `{"apps":{"":{"version":"2"}}}`, all)), "a key without an app")

	// A space that has ended is served from the account's list.
	s.ok(t, http.MethodDelete, "/v1/spaces/"+marked, "", app)
	ended := s.ok(t, http.MethodGet, "/v1/spaces/"+marked, "", app)
	require.Equal(t, "deleted", ended["status"])
	require.Contains(t, ended, "anySpaceType")
	ended = s.ok(t, http.MethodGet, "/v1/spaces/"+marked, "", key)
	for _, field := range hidden {
		assert.NotContains(t, ended, field)
	}
}
