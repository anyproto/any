package server

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/anyproto/any/internal/config"
)

// markBody installs a mark as docs/32-local-auth.md tells the tools to.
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

	// Two apps mark one space, and each reads the mark of the other.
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

	// A bundle outside "app:" is anybody's.
	s.ok(t, http.MethodPost, install, `{"id":"notes/v1","name":"Notes","rootType":"page"}`, agents)
	s.ok(t, http.MethodDelete, bundlePath(own, "notes/v1"), "", noApp)
}
