package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/anyproto/any-sync/app/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any-sync-sdk/space"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
)

// markBody is the body that installs a mark, as in docs/32-local-auth.md.
func markBody(app, use string) string {
	return fmt.Sprintf(`{"id":"app:%s/%s","name":"%s","xKey":"%s-%s","hidden":true}`, app, use, app, app, use)
}

func bundlePath(spaceId, bundle string) string {
	return "/v1/spaces/" + spaceId + "/bundles/" + url.PathEscape(bundle)
}

// mark installs the bundle by which an app marks a space and returns its root.
func (s *tokenServer) mark(t testing.TB, spaceId, app, use string, headers map[string]string) string {
	t.Helper()
	out := s.ok(t, http.MethodPost, "/v1/spaces/"+spaceId+"/bundles", markBody(app, use), headers)
	return out["bundle"].(map[string]any)["rootId"].(string)
}

// TestAppBundles_OwnOnly: under "app:" a key installs, changes and removes the
// bundles of its own app alone. The app itself passes the check with each call.
func TestAppBundles_OwnOnly(t *testing.T) {
	s, app := newKeyServer(t, config.ModeStandalone)
	own := s.space(t, "own", app)
	access := oneSpace(own, "write")
	agents, _ := s.key(t, `,"app":"any-agents"`+access)
	notes, _ := s.key(t, `,"app":"notes"`+access)
	longer, _ := s.key(t, `,"app":"any-agents-2"`+access)
	noApp, _ := s.key(t, access)
	full, _ := s.key(t, `,"app":"notes","fullAccess":true`)
	others := map[string]map[string]string{"another app": notes, "a longer slug": longer, "no app": noApp}

	install := "/v1/spaces/" + own + "/bundles"
	for name, key := range others {
		assert.Equal(t, forbidden, refusal(s.call(t, http.MethodPost, install, markBody("any-agents", "team"), key)), name)
	}
	for _, id := range []string{"app:", "app:any-agents", "app:any-agents-2/team", "app:/team"} {
		body := fmt.Sprintf(`{"id":%q,"name":"x","rootType":"page"}`, id)
		assert.Equal(t, forbidden, refusal(s.call(t, http.MethodPost, install, body, agents)), id)
		s.ok(t, http.MethodPost, install, body, app)
	}

	// Two apps mark one space, and the others read the first one's mark.
	root := s.mark(t, own, "any-agents", "team", agents)
	s.mark(t, own, "notes", "team", notes)
	team := bundlePath(own, "app:any-agents/team")
	child := `{"seed":"settings","type":"page"}`
	for name, key := range others {
		assert.Equal(t, root, s.ok(t, http.MethodGet, team, "", key)["bundle"].(map[string]any)["rootId"], name)
		for _, call := range [][3]string{
			{http.MethodPost, team + "/children", child},
			{http.MethodPost, team + "/resolve", `{"loserRootId":"` + root + `"}`},
			{http.MethodDelete, team, ""},
		} {
			assert.Equal(t, forbidden, refusal(s.call(t, call[0], call[1], call[2], key)), "%s: %v", name, call)
		}
	}
	s.ok(t, http.MethodPost, team+"/children", child, agents)
	rec := s.call(t, http.MethodPost, team+"/resolve", `{"loserRootId":"`+root+`"}`, agents)
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), `"bundle.not_loser"`, "its own, but the root is no loser")
	s.ok(t, http.MethodDelete, team, "", agents)

	// Full access has no such limit.
	s.mark(t, own, "any-agents", "team", full)
	s.ok(t, http.MethodDelete, team, "", full)

	// An ordinary bundle outside "app:" is anybody's.
	s.ok(t, http.MethodPost, install, `{"id":"notes/v1","name":"Notes","rootType":"page"}`, agents)
	s.ok(t, http.MethodDelete, bundlePath(own, "notes/v1"), "", noApp)
}

const (
	teamBundle    = "app:any-agents/team"
	privateBundle = "app:any-agents/private"
)

// listed is what the owner sees while one request waits.
func (s *tokenServer) listed(t testing.TB) api.KeyRequestListResponse {
	t.Helper()
	rec := s.call(t, http.MethodGet, "/v1/key-requests", "", s.owner)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body)
	var out api.KeyRequestListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.Len(t, out.Requests, 1)
	return out
}

// carries is a space that nobody else is in, with its marks.
func carries(id, name string, bundles ...string) api.SpaceMarks {
	return api.SpaceMarks{SpaceId: id, Name: name, Shared: new(false), Bundles: append([]string{}, bundles...)}
}

// allowed asks for a key, answers and collects it.
func (s *tokenServer) allowed(t *testing.T, answer string) (key map[string]string, got api.KeyCollectResponse) {
	t.Helper()
	made := s.ask(t, askBody, nil)
	rec := s.answer(t, made.Id, `{"decision":"allow"`+answer+`}`, s.owner)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body)
	got, code := s.collect(t, made.Id, made.Secret)
	require.Empty(t, code)
	return bearer(got.Key), got
}

// states is what a tool is told about private and team. Only an approved use
// names a space.
func states(t testing.TB, wanted []api.WantedAnswer) [2]string {
	t.Helper()
	require.Len(t, wanted, 2)
	require.Equal(t, []string{privateBundle, teamBundle}, []string{wanted[0].Bundle, wanted[1].Bundle})
	for _, answer := range wanted {
		assert.Equal(t, answer.State == api.WantedApproved, len(answer.Spaces) > 0, answer)
	}
	return [2]string{wanted[0].State, wanted[1].State}
}

func (s *tokenServer) wanted(t testing.TB, key map[string]string) []api.WantedAnswer {
	t.Helper()
	rec := s.call(t, http.MethodGet, "/v1/keys/me", "", key)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body)
	var out api.KeyMeResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	return out.Wanted
}

// TestAppMarks: the owner sees which spaces carry which marks, and the tool is
// told what became of each use, on an account that has never had a network.
// Then again after a restart.
func TestAppMarks(t *testing.T) {
	s := newTokenServer(t, config.ModeManaged, true)
	phrase := s.login(t, `{}`).Mnemonic
	app := bearer(s.d.tokens.issue(&apiToken{}))
	plain := s.space(t, "Plain", app)
	assert.JSONEq(t, `{"requests":[],"spaces":[],"syncing":false}`, s.call(t, http.MethodGet, "/v1/key-requests", "", s.owner).Body.String())

	none := [2]string{api.WantedNone, api.WantedNone}
	key, got := s.allowed(t, "")
	assert.Equal(t, none, states(t, got.Wanted), "a new user without a network can start")
	s.ask(t, `{"app":"notes","name":"names no use"}`, nil)
	list := s.listed(t)
	assert.Equal(t, []api.SpaceMarks{carries(plain, "Plain")}, list.Spaces)
	assert.False(t, list.Syncing)

	// Any's own agent and a friend have a space each, whose bundles have not
	// arrived. Tools mark others, so the answer is certain without them.
	_, friend := otherMnemonic(t)
	pair := s.ok(t, http.MethodPost, "/v1/spaces/one-to-one", `{"otherIdentity":"`+friend+`"}`, app)["id"].(string)
	require.NoError(t, s.d.sdk.Spaces().Track(t.Context(), s.d.derived[0].SpaceId))
	_, err := markDerivedSpace(t.Context(), s.d.sdk.Spaces(), s.d.derived[0]) // the watcher does it a moment later
	require.NoError(t, err)
	require.Len(t, s.listed(t).Spaces, 3)
	assert.False(t, s.listed(t).Syncing)
	assert.Equal(t, none, states(t, s.wanted(t, key)))

	// Two apps mark one space, and one app two spaces for the same use.
	both, team := s.space(t, "Both", app), s.space(t, "Team", app)
	s.mark(t, both, "any-agents", "private", app)
	s.mark(t, both, "any-agents", "team", app)
	s.mark(t, both, "notes", "team", app)
	s.mark(t, team, "any-agents", "team", app)
	s.mark(t, plain, "any-agents-2", "team", app)
	s.d.bundleResolver().OfflineIndexWait = time.Millisecond
	s.ok(t, http.MethodPost, "/v1/spaces/"+pair+"/bundles", `{"id":"`+teamBundle+`","name":"x","xKey":"x","hidden":true,"derived":true}`, app)
	for _, id := range []string{"app:any-agents/x\n  2  \"Team\"", "app:any-agents/", "app:any-agents", "app:Any/team", "app:/team", "notes/team"} {
		s.ok(t, http.MethodPost, "/v1/spaces/"+plain+"/bundles", fmt.Sprintf(`{"id":%q,"name":"no mark","rootType":"page"}`, id), app)
	}

	offered := func(when string) {
		t.Helper()
		list := s.listed(t)
		assert.False(t, list.Syncing, when)
		for _, sp := range list.Spaces {
			slices.Sort(sp.Bundles)
		}
		require.Len(t, list.Spaces, 5, when)
		assert.Subset(t, list.Spaces, []api.SpaceMarks{
			carries(plain, "Plain", "app:any-agents-2/team"), carries(both, "Both", privateBundle, teamBundle, "app:notes/team"),
			carries(team, "Team", teamBundle),
		}, when)
		i := slices.IndexFunc(list.Spaces, func(sp api.SpaceMarks) bool { return sp.SpaceId == pair })
		assert.Equal(t, new(true), list.Spaces[i].Shared, when)
		assert.Equal(t, []string{teamBundle}, list.Spaces[i].Bundles, when)
	}
	offered("marked")

	// The key made before opens none of them: it learns that they are there and
	// not which. One for every space has them, but for what was chosen otherwise.
	assert.Equal(t, [2]string{api.WantedNotApproved, api.WantedNotApproved}, states(t, s.wanted(t, key)))
	all, _ := s.key(t, `,"app":"any-agents","allSpaces":"read"`)
	assert.Empty(t, s.wanted(t, all), "it has not asked")
	serves := func(id, access string, shared bool) api.ApprovedSpace {
		return api.ApprovedSpace{KeySpace: api.KeySpace{SpaceId: id, Access: access}, Installed: true, Shared: &shared}
	}
	require.Equal(t, http.StatusNoContent, s.answer(t, s.listed(t).Requests[0].Id, `{"decision":"deny"}`, s.owner).Code)
	_, got = s.allowed(t, `,"allSpaces":"read"`)
	assert.Equal(t, []api.ApprovedSpace{serves(both, "read", false)}, got.Wanted[0].Spaces)
	assert.ElementsMatch(t, []api.ApprovedSpace{serves(both, "read", false), serves(team, "read", false), serves(pair, "read", true)}, got.Wanted[1].Spaces)
	key, got = s.allowed(t, `,"allSpaces":"read","spaces":[{"spaceId":"`+both+`","access":"write","bundles":["`+teamBundle+`"]}]`)
	assert.Equal(t, [2]string{api.WantedNotApproved, api.WantedApproved}, states(t, got.Wanted), "the space for private is chosen for team")
	assert.Contains(t, got.Wanted[1].Spaces, serves(both, "write", false))

	before := s.wanted(t, key)
	s.d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
	s.login(t, `{"mnemonic":"`+phrase+`"}`)
	app = bearer(s.d.tokens.issue(&apiToken{}))
	s.ask(t, askBody, nil)
	offered("after a restart")
	assert.Equal(t, before, s.wanted(t, key))
	s.ok(t, http.MethodPut, "/v1/keys/"+got.Id, `{"name":"x","fullAccess":true}`, s.owner)
	assert.Equal(t, [2]string{api.WantedApproved, api.WantedApproved}, states(t, s.wanted(t, key)), "full access has every space")

	// A space whose bundles have not arrived may have the mark.
	for _, id := range []string{both, team, pair} {
		s.ok(t, http.MethodDelete, "/v1/spaces/"+id, "", app)
	}
	assert.Equal(t, none, states(t, s.wanted(t, key)))
	require.NoError(t, s.d.sdk.Spaces().Track(t.Context(), plain[:10]+"xx"+plain[12:]))
	assert.Equal(t, [2]string{api.WantedSyncing, api.WantedSyncing}, states(t, s.wanted(t, key)))
	again := s.space(t, "Again", app)
	s.mark(t, again, "any-agents", "private", app)
	assert.Equal(t, [2]string{api.WantedApproved, api.WantedSyncing}, states(t, s.wanted(t, key)))
	list = s.listed(t)
	assert.True(t, list.Syncing)
	assert.Contains(t, list.Spaces, carries(again, "Again", privateBundle))
}

// TestAppMarks_AnotherDeviceOffline: on an account that another device has too,
// what is here is offered, and what is missing may be on the way: without a
// network a missing mark is never the last word.
func TestAppMarks_AnotherDeviceOffline(t *testing.T) {
	s := newTokenServer(t, config.ModeManaged, true)
	phrase := s.login(t, `{}`).Mnemonic
	app := bearer(s.d.tokens.issue(&apiToken{}))
	team := s.space(t, "Team", app)
	s.mark(t, team, "any-agents", "team", app)
	require.Eventually(t, func() bool { // written once the account is open
		devices, err := s.d.sdk.Spaces().ListDevices(t.Context())
		return err == nil && len(devices) == 1
	}, 10*time.Second, 10*time.Millisecond)

	dir := s.d.eng.dir
	s.d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
	require.NoError(t, os.Remove(deviceKeyPath(dir)))
	s.login(t, `{"mnemonic":"`+phrase+`"}`)

	key, got := s.allowed(t, "")
	assert.Equal(t, [2]string{api.WantedSyncing, api.WantedNotApproved}, states(t, got.Wanted))
	s.ask(t, askBody, nil)
	list := s.listed(t)
	assert.Equal(t, []api.SpaceMarks{carries(team, "Team", teamBundle)}, list.Spaces)
	assert.True(t, list.Syncing)

	// Without a space the list of them is still not known to be whole.
	s.ok(t, http.MethodDelete, "/v1/spaces/"+team, "", bearer(s.d.tokens.issue(&apiToken{})))
	assert.Equal(t, [2]string{api.WantedSyncing, api.WantedSyncing}, states(t, s.wanted(t, key)))
}

// onNetwork is a server on the in-process network of the plan tests, which has
// one node and asks for no plan.
func onNetwork(t *testing.T, nodeconf, auth string) (s *tokenServer, app map[string]string, phrase string) {
	t.Helper()
	s = newTokenServer(t, config.ModeManaged, true)
	s.d.cfg.Network = config.Network{Nodeconf: nodeconf}
	out := s.login(t, auth)
	require.Eventually(t, s.d.ready.Load, 20*time.Second, 20*time.Millisecond)
	return s, bearer(s.d.tokens.issue(&apiToken{})), out.Mnemonic
}

// synced waits until the node confirms the account's list of spaces and the
// bundles of each. It asks for the rounds that otherwise come twice a minute.
func (s *tokenServer) synced(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	require.Eventually(t, func() bool {
		infos, err := s.d.sdk.Spaces().List(ctx)
		if err != nil {
			return false
		}
		ids := []string{s.d.sdk.TechSpaceId()}
		for _, info := range infos {
			ids = append(ids, info.Id)
		}
		return !slices.ContainsFunc(ids, func(id string) bool {
			sp, err := s.d.sdk.Spaces().Get(ctx, id)
			if err != nil {
				return true
			}
			if sp.SyncStatus().Object(sp.SpaceIndexObjectId()).State == space.SyncStateSynced {
				return false
			}
			_ = sp.SyncHeads(ctx)
			return true
		})
	}, time.Minute, 50*time.Millisecond)
}

// TestAppMarks_SecondDevice: a computer that has just signed in does not say
// that a mark is missing before it has the bundles, and then offers the spaces
// the first one marked.
func TestAppMarks_SecondDevice(t *testing.T) {
	d0, _, node := startPlanTestServerWithMode(t, false, false)
	first, app, phrase := onNetwork(t, d0.cfg.Network.Nodeconf, `{}`)
	own := first.space(t, "Memories", app)
	first.mark(t, own, "any-agents", "private", app)
	first.synced(t)
	sp, err := first.d.sdk.Spaces().Get(t.Context(), own)
	require.NoError(t, err)
	arrives := make(chan struct{})
	node.syncSrv.hold.Store(sp.SpaceIndexObjectId(), arrives)

	second, _, _ := onNetwork(t, d0.cfg.Network.Nodeconf, `{"mnemonic":"`+phrase+`"}`)
	syncing := [2]string{api.WantedSyncing, api.WantedSyncing}
	key, got := second.allowed(t, "")
	assert.Equal(t, syncing, states(t, got.Wanted))
	assert.Equal(t, syncing, states(t, second.wanted(t, key)))
	second.ask(t, askBody, nil)
	list := second.listed(t)
	assert.True(t, list.Syncing)
	assert.Equal(t, []api.SpaceMarks{{SpaceId: own, Name: "Memories", Bundles: []string{}}}, list.Spaces, "who is in it comes later too")

	close(arrives)
	second.synced(t)
	assert.Equal(t, [2]string{api.WantedNotApproved, api.WantedNone}, states(t, second.wanted(t, key)))
	list = second.listed(t)
	assert.False(t, list.Syncing)
	assert.Equal(t, []api.SpaceMarks{carries(own, "Memories", privateBundle)}, list.Spaces)
}

// TestAppMarks_Shared: the owner and the tool see that somebody else is in a
// space, who may have set the mark, also while another space is loading.
func TestAppMarks_Shared(t *testing.T) {
	d0, _, node := startPlanTestServerWithMode(t, false, false)
	s, app, _ := onNetwork(t, d0.cfg.Network.Nodeconf, `{}`)
	team := s.space(t, "Team", app)
	s.mark(t, team, "any-agents", "team", app)
	s.synced(t)
	key, _ := s.allowed(t, `,"allSpaces":"read"`)
	s.ask(t, askBody, nil)
	isShared := func(t *testing.T, want bool) (syncing bool, private string) {
		t.Helper()
		list, wanted := s.listed(t), s.wanted(t, key)
		sp := carries(team, "Team", teamBundle)
		sp.Shared = &want
		assert.Contains(t, list.Spaces, sp)
		assert.Equal(t, []api.ApprovedSpace{{KeySpace: api.KeySpace{SpaceId: team, Access: "read"}, Installed: true, Shared: &want}}, wanted[1].Spaces)
		return list.Syncing, wanted[0].State
	}
	isShared(t, false)
	_, member := otherMnemonic(t)
	s.ok(t, http.MethodPost, "/v1/spaces/"+team+"/acl/add", `{"accounts":[{"identity":"`+member+`","permission":"reader"}]}`, app)
	isShared(t, true)

	t.Run("while other spaces load", func(t *testing.T) {
		ctx := t.Context()
		var loading string
		for i := range 4 {
			loading = team[:strings.LastIndexByte(team, '.')+1] + strconv.Itoa(i+1)
			node.syncSrv.hold.Store(loading, make(chan struct{}))
			require.NoError(t, s.d.sdk.Spaces().Track(ctx, loading))
			go func(id string) { _, _ = s.d.sdk.Spaces().Get(ctx, id) }(loading) // as the indexer does
		}
		require.Eventually(t, func() bool {
			start := time.Now()
			_, err := s.d.sdk.Spaces().List(ctx)
			return err == nil && time.Since(start) > 3*marksTimeout
		}, 20*time.Second, 10*time.Millisecond, "the SDK's list waits for each load")

		start := time.Now()
		syncing, private := isShared(t, true)
		assert.Less(t, time.Since(start), 5*marksTimeout, "two searches of two seconds at most")
		assert.True(t, syncing)
		assert.Equal(t, api.WantedSyncing, private)
		for _, raw := range s.ok(t, http.MethodGet, "/v1/key-requests", "", s.owner)["spaces"].([]any) {
			if sp := raw.(map[string]any); sp["spaceId"] != team {
				assert.NotContains(t, sp, "shared")
			}
		}

		// The user can choose a space that is still loading, and does not wait.
		request := s.listed(t).Requests[0].Id
		start = time.Now()
		rec := s.answer(t, request, `{"decision":"allow"`+oneSpace(loading, "write")+`}`, s.owner)
		assert.Equal(t, http.StatusNoContent, rec.Code, rec.Body)
		assert.Less(t, time.Since(start), 2*marksTimeout)
		_, got := s.allowed(t, `,"spaces":[{"spaceId":"`+loading+`","access":"write","bundles":["`+privateBundle+`"]}]`)
		assert.Equal(t, []api.ApprovedSpace{{KeySpace: api.KeySpace{SpaceId: loading, Access: "write"}}}, got.Wanted[0].Spaces, "nothing is known of it")
		s.ask(t, askBody, nil)
	})

	s.ok(t, http.MethodPost, "/v1/spaces/"+team+"/acl/remove", `{"identities":["`+member+`"]}`, app)
	isShared(t, false)
}

// TestIndexSynced: seeded is enough on the account's only device; with others a
// peer must have confirmed the index in this run.
func TestIndexSynced(t *testing.T) {
	for _, tc := range []struct{ seeded, onlyDevice, confirmed, want bool }{
		{seeded: true, onlyDevice: true, want: true},
		{seeded: true, confirmed: true, want: true},
		{seeded: true},
		{onlyDevice: true},
		{confirmed: true},
	} {
		sp := indexSpace{seeded: tc.seeded}
		if tc.confirmed {
			sp.at = time.Now()
		}
		assert.Equal(t, tc.want, indexSynced(t.Context(), sp, tc.onlyDevice), "%+v", tc)
	}
}

// indexSpace is a space with an index in one state.
type indexSpace struct {
	space.Space
	seeded bool
	at     time.Time
}

func (s indexSpace) IndexSeeded(context.Context) bool { return s.seeded }
func (s indexSpace) SpaceIndexObjectId() string       { return "index" }
func (s indexSpace) SyncStatus() space.SyncStatusAPI  { return indexStatus{at: s.at} }

type indexStatus struct {
	space.SyncStatusAPI
	at time.Time
}

func (s indexStatus) Object(id string) space.ObjectSyncStatus {
	return space.ObjectSyncStatus{ObjectId: id, State: space.SyncStateSyncing, LastSyncAt: s.at}
}

// TestHasOthers: who counts as somebody else in the space.
func TestHasOthers(t *testing.T) {
	for status, want := range map[space.MemberStatus]bool{
		space.MemberStatusActive: true, space.MemberStatusRemoving: true,
		space.MemberStatusRemoved: false, space.MemberStatusJoining: false, space.MemberStatusDeclined: false,
	} {
		me := space.Member{Identity: "me", Status: space.MemberStatusActive}
		assert.Equal(t, want, hasOthers([]space.Member{me, {Identity: "other", Status: status}}, "me"), "%s", status)
	}
}
