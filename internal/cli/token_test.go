package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
	"github.com/anyproto/any/internal/server"
)

// TestMain keeps the commands under test off the user's data dir: each one
// looks there for the token of the server it calls.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "any-cli-test")
	if err != nil {
		panic(err)
	}
	for _, name := range []string{"ANY_TOKEN", "ANY_CONTROL_TOKEN", "ANY_ACCOUNT", "ANY_MODE"} {
		os.Unsetenv(name)
	}
	os.Setenv("ANY_DATA_DIR", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

const testControlToken = "the-control-token"

// startServer runs a whole server that requires tokens over root, offline,
// until the test ends.
func startServer(t *testing.T, root, mode string) (addr string) {
	t.Helper()
	cfg := config.Defaults()
	cfg.DataDir, cfg.Listen.Addr, cfg.Mode = root, "127.0.0.1:0", mode
	cfg.Network.Nodeconf = string(config.NodeconfPlaceholder())
	cfg.Index.Enabled, cfg.P2P.Enabled = false, new(bool)
	cfg.Auth.RequireTokens = true
	ctx, cancel := context.WithCancel(context.Background())
	ready, done := make(chan string, 1), make(chan error, 1)
	go func() {
		done <- server.RunWith(ctx, cfg, server.RunOptions{ControlToken: testControlToken, Ready: func(addr string) { ready <- addr }})
	}()
	select {
	case addr = <-ready:
	case err := <-done:
		require.NoError(t, err, "the server did not start")
	}
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})
	// The server announces itself on stdout, which runCLI replaces: wait
	// until it serves.
	resp, err := http.Get("http://" + addr + "/v1/health")
	require.NoError(t, err)
	resp.Body.Close()
	return addr
}

// runJSON runs a command that prints a JSON reply. A name that is no
// command prints the help and exits 0.
func runJSON(t *testing.T, addr string, args ...string) (string, error) {
	t.Helper()
	out, err := runCLI(t, addr, args...)
	if err == nil {
		require.True(t, json.Valid([]byte(out)), "%v printed %q", args, out)
	}
	return out, err
}

// TestCLI_StandaloneServerToken: with tokens required the CLI needs nothing
// but the data dir of a standalone server, before an account is open too.
func TestCLI_StandaloneServerToken(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ANY_DATA_DIR", root)
	addr := startServer(t, root, config.ModeStandalone)

	out, err := runJSON(t, addr, "status")
	require.NoError(t, err)
	assert.Contains(t, out, "networkId", "the reply for a caller with a token")

	_, err = runJSON(t, addr, "auth", "login")
	require.NoError(t, err)
	for _, args := range [][]string{{"account"}, {"devices", "list"}, {"auth", "status"}, {"local-discovery", "off"}} {
		_, err = runJSON(t, addr, args...)
		assert.NoError(t, err, args)
	}
	// Without --addr the CLI finds the server, and its token, by the data dir.
	require.Equal(t, addr, discoverAddr())
	named, err := runJSON(t, addr, "account")
	require.NoError(t, err)
	found, err := runJSON(t, "", "account")
	require.NoError(t, err)
	assert.Equal(t, named, found)

	out, err = runJSON(t, addr, "token", "create", "bao", "--tied-to-account")
	require.NoError(t, err)
	var made api.TokenResponse
	require.NoError(t, json.Unmarshal([]byte(out), &made))
	require.NotEmpty(t, made.Token)

	// A token the user names wins over the file, and is what it is.
	t.Setenv("ANY_TOKEN", made.Token)
	_, err = runJSON(t, addr, "devices", "list")
	assert.NoError(t, err)
	_, err = runJSON(t, addr, "token", "create", "another")
	assert.ErrorContains(t, err, "token.forbidden")
	_, err = runJSON(t, addr, "devices", "list", "--api-token", "a-wrong-token")
	require.ErrorContains(t, err, "token.invalid")
	assert.NotContains(t, err.Error(), "a-wrong-token")
	assert.Equal(t, 1, exitCode(err))

	// The data dir of another server has no token for this one.
	t.Setenv("ANY_TOKEN", "")
	t.Setenv("ANY_DATA_DIR", t.TempDir())
	_, err = runJSON(t, addr, "devices", "list")
	assert.ErrorContains(t, err, "token.invalid")
	out, err = runJSON(t, addr, "status")
	require.NoError(t, err)
	assert.NotContains(t, out, "account", "the reply for any caller")
	assert.Contains(t, out, `"tokensRequired": true`)
}

// TestCLI_Keys: `any key` makes, lists, changes and revokes a key, and the
// CLI works with one in its space only.
func TestCLI_Keys(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ANY_DATA_DIR", root)
	addr := startServer(t, root, config.ModeStandalone)
	_, err := runJSON(t, addr, "auth", "login")
	require.NoError(t, err)
	newSpace := func() string {
		var made api.SpaceInfo
		out, err := runJSON(t, addr, "space", "create", "--name", "a space")
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal([]byte(out), &made))
		return made.Id
	}
	own, other := newSpace(), newSpace()

	_, err = runCLI(t, addr, "key", "create", "a tool", "--space", own)
	assert.ErrorContains(t, err, own+"=read")
	out, err := runJSON(t, addr, "key", "create", "a tool", "--app", "any-agents", "--space", own+"=write", "--space", other+"=read")
	require.NoError(t, err)
	var made api.KeyCreateResponse
	require.NoError(t, json.Unmarshal([]byte(out), &made))
	assert.Equal(t, "any-agents", made.App)
	assert.Equal(t, []api.KeySpace{{SpaceId: own, Access: "write"}, {SpaceId: other, Access: "read"}}, made.Spaces)

	_, err = runCLI(t, addr, "key", "change", made.Id, "a tool")
	assert.ErrorContains(t, err, "at least one of the flags")
	_, err = runJSON(t, addr, "key", "change", made.Id, "renamed", "--space", own+"=read")
	require.NoError(t, err)
	out, err = runJSON(t, addr, "key", "list")
	require.NoError(t, err)
	assert.Contains(t, out, `"renamed"`)
	assert.NotContains(t, out, made.Key)

	t.Setenv("ANY_TOKEN", made.Key)
	_, err = runJSON(t, addr, "space", "get", own)
	assert.NoError(t, err)
	_, err = runJSON(t, addr, "space", "get", other)
	assert.ErrorContains(t, err, "token.forbidden")
	_, err = runJSON(t, addr, "key", "list")
	assert.ErrorContains(t, err, "token.forbidden")
	t.Setenv("ANY_TOKEN", "")
	_, err = runCLI(t, addr, "key", "revoke", made.Id)
	require.NoError(t, err)
	t.Setenv("ANY_TOKEN", made.Key)
	_, err = runJSON(t, addr, "space", "get", own)
	assert.ErrorContains(t, err, "token.invalid")

	t.Setenv("ANY_TOKEN", "")
	out, err = runJSON(t, addr, "key", "create", "anyrt", "--full-access")
	require.NoError(t, err)
	made = api.KeyCreateResponse{}
	require.NoError(t, json.Unmarshal([]byte(out), &made))
	assert.True(t, made.FullAccess)
	_, err = runJSON(t, addr, "key", "create", "reader", "--all-spaces", "read")
	require.NoError(t, err)
	t.Setenv("ANY_TOKEN", made.Key)
	_, err = runJSON(t, addr, "devices", "list")
	assert.NoError(t, err)
}

// runTyped runs a command with the text typed into its terminal, and returns
// what it shows there.
func runTyped(t *testing.T, addr, typed string, args ...string) (string, error) {
	t.Helper()
	in, err := os.CreateTemp(t.TempDir(), "stdin")
	require.NoError(t, err)
	defer in.Close()
	shown, err := os.CreateTemp(t.TempDir(), "stderr")
	require.NoError(t, err)
	defer shown.Close()
	_, err = in.WriteString(typed)
	require.NoError(t, err)
	_, err = in.Seek(0, io.SeekStart)
	require.NoError(t, err)

	stdin, stderr := os.Stdin, os.Stderr
	os.Stdin, os.Stderr = in, shown
	out, runErr := runCLI(t, addr, args...)
	os.Stdin, os.Stderr = stdin, stderr
	assert.Empty(t, out)
	raw, err := os.ReadFile(shown.Name())
	require.NoError(t, err)
	return string(raw), runErr
}

// TestCLI_KeyRequests: a tool without a token asks, the user approves in the
// terminal or in a script, and the tool works with its key.
func TestCLI_KeyRequests(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ANY_DATA_DIR", root)
	addr := startServer(t, root, config.ModeStandalone)
	_, err := runJSON(t, addr, "auth", "login")
	require.NoError(t, err)
	for _, name := range []string{"Agents", "Team"} {
		_, err := runJSON(t, addr, "space", "create", "--name", name)
		require.NoError(t, err)
	}
	spaces, err := newClient(flags.Timeout).SpaceList(t.Context(), api.SpaceStatusActive) // the order of the terminal
	require.NoError(t, err)
	require.Len(t, spaces.Spaces, 2)
	first, second := spaces.Spaces[0].Id, spaces.Spaces[1].Id

	// The tool: plain HTTP, without a token until it has its key.
	key := ""
	post := func(path, body string, out any) int {
		req, err := http.NewRequest(http.MethodPost, "http://"+addr+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.NoError(t, json.NewDecoder(resp.Body).Decode(out))
		return resp.StatusCode
	}
	ask := func(body string) (made api.KeyRequestCreated) {
		require.Equal(t, http.StatusCreated, post("/v1/key-requests", body, &made))
		return made
	}
	collect := func(made api.KeyRequestCreated) (got api.KeyCollectResponse, status int) {
		status = post("/v1/key-requests/"+made.Id+"/collect", `{"secret":"`+made.Secret+`"}`, &got)
		return got, status
	}
	const wants = `{"app":"any-agents","name":"Any Agents","spaces":[
		{"bundle":"app:any-agents/private","title":"Memories","access":"write"},
		{"bundle":"app:any-agents/team","title":"Your team","access":"write"}]}`

	made := ask(wants)
	out, err := runJSON(t, addr, "key", "requests")
	require.NoError(t, err)
	assert.Contains(t, out, made.Code)
	assert.NotContains(t, out, made.Secret)
	for _, verb := range []string{"approve", "deny"} {
		_, err = runCLI(t, addr, "key", verb, "ABCDEF")
		assert.ErrorContains(t, err, "ABCDEF")
	}

	// Whatever is not a yes allows nothing.
	for typed, message := range map[string]string{
		"1\n2\nn\n": "key deny " + made.Code, "1\n2\n\n": "key deny", "": "--yes", "1\n": "--yes", "1\n2\n": "--yes",
	} {
		_, err = runTyped(t, addr, typed, "key", "approve", made.Code)
		assert.ErrorContains(t, err, message, "%q", typed)
	}
	got, _ := collect(made)
	require.Equal(t, api.KeyRequestWaiting, got.Status)

	shown, err := runTyped(t, addr, "1\n9\n2=all\n1=read, 2=read\ny\n", "key", "approve", strings.ToLower(made.Code))
	require.NoError(t, err, shown)
	for _, text := range []string{`"Any Agents" (any-agents)`, made.Code, "nobody has verified", `"Memories", to read and write`,
		`"Agents"`, `"Team"`, `"9" is not`, `"2=all" is not`, first + ", to read and write\n", second + ", to read\n", "Allowed."} {
		assert.Contains(t, shown, text)
	}
	got, _ = collect(made)
	require.Equal(t, api.KeyRequestAllowed, got.Status)
	assert.Equal(t, []api.KeySpace{{SpaceId: first, Access: "write"}, {SpaceId: second, Access: "read"}}, got.Spaces, "one entry with the wider access")
	require.Len(t, got.Wanted, 2)
	assert.Len(t, got.Wanted[0].Spaces, 1)
	assert.Len(t, got.Wanted[1].Spaces, 2)
	t.Setenv("ANY_TOKEN", got.Key)
	_, err = runJSON(t, addr, "space", "get", second)
	assert.NoError(t, err)
	t.Setenv("ANY_TOKEN", "")

	// More for the key it has: a choice replaces the access to that space.
	key = got.Key
	made = ask(wants)
	shown, err = runTyped(t, addr, "\n1=read\ny\n", "key", "approve", made.Code)
	require.NoError(t, err, shown)
	assert.Contains(t, shown, "more spaces for its key "+got.Id)
	assert.Contains(t, shown, first+", to read\n  - the rest of what its key opens\n")
	got, _ = collect(made)
	assert.Empty(t, got.Key)
	assert.Equal(t, []api.KeySpace{{SpaceId: first, Access: "read"}, {SpaceId: second, Access: "read"}}, got.Spaces)
	key = ""

	// In a script. The spaces are those of the flags, and nothing is asked.
	made = ask(wants)
	_, err = runCLI(t, addr, "key", "approve", made.Code, "--yes", "--space", first)
	assert.ErrorContains(t, err, first+"=read")
	_, err = runCLI(t, addr, "key", "approve", made.Code, "--yes", "--space", first+"=admin")
	assert.ErrorContains(t, err, "request.invalid_field")
	shown, err = runTyped(t, addr, "", "key", "approve", made.Code, "--yes",
		"--space", first+"=read:app:any-agents/team", "--space", first+"=read:app:any-agents/private", "--space", second+"=write")
	require.NoError(t, err)
	assert.Empty(t, shown)
	got, _ = collect(made)
	assert.Equal(t, []api.KeySpace{{SpaceId: first, Access: "read"}, {SpaceId: second, Access: "write"}}, got.Spaces)
	for _, answer := range got.Wanted {
		assert.Equal(t, []api.ApprovedSpace{{KeySpace: got.Spaces[0]}}, answer.Spaces)
	}

	// A tool that names no use, then a denied one.
	made = ask(`{"app":"notes","name":"Notes"}`)
	shown, err = runTyped(t, addr, "2\nyes\n", "key", "approve", made.Code)
	require.NoError(t, err, shown)
	got, _ = collect(made)
	assert.Equal(t, api.KeyAccess{Spaces: []api.KeySpace{{SpaceId: second, Access: "read"}}}, got.KeyAccess)

	// A space the tool has marked comes first and is the answer to Enter.
	made = ask(wants)
	shown, err = runTyped(t, addr, "2\n\ny\n", "key", "approve", made.Code)
	require.NoError(t, err, shown)
	assert.Contains(t, shown, `Spaces for "Memories", to read and write [none]: `)
	assert.NotContains(t, shown, "marked")
	got, _ = collect(made)
	key = got.Key
	require.Equal(t, http.StatusOK, post("/v1/spaces/"+second+"/bundles",
		`{"id":"app:any-agents/private","name":"Any Agents","xKey":"any-agents-private","hidden":true}`, &map[string]any{}))
	key = ""
	made = ask(wants)
	shown, err = runTyped(t, addr, "\nNone\ny\n", "key", "approve", made.Code)
	require.NoError(t, err, shown)
	assert.Regexp(t, `1  ".*"  `+second+`  marked app:any-agents/private\n  2  ".*"  `+first+`\n`, shown)
	assert.Contains(t, shown, "A tool that calls itself any-agents has used the marked ones before.\n")
	assert.NotContains(t, shown, "syncing")
	assert.Contains(t, shown, `Spaces for "Memories", to read and write [1]: `)
	assert.Contains(t, shown, `Spaces for "Your team", to read and write [none]: `)
	got, _ = collect(made)
	assert.Equal(t, []api.KeySpace{{SpaceId: second, Access: "write"}}, got.Spaces)
	assert.Equal(t, []api.WantedAnswer{
		{Bundle: "app:any-agents/private", State: api.WantedApproved, Spaces: []api.ApprovedSpace{{KeySpace: got.Spaces[0], Installed: true}}},
		{Bundle: "app:any-agents/team", State: api.WantedNone, Spaces: []api.ApprovedSpace{}},
	}, got.Wanted)

	made = ask(wants)
	_, err = runCLI(t, addr, "key", "deny", made.Code)
	require.NoError(t, err)
	_, status := collect(made)
	assert.Equal(t, http.StatusForbidden, status)
}

// TestCLI_ManagedServer: the control token creates the token that the
// commands on the account's data then use.
func TestCLI_ManagedServer(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ANY_DATA_DIR", root)
	addr := startServer(t, root, config.ModeManaged)

	_, err := runJSON(t, addr, "token", "create", "cli")
	require.ErrorContains(t, err, "control.forbidden")
	t.Setenv("ANY_CONTROL_TOKEN", testControlToken)
	_, err = runJSON(t, addr, "auth", "login")
	require.NoError(t, err)
	_, err = runJSON(t, addr, "devices", "list")
	require.ErrorContains(t, err, "token.invalid")

	out, err := runJSON(t, addr, "token", "create", "cli")
	require.NoError(t, err)
	var made api.TokenResponse
	require.NoError(t, json.Unmarshal([]byte(out), &made))
	t.Setenv("ANY_TOKEN", made.Token)
	_, err = runJSON(t, addr, "devices", "list")
	assert.NoError(t, err)
	_, err = runCLI(t, addr, "auth", "logout") // prints nothing
	assert.NoError(t, err, "both tokens at once")
}

// authServer sends the Authorization header and the body of each call to
// calls, and refuses them with the given code; an empty one means success.
func authServer(t *testing.T, code string) (addr string, calls chan string) {
	calls = make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls <- strings.TrimSpace(r.Header.Get("Authorization") + " " + string(body))
		w.Header().Set("Content-Type", "application/json")
		if code != "" {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprintf(w, `{"error":{"code":%q,"message":"refused"}}`, code)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), calls
}

// TestCLI_RefusedFileToken: a killed server leaves its token file, and the
// error for the token names it. A token the user chose is no file's.
func TestCLI_RefusedFileToken(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ANY_DATA_DIR", root)
	addr, calls := authServer(t, "token.invalid")
	file := config.ServerTokenPath(root, netip.MustParseAddrPort(addr))
	require.NoError(t, os.WriteFile(file, []byte("the-dead-one\n"), 0o600))
	refused := func() string {
		_, err := runCLI(t, addr, "devices", "list")
		require.ErrorContains(t, err, "token.invalid")
		assert.Equal(t, 1, exitCode(nameTokenFile(err)))
		return nameTokenFile(err).Error()
	}

	message := refused()
	assert.Contains(t, message, file)
	assert.NotContains(t, message, "the-dead-one")
	assert.Equal(t, "Bearer the-dead-one", <-calls)
	t.Setenv("ANY_TOKEN", "mine")
	assert.NotContains(t, refused(), file)
	assert.Equal(t, "Bearer mine", <-calls)
}

// TestCLI_TwoTokens: the commands with a --token of their own take the
// caller's token beside it.
func TestCLI_TwoTokens(t *testing.T) {
	addr, calls := authServer(t, "")
	for _, args := range [][]string{
		{"join", "--token", "the-invite"},
		{"push", "token", "set", "--platform", "ios", "--token", "the-device"},
	} {
		for _, line := range [][]string{append([]string{"--api-token", "mine"}, args...), append(args, "--api-token", "mine")} {
			_, err := runCLI(t, addr, line...)
			require.NoError(t, err, line)
			call := <-calls
			assert.True(t, strings.HasPrefix(call, "Bearer mine {"), call)
			assert.Contains(t, call, `"the-`, line)
		}
	}
	_, err := runCLI(t, addr, "status", "--token", "mine")
	assert.ErrorContains(t, err, "unknown flag")
}

// TestTokenFlagsHidden: the help never prints a token from the environment.
func TestTokenFlagsHidden(t *testing.T) {
	t.Setenv("ANY_TOKEN", "secret-app-token")
	t.Setenv("ANY_CONTROL_TOKEN", "secret-control-token")
	root := newRootCmd()
	var out strings.Builder
	root.SetOut(&out)
	root.SetArgs([]string{"token", "create", "--help"})
	require.NoError(t, root.Execute())
	assert.Contains(t, out.String(), "--api-token")
	assert.NotContains(t, out.String(), "secret-")
}

// TestKeyPrompt_Marked: what the terminal says about the marked spaces, and
// which of them Enter takes.
func TestKeyPrompt_Marked(t *testing.T) {
	const private, team = "app:any-agents/private", "app:any-agents/team"
	req := api.KeyRequest{App: "any-agents", Spaces: []api.WantedSpace{{Bundle: team, Title: "Team", Access: "write"}}}
	list := &api.KeyRequestListResponse{Syncing: true, Spaces: []api.SpaceMarks{
		{SpaceId: "a", Shared: true, Bundles: []string{"app:notes/team"}}, {SpaceId: "b", Bundles: []string{private}},
		{SpaceId: "c", Shared: true, Bundles: []string{team}}, {SpaceId: "d", Bundles: []string{private, team, "app:any-agents-2/x"}},
		{SpaceId: "e", Bundles: []string{team}},
	}}
	var shown strings.Builder
	p := &keyPrompt{in: bufio.NewReader(strings.NewReader("\n")), out: &shown, list: list}
	var answer api.KeyRequestAnswer
	require.NoError(t, p.choose(req, &answer))
	assert.Contains(t, shown.String(), `
  1  ""  b  marked `+private+`
  2  ""  c  marked `+team+`  (others are in it)
  3  ""  d  marked `+private+" "+team+`
  4  ""  e  marked `+team+`
  5  ""  a  (others are in it)
A tool that calls itself any-agents has used`)
	assert.Contains(t, shown.String(), "still syncing")
	assert.Contains(t, shown.String(), " [3 4]: ")
	write := func(id string) api.ChosenSpace {
		return api.ChosenSpace{KeySpace: api.KeySpace{SpaceId: id, Access: "write"}, Bundles: []string{team}}
	}
	assert.Equal(t, []api.ChosenSpace{write("d"), write("e")}, answer.Spaces)

	shown.Reset()
	p.list = &api.KeyRequestListResponse{Syncing: true}
	require.NoError(t, p.choose(req, &answer))
	assert.Regexp(t, "^Your spaces are still syncing: .*\n$", shown.String())
}
