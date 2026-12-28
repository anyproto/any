package server

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anyproto/any-sync/app/logger"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
	"github.com/anyproto/any/internal/config"
)

const askBody = `{"app":"any-agents","name":"Any Agents","wanted":[` +
	`{"bundle":"app:any-agents/team","title":"Shared with your team","access":"write"},` +
	`{"bundle":"app:any-agents/private","title":"Memories","access":"write"}]}`

func (s *tokenServer) ask(t *testing.T, body string, headers map[string]string) api.KeyRequestCreated {
	t.Helper()
	rec := s.call(t, http.MethodPost, "/v1/key-requests", body, headers)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body)
	var out api.KeyRequestCreated
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	return out
}

func (s *tokenServer) answer(t *testing.T, id, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return s.call(t, http.MethodPut, "/v1/key-requests/"+id, body, headers)
}

func (s *tokenServer) callCollect(t *testing.T, id, secret string) *httptest.ResponseRecorder {
	t.Helper()
	return s.call(t, http.MethodPost, "/v1/key-requests/"+id+"/collect", `{"secret":"`+secret+`"}`, nil)
}

func (s *tokenServer) collect(t *testing.T, id, secret string) (out api.KeyCollectResponse, code string) {
	t.Helper()
	return collected(t, s.callCollect(t, id, secret))
}

// collected returns the reply when it is a success, and else its error code.
// An error has neither a key nor a secret in it.
func collected(t *testing.T, rec *httptest.ResponseRecorder) (out api.KeyCollectResponse, code string) {
	t.Helper()
	if rec.Code != http.StatusOK {
		assert.NotRegexp(t, "[0-9a-fA-F]{63}", rec.Body)
		return out, fmt.Sprintf("%d %s", rec.Code, errCode(t, rec.Body.Bytes()))
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	return out, ""
}

func (s *tokenServer) waiting(t *testing.T) []any {
	t.Helper()
	return s.ok(t, http.MethodGet, "/v1/key-requests", "", s.owner)["requests"].([]any)
}

const (
	requestGone   = "404 key_request.not_found"
	requestDenied = "403 key_request.denied"
)

// TestKeyRequest_OwnerOnly: nobody but the owner lists or answers a request,
// neither the tool with its secret nor a key or an app token.
func TestKeyRequest_OwnerOnly(t *testing.T) {
	for _, mode := range []string{config.ModeStandalone, config.ModeManaged} {
		s, app := newKeyServer(t, mode)
		own := s.space(t, "own", app)
		full, _ := s.key(t, `,"fullAccess":true`)
		all, _ := s.key(t, `,"app":"any-agents","allSpaces":"write"`)
		made := s.ask(t, askBody, nil)
		allow := `{"decision":"allow","spaces":[{"spaceId":"` + own + `","access":"write","bundles":["app:any-agents/team"]}]}`

		noToken, noOwner := invalid, forbidden
		if mode == config.ModeManaged {
			noToken, noOwner = noControl, noControl
		}
		for name, c := range map[string]struct {
			headers map[string]string
			want    string
		}{
			"no token":        {nil, noToken},
			"an app token":    {app, noOwner},
			"a full key":      {full, noOwner},
			"a key of theirs": {all, noOwner},
			"the secret":      {bearer(made.Secret), invalid},
		} {
			for _, body := range []string{allow, `{"decision":"deny"}`} {
				assert.Equal(t, c.want, refusal(s.answer(t, made.Id, body, c.headers)), "%s: %s %s", mode, name, body)
			}
			assert.Equal(t, c.want, refusal(s.call(t, http.MethodGet, "/v1/key-requests", "", c.headers)), "%s: %s", mode, name)
		}
		still, code := s.collect(t, made.Id, made.Secret)
		require.Empty(t, code)
		require.Equal(t, api.KeyCollectResponse{Status: api.KeyRequestWaiting}, still)

		assert.Len(t, s.waiting(t), 1)
		require.Equal(t, http.StatusNoContent, s.answer(t, made.Id, allow, s.owner).Code)
		got, code := s.collect(t, made.Id, made.Secret)
		require.Empty(t, code)
		s.ok(t, http.MethodPatch, "/v1/spaces/"+own, `{"name":"x"}`, bearer(got.Key))
	}
}

// TestKeyRequest_Flow goes from asking to using the key, by the example of
// docs/32-local-auth.md.
func TestKeyRequest_Flow(t *testing.T) {
	s, app := newKeyServer(t, config.ModeManaged)
	own, other := s.space(t, "own", app), s.space(t, "other", app)
	mark := func(spaceId, use string, headers map[string]string) { s.mark(t, spaceId, "any-agents", use, headers) }
	mark(other, "team", app)
	mark(other, "private", app) // the owner will choose it for team only

	made := s.ask(t, askBody, nil)
	assert.Regexp(t, "^[0-9a-f]{64}$", made.Secret)
	assert.Regexp(t, "^[A-Z2-7]{6}$", made.Code)
	assert.WithinDuration(t, time.Now().Add(5*time.Minute), made.ExpiresAt, 10*time.Second)

	listed := s.waiting(t)
	require.Len(t, listed, 1)
	entry := listed[0].(map[string]any)
	assert.ElementsMatch(t, []string{"id", "code", "app", "name", "wanted", "createdAt", "expiresAt"}, slices.Collect(maps.Keys(entry)))
	assert.Equal(t, []any{made.Id, made.Code, "any-agents", "Any Agents"}, []any{entry["id"], entry["code"], entry["app"], entry["name"]})
	assert.Equal(t, map[string]any{"bundle": "app:any-agents/team", "title": "Shared with your team", "access": "write"}, entry["wanted"].([]any)[0])
	assert.NotContains(t, fmt.Sprint(listed), made.Secret)

	// The owner gives less than was asked, and a space the tool did not ask for.
	third := s.space(t, "third", app)
	allow := `{"decision":"allow","spaces":[{"spaceId":"` + other + `","access":"read","bundles":["app:any-agents/team"]},{"spaceId":"` + third + `","access":"read"}]}`
	require.Equal(t, http.StatusNoContent, s.answer(t, made.Id, allow, s.owner).Code)
	assert.Empty(t, s.waiting(t))
	assert.Empty(t, s.ok(t, http.MethodGet, "/v1/keys", "", s.owner)["keys"], "the key is made when it is collected")

	got, code := s.collect(t, made.Id, made.Secret)
	require.Empty(t, code)
	assert.Regexp(t, "^[0-9a-f]{64}$", got.Key)
	assert.Equal(t, api.KeyRequestAllowed, got.Status)
	assert.Equal(t, []string{"Any Agents", "any-agents"}, []string{got.Name, got.App})
	otherRead, thirdRead := api.KeySpace{SpaceId: other, Access: "read"}, api.KeySpace{SpaceId: third, Access: "read"}
	assert.Equal(t, api.KeyAccess{Spaces: []api.KeySpace{otherRead, thirdRead}}, got.KeyAccess)
	private := api.WantedAnswer{Bundle: "app:any-agents/private", State: api.WantedNotApproved, Spaces: []api.ApprovedSpace{}}
	assert.Equal(t, []api.WantedAnswer{
		private,
		{Bundle: "app:any-agents/team", State: api.WantedApproved, Spaces: []api.ApprovedSpace{{KeySpace: otherRead, Installed: true, Shared: new(false)}}},
	}, got.Wanted)

	key := bearer(got.Key)
	s.ok(t, http.MethodGet, "/v1/spaces/"+other, "", key)
	s.ok(t, http.MethodGet, "/v1/spaces/"+third, "", key)
	for _, refused := range [][3]string{{http.MethodGet, own, ""}, {http.MethodPatch, other, `{"name":"x"}`}} {
		assert.Equal(t, forbidden, refusal(s.call(t, refused[0], "/v1/spaces/"+refused[1], refused[2], key)))
		s.ok(t, refused[0], "/v1/spaces/"+refused[1], refused[2], app)
	}

	// A space that was chosen for no use serves those it is marked for: one the
	// tool creates, or was given without a use.
	assert.Equal(t, got.Wanted, s.wanted(t, key))
	created := s.space(t, "Agents", key)
	assert.Equal(t, got.Wanted, s.wanted(t, key), "not marked yet")
	mark(created, "private", key)
	mark(third, "private", app)
	now := s.wanted(t, key)
	assert.Equal(t, api.WantedApproved, now[0].State)
	assert.ElementsMatch(t, []api.ApprovedSpace{
		{KeySpace: thirdRead, Installed: true, Shared: new(false)},
		{KeySpace: api.KeySpace{SpaceId: created, Access: "write"}, Installed: true, Shared: new(false)},
	}, now[0].Spaces)
	assert.Equal(t, got.Wanted[1], now[1])

	// A space that the user deletes is no answer, chosen or not.
	for _, spaceId := range []string{created, third, other} {
		s.ok(t, http.MethodDelete, "/v1/spaces/"+spaceId, "", app)
	}
	assert.Equal(t, [2]string{api.WantedNone, api.WantedNone}, states(t, s.wanted(t, key)))
}

// TestKeyRequest_Collect: the key is given once and to the secret alone, and
// each other end of a request has its answer.
func TestKeyRequest_Collect(t *testing.T) {
	s, _ := newKeyServer(t, config.ModeStandalone)
	keys := func() int { return len(s.ok(t, http.MethodGet, "/v1/keys", "", s.owner)["keys"].([]any)) }
	outcome := func(rec *httptest.ResponseRecorder) string {
		t.Helper()
		out, code := collected(t, rec)
		if out.Status == api.KeyRequestAllowed {
			s.ok(t, http.MethodGet, "/v1/keys/me", "", bearer(out.Key))
		}
		return out.Status + code
	}
	tryCollect := func(id, secret string) string {
		t.Helper()
		return outcome(s.callCollect(t, id, secret))
	}

	made, another := s.ask(t, askBody, nil), s.ask(t, askBody, nil)
	assert.Equal(t, api.KeyRequestWaiting, tryCollect(made.Id, made.Secret))
	require.Equal(t, http.StatusNoContent, s.answer(t, made.Id, `{"decision":"allow"}`, s.owner).Code)
	for name, secret := range map[string]string{
		"another request's": another.Secret, "the id": made.Id, "the code": made.Code,
		"cut": made.Secret[:63], "upper case": strings.ToUpper(made.Secret),
	} {
		assert.Equal(t, requestGone, tryCollect(made.Id, secret), name)
	}
	assert.Equal(t, requestGone, tryCollect("nope", made.Secret))
	assert.Equal(t, requestGone, tryCollect(made.Id, ""))
	require.Zero(t, keys())

	// Of several calls at once, one gets the key.
	var wg sync.WaitGroup
	replies := make([]*httptest.ResponseRecorder, 8)
	for i := range replies {
		wg.Go(func() { replies[i] = s.callCollect(t, made.Id, made.Secret) })
	}
	wg.Wait()
	count := map[string]int{}
	for _, reply := range replies {
		count[outcome(reply)]++
	}
	assert.Equal(t, map[string]int{api.KeyRequestAllowed: 1, requestGone: 7}, count)
	assert.Equal(t, 1, keys())
	assert.Equal(t, http.StatusNotFound, s.answer(t, made.Id, `{"decision":"deny"}`, s.owner).Code, "an answered request")

	require.Equal(t, http.StatusNoContent, s.answer(t, another.Id, `{"decision":"deny"}`, s.owner).Code)
	assert.Equal(t, requestDenied, tryCollect(another.Id, another.Secret))
	assert.Equal(t, requestDenied, tryCollect(another.Id, another.Secret), "asked twice")
	assert.Equal(t, requestGone, tryCollect(another.Id, made.Secret))
	assert.Equal(t, http.StatusNotFound, s.answer(t, another.Id, `{"decision":"allow"}`, s.owner).Code, "no change of mind")

	// The time is up. Each operation checks that itself, so each gets its own
	// late request.
	store := s.d.keys.Load()
	late := func(allow bool) api.KeyRequestCreated {
		made := s.ask(t, askBody, nil)
		if allow {
			require.Equal(t, http.StatusNoContent, s.answer(t, made.Id, `{"decision":"allow"}`, s.owner).Code)
		}
		for _, req := range store.requests {
			req.ExpiresAt = keyTime()
		}
		return made
	}
	made = late(false)
	assert.Equal(t, requestGone, tryCollect(made.Id, made.Secret))
	made = late(true)
	assert.Equal(t, requestGone, tryCollect(made.Id, made.Secret))
	assert.Equal(t, http.StatusNotFound, s.answer(t, late(false).Id, `{"decision":"allow"}`, s.owner).Code)
	late(false)
	assert.Empty(t, s.waiting(t))
	assert.Empty(t, store.requests)
	assert.Equal(t, 1, keys())
}

// TestKeyRequest_MoreSpaces: a tool asks with its key, which goes on with
// what the owner adds.
func TestKeyRequest_MoreSpaces(t *testing.T) {
	s, app := newKeyServer(t, config.ModeManaged)
	own, other, third := s.space(t, "own", app), s.space(t, "other", app), s.space(t, "third", app)
	key, id := s.key(t, `,"app":"any-agents","spaces":[{"spaceId":"`+own+`","access":"write"},{"spaceId":"`+third+`","access":"read"}]`)
	old := s.d.keys.Load().byId(id)
	me := func() map[string]any {
		out := s.ok(t, http.MethodGet, "/v1/keys/me", "", key)
		delete(out, "lastUsedAt")
		return out
	}
	before := me()
	team := `{"app":"any-agents","name":"Another name","wanted":[{"bundle":"app:any-agents/team","title":"Team","access":"write"}]}`

	// The app is the one of the key; a key without an app has none to ask for.
	noApp, _ := s.key(t, oneSpace(own, "read"))
	for _, headers := range []map[string]string{key, noApp} {
		rec := s.call(t, http.MethodPost, "/v1/key-requests", `{"app":"another","name":"x"}`, headers)
		assert.Equal(t, forbidden, refusal(rec), rec.Body)
	}
	assert.Equal(t, invalid, refusal(s.call(t, http.MethodPost, "/v1/key-requests", team, bearer("revoked"))))
	assert.Empty(t, s.waiting(t))

	denied := s.ask(t, team, key)
	assert.Equal(t, id, s.waiting(t)[0].(map[string]any)["keyId"])
	require.Equal(t, http.StatusNoContent, s.answer(t, denied.Id, `{"decision":"deny"}`, s.owner).Code)
	_, code := s.collect(t, denied.Id, denied.Secret)
	assert.Equal(t, requestDenied, code)
	assert.Equal(t, before, me())

	made := s.ask(t, team, key)
	require.Equal(t, http.StatusNoContent, s.answer(t, made.Id, `{"decision":"allow","spaces":[`+
		`{"spaceId":"`+third+`","access":"write"},{"spaceId":"`+other+`","access":"write","bundles":["app:any-agents/team"]}]}`, s.owner).Code)
	got, code := s.collect(t, made.Id, made.Secret)
	require.Empty(t, code)
	assert.Empty(t, got.Key)
	assert.Equal(t, []string{id, "a tool"}, []string{got.Id, got.Name})
	want := []api.KeySpace{{SpaceId: own, Access: "write"}, {SpaceId: third, Access: "write"}, {SpaceId: other, Access: "write"}}
	assert.Equal(t, api.KeyAccess{Spaces: want}, got.KeyAccess)
	assert.Equal(t, []api.WantedAnswer{{Bundle: "app:any-agents/team", State: api.WantedApproved,
		Spaces: []api.ApprovedSpace{{KeySpace: want[2], Shared: new(false)}}}}, got.Wanted)
	for _, spaceId := range []string{own, other, third} {
		s.ok(t, http.MethodPatch, "/v1/spaces/"+spaceId, `{"name":"x"}`, key)
	}
	assert.Equal(t, api.KeyAccessRead, old.key.Spaces[1].Access, "a call may still read the old record")
	assert.Same(t, old.session, s.d.keys.Load().byId(id).session, "the open streams go on, and end with the key")
	assert.NoError(t, old.session.Err())
	assert.Len(t, s.ok(t, http.MethodGet, "/v1/keys", "", s.owner)["keys"], 2)

	// Another request adds to the answers. A space chosen again counts once.
	both := s.ask(t, askBody, key)
	require.Equal(t, http.StatusNoContent, s.answer(t, both.Id, `{"decision":"allow","allSpaces":"read","spaces":[`+
		`{"spaceId":"`+other+`","access":"write","bundles":["app:any-agents/team"]}]}`, s.owner).Code)
	got, code = s.collect(t, both.Id, both.Secret)
	require.Empty(t, code)
	assert.Equal(t, api.KeyAccess{AllSpaces: "read", Spaces: want}, got.KeyAccess)
	require.Len(t, got.Wanted, 2)
	assert.Equal(t, [2]string{api.WantedNone, api.WantedApproved}, states(t, got.Wanted))
	assert.Equal(t, []string{"app:any-agents/team"}, s.d.keys.Load().byId(id).key.Uses[other])

	// A request for another use alone adds it to the space.
	private := s.ask(t, `{"app":"any-agents","name":"Any Agents","wanted":[{"bundle":"app:any-agents/private","title":"Memories","access":"write"}]}`, key)
	require.Equal(t, http.StatusNoContent, s.answer(t, private.Id, `{"decision":"allow","spaces":[`+
		`{"spaceId":"`+other+`","access":"write","bundles":["app:any-agents/private"]}]}`, s.owner).Code)
	got, code = s.collect(t, private.Id, private.Secret)
	require.Empty(t, code)
	require.Len(t, got.Wanted, 2)
	assert.Equal(t, [2]string{api.WantedApproved, api.WantedApproved}, states(t, got.Wanted))

	// Chosen again, for the other use alone, the space moves there.
	moved := s.ask(t, askBody, key)
	require.Equal(t, http.StatusNoContent, s.answer(t, moved.Id, `{"decision":"allow","spaces":[`+
		`{"spaceId":"`+other+`","access":"write","bundles":["app:any-agents/private"]}]}`, s.owner).Code)
	got, code = s.collect(t, moved.Id, moved.Secret)
	require.Empty(t, code)
	require.Len(t, got.Wanted, 2)
	assert.Equal(t, [2]string{api.WantedApproved, api.WantedNone}, states(t, got.Wanted))

	// All spaces include it, so what it was chosen for stays.
	s.ok(t, http.MethodPut, "/v1/keys/"+id, `{"name":"a tool","allSpaces":"read"}`, s.owner)
	assert.Equal(t, [2]string{api.WantedApproved, api.WantedNone}, states(t, s.wanted(t, key)))

	// The owner takes the space away, and with it what it was chosen for: it
	// comes back for no use.
	for _, access := range []string{oneSpace(own, "write"), oneSpace(other, "write")} {
		s.ok(t, http.MethodPut, "/v1/keys/"+id, `{"name":"a tool"`+access+`}`, s.owner)
		wanted := me()["wanted"].([]any)
		require.Len(t, wanted, 2, "what the tool asked for stays")
		for _, answer := range wanted {
			assert.Equal(t, api.WantedNone, answer.(map[string]any)["state"])
		}
	}

	// The key's requests end with it, answered or not. Others wait on.
	allowed, waits, foreign := s.ask(t, team, key), s.ask(t, team, key), s.ask(t, askBody, nil)
	require.Equal(t, http.StatusNoContent, s.answer(t, allowed.Id, `{"decision":"allow"}`, s.owner).Code)
	s.ok(t, http.MethodDelete, "/v1/keys/"+id, "", s.owner)
	left := s.waiting(t)
	require.Len(t, left, 1)
	assert.Equal(t, foreign.Id, left[0].(map[string]any)["id"])
	assert.Equal(t, http.StatusNotFound, s.answer(t, waits.Id, `{"decision":"allow"}`, s.owner).Code)
	for _, made := range []api.KeyRequestCreated{allowed, waits} {
		_, code = s.collect(t, made.Id, made.Secret)
		assert.Equal(t, requestGone, code)
	}
	assert.Len(t, s.ok(t, http.MethodGet, "/v1/keys", "", s.owner)["keys"], 1)
	require.Equal(t, http.StatusNoContent, s.answer(t, foreign.Id, `{"decision":"deny"}`, s.owner).Code)

	// Full access has nothing to add: the request is for a new key.
	s.ask(t, askBody, app)
	assert.NotContains(t, s.waiting(t)[0], "keyId")
}

func TestKeyRequest_Bodies(t *testing.T) {
	s, app := newKeyServer(t, config.ModeManaged)
	own := s.space(t, "own", app)
	use := func(bundle, title, access string) string {
		return string(mustJSON(t, map[string]any{"app": "any-agents", "name": "Any Agents",
			"wanted": []any{map[string]any{"bundle": bundle, "title": title, "access": access, "create": map[string]any{"name": "Agents"}}}}))
	}
	uses := func(n int) string {
		var wanted []api.WantedSpace
		for i := range n {
			wanted = append(wanted, api.WantedSpace{Bundle: fmt.Sprintf("app:any-agents/%d", i), Title: "x", Access: "read"})
		}
		return string(mustJSON(t, api.KeyRequestCreate{App: "any-agents", Name: "Any Agents", Wanted: wanted}))
	}
	named := func(name string) string {
		return string(mustJSON(t, map[string]any{"app": "any-agents", "name": name}))
	}
	for body, code := range map[string]string{
		`{}`:                                     "request.invalid_field",
		`{"name":"x"}`:                           "request.invalid_field",
		`{"app":"Any","name":"x"}`:               "request.invalid_field",
		`{"app":"bao","name":"x"}`:               "request.invalid_field",
		named(""):                                "request.invalid_field",
		named(" "):                               "request.invalid_field",
		named("a\nb"):                            "request.invalid_field",
		named("a\x1b[2Jb"):                       "request.invalid_field",
		named("a\u202eb"):                        "request.invalid_field",
		named("a\u2028b"):                        "request.invalid_field",
		named(strings.Repeat("é", 101)):          "request.invalid_field",
		use("app:any-agents/", "x", "read"):      "request.invalid_field",
		use("app:any-agents", "x", "read"):       "request.invalid_field",
		use("app:any-agents2/team", "x", "read"): "request.invalid_field",
		use("app:other/team", "x", "read"):       "request.invalid_field",
		use("agents/v1", "x", "read"):            "request.invalid_field",
		use("app:any-agents/a\nb", "x", "read"):  "request.invalid_field",
		use("app:any-agents/Team", "x", "read"):  "request.invalid_field",
		use("app:any-agents/a/b", "x", "read"):   "request.invalid_field",
		use("app:any-agents/a), checked by Any (b", "x", "read"):     "request.invalid_field",
		use("app:any-agents/"+strings.Repeat("a", 65), "x", "read"):  "request.invalid_field",
		use("app:any-agents/team", "", "read"):                       "request.invalid_field",
		use("app:any-agents/team", "a\tb", "read"):                   "request.invalid_field",
		use("app:any-agents/team", "x", ""):                          "request.invalid_field",
		use("app:any-agents/team", "x", "admin"):                     "request.invalid_field",
		strings.Replace(askBody, "agents/private", "agents/team", 1): "request.invalid_field", // twice
		uses(11): "request.invalid_field",
	} {
		rec := s.call(t, http.MethodPost, "/v1/key-requests", body, nil)
		assert.Equal(t, code, errCode(t, rec.Body.Bytes()), "%s: %s", body, rec.Body)
	}
	assert.Empty(t, s.waiting(t))
	for _, body := range []string{named(strings.Repeat("é", 100)), named("می‌خواهم 👩‍💻"), use("app:any-agents/team", "x", "read"),
		use("app:any-agents/"+strings.Repeat("a", 64), "x", "read"), uses(10)} {
		made := s.ask(t, body, nil)
		require.Equal(t, http.StatusNoContent, s.answer(t, made.Id, `{"decision":"deny"}`, s.owner).Code)
	}

	// A deleted space, which the list of the account still has.
	deleted := s.space(t, "deleted", app)
	create := `{"name":"a tool"` + oneSpace(deleted, "read") + `}`
	s.ok(t, http.MethodPost, "/v1/keys", create, s.owner)
	s.ok(t, http.MethodDelete, "/v1/spaces/"+deleted, "", app)
	rec := s.call(t, http.MethodPost, "/v1/keys", create, s.owner)
	assert.Equal(t, "space.not_found", errCode(t, rec.Body.Bytes()))

	made := s.ask(t, askBody, nil)
	chosen := func(spaceId, access, bundles string) string {
		return fmt.Sprintf(`{"spaceId":%q,"access":%q,"bundles":[%s]}`, spaceId, access, bundles)
	}
	for body, code := range map[string]string{
		`{}`:                                     "request.invalid_field",
		`{"decision":"yes"}`:                     "request.invalid_field",
		`{"decision":"allow","fullAccess":true}`: "request.unknown_field",
		`{"decision":"allow","allSpaces":"all"}`: "request.invalid_field",
		`{"decision":"allow","spaces":[` + chosen(own, "", "") + `]}`:                                      "request.invalid_field",
		`{"decision":"allow","spaces":[` + chosen(own, "read", "") + `,` + chosen(own, "write", "") + `]}`: "request.invalid_field",
		`{"decision":"allow","spaces":[` + chosen(own, "read", `"app:any-agents/other"`) + `]}`:            "request.invalid_field",
		`{"decision":"allow","spaces":[` + chosen("nope", "read", "") + `]}`:                               "space.not_found",
		`{"decision":"allow","spaces":[` + chosen(deleted, "read", "") + `]}`:                              "space.not_found",
		`{"decision":"allow","spaces":[` + chosen(s.d.sdk.TechSpaceId(), "read", "") + `]}`:                "space.not_found",
	} {
		rec := s.answer(t, made.Id, body, s.owner)
		assert.Equal(t, code, errCode(t, rec.Body.Bytes()), "%s: %s", body, rec.Body)
	}
	require.Len(t, s.waiting(t), 1, "a refused answer answers nothing")
	require.Equal(t, http.StatusNoContent, s.answer(t, made.Id,
		`{"decision":"allow","allSpaces":"read","spaces":[`+chosen(own, "write", `"app:any-agents/team","app:any-agents/private"`)+`]}`, s.owner).Code)
	got, code := s.collect(t, made.Id, made.Secret)
	require.Empty(t, code)
	for _, answer := range got.Wanted {
		assert.Equal(t, []api.ApprovedSpace{{KeySpace: api.KeySpace{SpaceId: own, Access: "write"}, Shared: new(false)}}, answer.Spaces, "one space for both uses")
	}
}

// TestKeyRequest_Limits: a web page cannot ask, and only so many requests
// wait at once.
func TestKeyRequest_Limits(t *testing.T) {
	for _, required := range []bool{false, true} {
		s := newTokenServer(t, config.ModeManaged, required)
		rec := s.call(t, http.MethodPost, "/v1/key-requests", askBody, nil)
		assert.Equal(t, "auth.required", errCode(t, rec.Body.Bytes()), "no account is open")
		s.login(t, `{}`)

		for _, origin := range []string{"https://evil.example", "tauri://localhost", "null"} {
			rec := s.call(t, http.MethodPost, "/v1/key-requests", askBody, map[string]string{echo.HeaderOrigin: origin})
			assert.Equal(t, http.StatusForbidden, rec.Code, origin)
			assert.Equal(t, "request.from_web_page", errCode(t, rec.Body.Bytes()), origin)
		}
		var made []api.KeyRequestCreated
		for range 5 {
			made = append(made, s.ask(t, askBody, nil))
		}
		rec = s.call(t, http.MethodPost, "/v1/key-requests", askBody, nil)
		assert.Equal(t, http.StatusTooManyRequests, rec.Code)
		assert.Equal(t, "key_request.too_many", errCode(t, rec.Body.Bytes()))
		var ids []string
		for _, req := range s.waiting(t) {
			ids = append(ids, req.(map[string]any)["id"].(string))
		}
		require.Len(t, ids, 5)
		assert.Equal(t, made[0].Id, ids[0], "oldest first")
		// An answer makes room, though the tool has not collected it.
		require.Equal(t, http.StatusNoContent, s.answer(t, made[0].Id, `{"decision":"deny"}`, s.owner).Code)
		s.ask(t, askBody, nil)
	}
}

// TestKeyRequest_EndsWithTheAccount: a request is gone when its account
// closes, an allowed one too. The key of a collected one stays, with what the
// tool asked for. No secret of a request and no key is on disk.
func TestKeyRequest_EndsWithTheAccount(t *testing.T) {
	s, app := newKeyServer(t, config.ModeStandalone)
	own := s.space(t, "own", app)
	allow := `{"decision":"allow","spaces":[{"spaceId":"` + own + `","access":"write","bundles":["app:any-agents/team"]}]}`
	waits, allowed, collected := s.ask(t, askBody, nil), s.ask(t, askBody, nil), s.ask(t, askBody, nil)
	require.Equal(t, http.StatusNoContent, s.answer(t, allowed.Id, allow, s.owner).Code)
	require.Equal(t, http.StatusNoContent, s.answer(t, collected.Id, allow, s.owner).Code)
	got, code := s.collect(t, collected.Id, collected.Secret)
	require.Empty(t, code)

	s.d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
	_, code = s.collect(t, allowed.Id, allowed.Secret)
	assert.Equal(t, "401 auth.required", code)
	identity, err := ResolveIdentity(s.d.cfg, s.d.root)
	require.NoError(t, err)
	_, err = s.d.bootAccount(identity, fileCredential(s.d.cfg, identity.WalletPath, walletSeed{}))
	require.NoError(t, err)

	assert.Empty(t, s.waiting(t))
	for _, made := range []api.KeyRequestCreated{waits, allowed} {
		_, code = s.collect(t, made.Id, made.Secret)
		assert.Equal(t, requestGone, code)
	}
	assert.Equal(t, got.Wanted, s.wanted(t, bearer(got.Key)))

	// Windows locks the files of an open database.
	s.d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
	require.NoError(t, filepath.WalkDir(s.d.root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		for _, secret := range []string{waits.Secret, allowed.Secret, collected.Secret, got.Key} {
			assert.NotContains(t, string(raw), secret, path)
		}
		return nil
	}))
}

// TestKeyRequest_Event: an app with full access hears that there is a new
// request, and nothing of it.
func TestKeyRequest_Event(t *testing.T) {
	s, app := newKeyServer(t, config.ModeManaged)
	srv := httptest.NewServer(s.e)
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel() // before Close, which waits for the stream
	cl := clientOf(srv, app)
	frames := make(chan client.SSEFrame, 16)
	go func() {
		_ = cl.StreamEvents(ctx, url.Values{"type": {"key_request.*"}}, func(f client.SSEFrame) error { frames <- f; return nil })
	}()
	require.Equal(t, "ready", waitFrame(t, frames, 10*time.Second).Event)

	rec := s.call(t, http.MethodPost, "/v1/key-requests", `{"app":"any-agents"}`, nil)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	made := s.ask(t, askBody, nil)
	frame := waitFrame(t, frames, 10*time.Second)
	assert.JSONEq(t, `{"type":"key_request.created","scope":"device","sender":{"identity":"`+s.d.account+`","self":true}}`, string(frame.Data))
	require.Equal(t, http.StatusNoContent, s.answer(t, made.Id, `{"decision":"deny"}`, s.owner).Code)
	assert.Empty(t, frames, "one event, for the request that was made")
}
