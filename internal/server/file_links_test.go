package server

import (
	"context"
	"encoding/hex"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	anysyncsdk "github.com/anyproto/any-sync-sdk"

	"github.com/anyproto/any/internal/config"
)

const iconPath = "/v1/account/icon"

// sig signs a path as the host of the server does for the open account.
func (s *tokenServer) sig(path string) string {
	return fileLinkSig(fileLinkKey(s.d.controlToken), s.d.accountID(), path)
}

// TestFileLink_Example computes the worked example of the docs, which the
// apps check their own code against.
func TestFileLink_Example(t *testing.T) {
	const (
		controlToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		account      = "A7exampleAccount"
		path         = "/v1/spaces/bafyexamplespace.1a2b3c/files/examplefile/content"
		linkKey      = "7c82d7911cc40dee0f261dad0712327cb4d58533edeaeb3a620b4ac865017b34"
		sig          = "072fc973df33cc635eca7b84521d9b4861c3812dd9faf84c546b743821a8084e"
	)
	key := fileLinkKey(controlToken)
	assert.Equal(t, linkKey, hex.EncodeToString(key))
	assert.Equal(t, sig, fileLinkSig(key, account, path))

	doc, err := os.ReadFile("../../docs/32-local-auth.md")
	require.NoError(t, err)
	for _, value := range []string{controlToken, account, linkKey, path + "?sig=" + sig} {
		assert.True(t, strings.Contains(string(doc), value), "not in the docs: %s", value)
	}
}

// TestFileLink_Content loads a file, its thumbnail and both avatar routes by
// their links alone, and refuses every wrong signature, whether or not tokens
// are required.
func TestFileLink_Content(t *testing.T) {
	s, app := newKeyServer(t, config.ModeManaged)
	base := "/v1/spaces/" + s.space(t, "a space", app)
	object := s.ok(t, http.MethodPost, base+"/objects", `{"type":"page"}`, app)["objectId"].(string)
	raw := maps.Clone(app)
	raw[echo.HeaderContentType] = "image/png"
	attach := func(query, image string) string {
		t.Helper()
		id := s.ok(t, http.MethodPost, base+"/objects/"+object+"/files?name=a.png"+query, image, raw)["fileId"].(string)
		return base + "/files/" + id + "/content"
	}
	image, thumb, avatar := string(fakePNG(9000)), string(fakePNG(700)), string(fakePNG(1500))
	file, other := attach("", image), attach("", thumb)
	fileId := strings.Split(file, "/")[5]
	attach("&variant=thumb&variantOf="+fileId, thumb)
	// Stored, and then not published: there is no network.
	s.call(t, http.MethodPut, iconPath, avatar, raw)
	// The account's own id: this route returns its own avatar here too.
	// Another account's would come from the network.
	identity := "/v1/identities/" + s.d.account + "/icon"

	get := func(url string, headers map[string]string) (int, string) {
		rec := s.call(t, http.MethodGet, url, "", headers)
		return rec.Code, rec.Body.String()
	}
	for path, want := range map[string]string{file: image, iconPath: avatar, identity: avatar} {
		link := path + "?sig=" + s.sig(path)
		for _, url := range []string{link, link + "&v=2"} {
			code, body := get(url, nil)
			assert.Equal(t, http.StatusOK, code, url)
			assert.True(t, body == want, "%s: %d bytes, want %d", url, len(body), len(want))
		}
		code, body := get(link, map[string]string{"Range": "bytes=8-15"})
		assert.Equal(t, http.StatusPartialContent, code, link)
		assert.Equal(t, want[8:16], body, link)
	}
	code, body := get(file+"?variant=thumb&sig="+s.sig(file), nil)
	assert.Equal(t, http.StatusOK, code)
	assert.True(t, body == thumb, "%d bytes, want %d", len(body), len(thumb))

	right := s.sig(file)
	earlier := fileLinkSig(fileLinkKey(mintToken()), s.d.account, file)
	foreign := fileLinkSig(fileLinkKey(s.d.controlToken), "Aanother", file)
	noSpace, _ := s.key(t, "")
	for _, required := range []bool{true, false} {
		s.d.cfg.Auth.RequireTokens = required
		for name, url := range map[string]string{
			"another file":          other + "?sig=" + right,
			"another route":         iconPath + "?sig=" + right,
			"another control token": file + "?sig=" + earlier,
			"another account":       file + "?sig=" + foreign,
			"cut off":               file + "?sig=" + right[:63],
			"empty":                 file + "?sig=",
		} {
			assert.Equal(t, invalid, refusal(s.call(t, http.MethodGet, url, "", nil)), "required=%v: %s", required, name)
		}
		// The header decides when there is one.
		assert.Equal(t, invalid, refusal(s.call(t, http.MethodGet, file+"?sig="+right, "", bearer("wrong"))))
		assert.Equal(t, forbidden, refusal(s.call(t, http.MethodGet, file+"?sig="+right, "", noSpace)))
		code, _ := get(file+"?sig=wrong", app)
		assert.Equal(t, http.StatusOK, code)
	}
}

// TestFileLink_Routes signs the path of every route: three open, and on the
// others a signature changes nothing.
func TestFileLink_Routes(t *testing.T) {
	s, _ := newKeyServer(t, config.ModeManaged)
	gone, cancel := context.WithCancel(t.Context())
	cancel() // the client has left: a stream that opens ends at once
	var open []string
	for route := range routeAccessRules {
		method, path, _ := strings.Cut(route, " ")
		if strings.HasPrefix(path, "/ui") {
			continue // not registered
		}
		path = strings.Replace(path, "/debug/pprof/*", "/debug/pprof/cmdline", 1)
		call := func(query string) string {
			req := httptest.NewRequestWithContext(gone, method, path+query, strings.NewReader(`{"nope":1}`))
			req.Host = "127.0.0.1:2046"
			rec := httptest.NewRecorder()
			s.e.ServeHTTP(rec, req)
			return refusal(rec)
		}
		none, right, wrong := call(""), call("?sig="+s.sig(path)), call("?sig=wrong")
		assert.Equal(t, none, wrong, route)
		if none != right {
			assert.Empty(t, right, route)
			open = append(open, route)
		}
	}
	slices.Sort(open)
	assert.Equal(t, []string{
		"GET /v1/account/icon",
		"GET /v1/identities/:identity/icon",
		"GET /v1/spaces/:spaceId/files/:fileId/content",
	}, open)

	// The path is signed as it is sent, not decoded.
	const escaped, decoded = "/v1/identities/a%2Fb/icon", "/v1/identities/a/b/icon"
	for signed, code := range map[string]string{escaped: "identity.icon_not_found", decoded: "token.invalid"} {
		rec := s.call(t, http.MethodGet, escaped+"?sig="+s.sig(signed), "", nil)
		assert.Equal(t, code, errCode(t, rec.Body.Bytes()), signed)
	}

	s.d.cfg.Auth.RequireTokens = false
	assert.Equal(t, http.StatusOK, s.call(t, http.MethodGet, "/v1/spaces?sig=wrong", "", nil).Code)
}

// TestFileLink_Account: a link opens the account it was made for, and only
// while that one is open. The path of the avatar is the same in every account.
func TestFileLink_Account(t *testing.T) {
	const opens = "account.icon_not_found" // the handler's reply
	other := newTokenServer(t, config.ModeManaged, false).login(t, `{}`)
	for _, required := range []bool{true, false} {
		s := newTokenServer(t, config.ModeManaged, required)
		get := func(sig string) string {
			return errCode(t, s.call(t, http.MethodGet, iconPath+"?sig="+sig, "", nil).Body.Bytes())
		}
		assert.Equal(t, "auth.required", get(s.sig(iconPath)), "no account yet")
		first := s.login(t, `{}`)
		link := s.sig(iconPath)
		assert.Equal(t, opens, get(link))

		s.d.firstSync = func(context.Context, *anysyncsdk.SDK) error { return nil }
		s.login(t, `{"replace":true,"mnemonic":"`+other.Mnemonic+`"}`)
		waitOpen(t, s.d)
		assert.Equal(t, "token.invalid", get(link), "another account")
		assert.Equal(t, opens, get(s.sig(iconPath)))

		require.Equal(t, http.StatusNoContent, s.call(t, http.MethodDelete, "/v1/auth", "", s.owner).Code)
		assert.Equal(t, "auth.required", get(link), "no account")
		s.login(t, `{"mnemonic":"`+first.Mnemonic+`"}`)
		waitOpen(t, s.d)
		assert.Equal(t, opens, get(link), "the first account again")
	}
}

// TestFileLink_Standalone: without a control token there are no links, and
// nobody can sign with an empty one.
func TestFileLink_Standalone(t *testing.T) {
	s, _ := newKeyServer(t, config.ModeStandalone)
	require.Empty(t, s.d.controlToken)
	for _, sig := range []string{s.sig(iconPath), "wrong"} {
		s.d.cfg.Auth.RequireTokens = true
		assert.Equal(t, invalid, refusal(s.call(t, http.MethodGet, iconPath+"?sig="+sig, "", nil)))
		s.d.cfg.Auth.RequireTokens = false
		assert.Empty(t, refusal(s.call(t, http.MethodGet, iconPath+"?sig="+sig, "", nil)))
	}
}
