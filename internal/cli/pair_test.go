package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
)

func runCLICmd(t *testing.T, addr, controlTok string, stdin string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	prev := flags
	t.Cleanup(func() { flags = prev })

	fullArgs := []string{"--addr", addr, "--timeout", "5s"}
	if controlTok != "" {
		fullArgs = append(fullArgs, "--control-token", controlTok)
	}
	fullArgs = append(fullArgs, args...)

	root := newRootCmd()
	var outBuf, errBuf bytes.Buffer
	root.SetOut(&outBuf)
	root.SetErr(&errBuf)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(fullArgs)
	err = root.ExecuteContext(context.Background())
	return outBuf.String(), errBuf.String(), err
}

func TestPairCLI_RejectsPositionalTokenArgsAndConflictingFlags(t *testing.T) {
	_, _, err := runCLICmd(t, "127.0.0.1:1", "", "", "auth", "pair", "ANYPAIR1SECRET")
	require.Error(t, err)

	_, _, err = runCLICmd(t, "127.0.0.1:1", "", "", "devices", "pair", "ANYPAIR1SECRET")
	require.Error(t, err)

	_, _, err = runCLICmd(t, "127.0.0.1:1", "", "", "devices", "pair", "--display", "--scan")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mutually exclusive")
}

func TestPairCLI_AuthPairDisplayManagedClaimAndEscaping(t *testing.T) {
	const (
		pairID     = "pair-j-1"
		token      = "ANYPAIR1TESTTOKENPAYLOAD"
		accountID  = "Aacc123"
		accountKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	)

	var (
		mu             sync.Mutex
		gotStart       api.AuthPairStartRequest
		gotCode        string
		gotConfirm     bool
		gotClaim       bool
		gotAuth        api.AuthRequest
		advanceOffer   = make(chan struct{})
		advanceGranted = make(chan struct{})
		advanceDone    = make(chan struct{})
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/auth":
			_ = json.NewEncoder(w).Encode(api.AuthStatusResponse{
				Mode:         "managed",
				Capabilities: api.AuthCapabilities{Deauthorize: true, SwitchAccount: true, Shutdown: true, Pair: true},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/pair":
			mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&gotStart)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(api.PairStartResponse{
				PairingId: pairID,
				Mode:      "display",
				Payload:   token,
				ExpiresAt: time.Now().Add(2 * time.Minute),
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/auth/pair/"+pairID+"/subscribe":
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			writeEv := func(ev string, v any) {
				b, _ := json.Marshal(v)
				_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, b)
				if fl != nil {
					fl.Flush()
				}
			}
			writeEv("ready", api.SubscribeReady{})
			writeEv("snapshot", api.AuthPairSnapshot{PairingId: pairID, Mode: "display", State: "awaiting_code"})
			<-advanceOffer
			writeEv("snapshot", api.AuthPairSnapshot{
				PairingId: pairID,
				Mode:      "display",
				State:     "offered",
				Offer: &api.PairOffer{
					AccountId:   accountID,
					AccountName: "Alice \"Admin\"\x1b[31m",
					NetworkId:   "Nnet1",
				},
			})
			<-advanceGranted
			writeEv("snapshot", api.AuthPairSnapshot{PairingId: pairID, Mode: "display", State: "granted", AccountId: accountID})
			<-advanceDone
			writeEv("snapshot", api.AuthPairSnapshot{PairingId: pairID, Mode: "display", State: "completed", AccountId: accountID, PeerId: "12D3KooWNew"})
			writeEv("closed", api.SubscribeClosed{Reason: api.SubscribeClosedSessionEnded})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/pair/"+pairID+"/code":
			var req api.PairCodeRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			gotCode = req.Code
			mu.Unlock()
			close(advanceOffer)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/pair/"+pairID+"/confirm":
			mu.Lock()
			gotConfirm = true
			mu.Unlock()
			close(advanceGranted)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/pair/"+pairID+"/claim":
			mu.Lock()
			gotClaim = true
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(api.AuthPairClaimResponse{AccountId: accountID, AccountKey: accountKey})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth":
			mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&gotAuth)
			mu.Unlock()
			close(advanceDone)
			_ = json.NewEncoder(w).Encode(api.AuthResponse{AccountId: accountID})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	stdout, stderr, err := runCLICmd(t, srv.Listener.Addr().String(), "ctl", "004207\ny\n",
		"auth", "pair", "--device-name", "My Box", "--replace")
	require.NoError(t, err, stderr)

	mu.Lock()
	assert.Equal(t, "display", gotStart.Mode)
	assert.Equal(t, "My Box", gotStart.DeviceName)
	assert.Equal(t, "004207", gotCode)
	assert.True(t, gotConfirm)
	assert.True(t, gotClaim)
	assert.Equal(t, accountKey, gotAuth.AccountKey)
	assert.True(t, gotAuth.Replace)
	mu.Unlock()

	// QR art, token, and sanitized offer name appear on stderr, never raw ESC.
	assert.Contains(t, stderr, "█")
	assert.Contains(t, stderr, token)
	assert.NotContains(t, stderr, "\x1b")

	// Final JSON on stdout includes claimed accountKey on managed servers and omits payload.
	var final authPairCLIOutput
	require.NoError(t, json.Unmarshal([]byte(stdout), &final))
	assert.Equal(t, "completed", final.State)
	assert.Equal(t, accountID, final.AccountId)
	assert.Equal(t, accountKey, final.AccountKey)
	assert.Equal(t, "12D3KooWNew", final.PeerId)
	assert.Empty(t, final.Payload)
	assert.NotContains(t, stdout, "\x1b")
}

func TestPairCLI_DevicesPairScanAndGrantUnconfirmedWarning(t *testing.T) {
	t.Run("scan_approval_and_completed", func(t *testing.T) {
		const (
			pairID = "pair-h-1"
			token  = "ANYPAIR1JOINERTOKEN"
		)
		var (
			mu         sync.Mutex
			gotStart   api.DevicePairStartRequest
			approvedCh = make(chan struct{})
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/devices/pair":
				mu.Lock()
				_ = json.NewDecoder(r.Body).Decode(&gotStart)
				mu.Unlock()
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(api.PairStartResponse{
					PairingId: pairID,
					Mode:      "scan",
					ExpiresAt: time.Now().Add(2 * time.Minute),
				})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/devices/pair/"+pairID+"/subscribe":
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				writeEv := func(ev string, v any) {
					b, _ := json.Marshal(v)
					_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, b)
					if fl != nil {
						fl.Flush()
					}
				}
				writeEv("ready", api.SubscribeReady{})
				writeEv("snapshot", api.DevicePairSnapshot{
					PairingId: pairID,
					Mode:      "scan",
					State:     "awaiting_approval",
					Peer:      &api.PairPeerInfo{Name: "SSH\x1b[32m Box", OS: "linux", Version: "0.2.0"},
				})
				<-approvedCh
				writeEv("snapshot", api.DevicePairSnapshot{PairingId: pairID, Mode: "scan", State: "completed", PeerId: "12D3KooWJoined", KeySent: true})
				writeEv("closed", api.SubscribeClosed{Reason: api.SubscribeClosedSessionEnded})
			case r.Method == http.MethodPost && r.URL.Path == "/v1/devices/pair/"+pairID+"/confirm":
				close(approvedCh)
				_ = json.NewEncoder(w).Encode(api.DevicePairConfirmResponse{Code: "019283"})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		stdout, stderr, err := runCLICmd(t, srv.Listener.Addr().String(), "", token+"\ny\n", "devices", "pair")
		require.NoError(t, err, stderr)

		mu.Lock()
		assert.Equal(t, "scan", gotStart.Mode)
		assert.Equal(t, token, gotStart.Payload)
		mu.Unlock()

		assert.Contains(t, stderr, "[self-reported]")
		assert.NotContains(t, stderr, "\x1b")
		assert.Contains(t, stderr, "Verification code: 019283")

		var final api.DevicePairSnapshot
		require.NoError(t, json.Unmarshal([]byte(stdout), &final))
		assert.Equal(t, "completed", final.State)
		assert.Equal(t, "12D3KooWJoined", final.PeerId)
		assert.True(t, final.KeySent)
		assert.Empty(t, final.Code)
		assert.Empty(t, final.Payload)
	})

	t.Run("display_key_sent_failure_warns_on_stderr", func(t *testing.T) {
		const pairID = "pair-h-2"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/devices/pair":
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(api.PairStartResponse{
					PairingId: pairID,
					Mode:      "display",
					Payload:   "ANYPAIR1HOLDERTOKEN",
					ExpiresAt: time.Now().Add(2 * time.Minute),
				})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/devices/pair/"+pairID+"/subscribe":
				w.Header().Set("Content-Type", "text/event-stream")
				b, _ := json.Marshal(api.DevicePairSnapshot{
					PairingId: pairID,
					Mode:      "display",
					State:     "failed",
					KeySent:   true,
					Error:     &api.APIError{Code: "pair.grant_unconfirmed", Message: "account seed was sent"},
				})
				_, _ = fmt.Fprintf(w, "event: ready\ndata: {}\n\nevent: snapshot\ndata: %s\n\nevent: closed\ndata: {\"reason\":\"session_ended\"}\n\n", b)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		stdout, stderr, err := runCLICmd(t, srv.Listener.Addr().String(), "", "", "devices", "pair", "--display", "--no-qr")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "pair.grant_unconfirmed")
		assert.Contains(t, stderr, "Pairing token: ANYPAIR1HOLDERTOKEN")
		assert.NotContains(t, stderr, "█")
		assert.Contains(t, stderr, "WARNING: account key was already sent")
		assert.Empty(t, stdout)
	})
}

func TestPairCLIChildHelper(t *testing.T) {
	args := os.Getenv("ANY_PAIR_CLI_TEST_ARGS")
	if args == "" {
		t.Skip("subprocess helper")
	}
	os.Args = append([]string{"any"}, strings.Split(args, "\x1f")...)
	os.Exit(Execute())
}

type pairCLISyncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *pairCLISyncBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *pairCLISyncBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type pairCLIChild struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout pairCLISyncBuf
	stderr pairCLISyncBuf
	done   chan int
}

func startPairCLIChild(t *testing.T, addr string, args ...string) *pairCLIChild {
	t.Helper()
	return startPairCLIChildEnv(t, addr, nil, args...)
}

func startPairCLIChildEnv(t *testing.T, addr string, extraEnv []string, args ...string) *pairCLIChild {
	t.Helper()
	full := append([]string{"--addr", addr}, args...)
	c := &pairCLIChild{done: make(chan int, 1)}
	c.cmd = exec.Command(os.Args[0], "-test.run=^TestPairCLIChildHelper$")
	env := append(os.Environ(), "ANY_PAIR_CLI_TEST_ARGS="+strings.Join(full, "\x1f"), "ANY_DATA_DIR="+t.TempDir())
	env = append(env, extraEnv...)
	c.cmd.Env = env
	c.cmd.Stdout, c.cmd.Stderr = &c.stdout, &c.stderr
	var err error
	c.stdin, err = c.cmd.StdinPipe()
	require.NoError(t, err)
	require.NoError(t, c.cmd.Start())
	go func() {
		_ = c.cmd.Wait()
		c.done <- c.cmd.ProcessState.ExitCode()
	}()
	t.Cleanup(func() { _ = c.cmd.Process.Kill() })
	return c
}

func (c *pairCLIChild) waitExit(t *testing.T) int {
	t.Helper()
	select {
	case code := <-c.done:
		return code
	case <-time.After(15 * time.Second):
		require.FailNowf(t, "cli subprocess did not exit", "stderr=%q", c.stderr.String())
		return 0
	}
}

func (c *pairCLIChild) waitStderr(t *testing.T, sub string) {
	t.Helper()
	require.Eventually(t, func() bool {
		return strings.Contains(c.stderr.String(), sub)
	}, 10*time.Second, 10*time.Millisecond, "stderr=%q", c.stderr.String())
}

type fakePairServer struct {
	mu            sync.Mutex
	calls         []string
	bodies        map[string]string
	snaps         chan any
	mode          string
	accountId     string
	loginPending  bool
	code          string
	startErr      int
	deleteErr     int
	holderGetSnap *api.DevicePairSnapshot
	joinerGetSnap *api.AuthPairSnapshot
	startFn       func(w http.ResponseWriter, r *http.Request)
	claimFn       func(w http.ResponseWriter, r *http.Request)
	authFn        func(w http.ResponseWriter, r *http.Request)
	onCode        func(string)
	onConfirm     func()
}

func newFakePairServer() *fakePairServer {
	return &fakePairServer{
		snaps:  make(chan any, 32),
		bodies: map[string]string{},
		mode:   "standalone",
		code:   "019283",
	}
}

func (f *fakePairServer) hasCall(call string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == call {
			return true
		}
	}
	return false
}

func (f *fakePairServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	key := r.Method + " " + r.URL.Path
	f.mu.Lock()
	f.calls = append(f.calls, key)
	f.bodies[key] = string(body)
	f.mu.Unlock()
	fail := func(status int, code, msg string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(api.ErrorEnvelope{Error: api.APIError{Code: code, Message: msg}})
	}
	switch {
	case key == "GET /v1/auth":
		resp := api.AuthStatusResponse{
			Mode:       f.mode,
			AccountId:  f.accountId,
			Authorized: f.accountId != "",
		}
		if f.loginPending {
			resp.Login = &api.LoginState{AccountId: "Apending", Sync: "offline"}
		}
		_ = json.NewEncoder(w).Encode(resp)
	case key == "POST /v1/auth":
		f.authFn(w, r)
	case key == "POST /v1/auth/pair", key == "POST /v1/devices/pair":
		if f.startFn != nil {
			f.startFn(w, r)
			return
		}
		if f.startErr != 0 {
			fail(f.startErr, "internal", "pairing error")
			return
		}
		var req api.AuthPairStartRequest
		_ = json.Unmarshal(body, &req)
		out := api.PairStartResponse{PairingId: "p1", Mode: req.Mode, ExpiresAt: time.Now().UTC().Add(2 * time.Minute)}
		if req.Mode == "display" {
			out.Payload = "ANYPAIR1" + strings.Repeat("ABCDEFGH23456789", 8)
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(out)
	case strings.HasSuffix(key, "/subscribe"):
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "event: ready\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case s := <-f.snaps:
				if s == "cut" {
					panic(http.ErrAbortHandler)
				}
				if reason, ok := s.(string); ok {
					_, _ = fmt.Fprintf(w, "event: closed\ndata: {\"reason\":%q}\n\n", reason)
					w.(http.Flusher).Flush()
					return
				}
				b, _ := json.Marshal(s)
				_, _ = fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", b)
				w.(http.Flusher).Flush()
			}
		}
	case strings.HasSuffix(key, "/code"):
		var req api.PairCodeRequest
		_ = json.Unmarshal(body, &req)
		if len(req.Code) != 6 {
			fail(http.StatusBadRequest, "pair.bad_code", "verification code must be 6 digits")
			return
		}
		if f.onCode != nil {
			f.onCode(req.Code)
		}
		w.WriteHeader(http.StatusNoContent)
	case strings.HasSuffix(key, "/claim"):
		if f.claimFn != nil {
			f.claimFn(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(api.AuthPairClaimResponse{AccountId: "Aacc", AccountKey: "SEEDSEEDSEED"})
	case key == "GET /v1/auth/pair/p1":
		if f.joinerGetSnap != nil {
			_ = json.NewEncoder(w).Encode(f.joinerGetSnap)
			return
		}
		_ = json.NewEncoder(w).Encode(api.AuthPairSnapshot{PairingId: "p1", Mode: "display", State: "failed"})
	case key == "GET /v1/devices/pair/p1":
		if f.holderGetSnap != nil {
			_ = json.NewEncoder(w).Encode(f.holderGetSnap)
			return
		}
		_ = json.NewEncoder(w).Encode(api.DevicePairSnapshot{PairingId: "p1", Mode: "display", State: "failed"})
	case key == "POST /v1/devices/pair/p1/confirm":
		_ = json.NewEncoder(w).Encode(api.DevicePairConfirmResponse{Code: f.code})
		if f.onConfirm != nil {
			f.onConfirm()
		}
	case strings.HasSuffix(key, "/confirm"):
		w.WriteHeader(http.StatusNoContent)
		if f.onConfirm != nil {
			f.onConfirm()
		}
	case r.Method == http.MethodDelete:
		if f.deleteErr != 0 {
			fail(f.deleteErr, "internal", "delete failed")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func startFakePairHTTP(t *testing.T, f *fakePairServer) string {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.CloseClientConnections)
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

func TestPairCLI_PromptEOFAndBadCodeReprompt(t *testing.T) {
	const joinDel, holdDel = "DELETE /v1/auth/pair/p1", "DELETE /v1/devices/pair/p1"

	t.Run("eof_on_prompts", func(t *testing.T) {
		f := newFakePairServer()
		f.snaps <- api.AuthPairSnapshot{State: "awaiting_code"}
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr")
		require.NoError(t, c.stdin.Close())
		assert.Equal(t, 1, c.waitExit(t))
		assert.False(t, f.hasCall("POST /v1/auth/pair/p1/code"))
		assert.True(t, f.hasCall(joinDel))

		f2 := newFakePairServer()
		f2.snaps <- api.DevicePairSnapshot{State: "awaiting_approval", Peer: &api.PairPeerInfo{Name: "x"}}
		c2 := startPairCLIChild(t, startFakePairHTTP(t, f2), "devices", "pair", "--display", "--no-qr")
		require.NoError(t, c2.stdin.Close())
		assert.Equal(t, 1, c2.waitExit(t))
		assert.NotContains(t, c2.stderr.String(), "rejected by user")
		f3 := newFakePairServer()
		f3.snaps <- api.AuthPairSnapshot{State: "offered", Offer: &api.PairOffer{AccountId: "Aacc", NetworkId: "N"}}
		c3 := startPairCLIChild(t, startFakePairHTTP(t, f3), "auth", "pair", "--no-qr")
		require.NoError(t, c3.stdin.Close())
		assert.Equal(t, 1, c3.waitExit(t))
		assert.True(t, f3.hasCall(joinDel))
	})

	t.Run("five_digit_code_reprompts_without_cancel", func(t *testing.T) {
		f := newFakePairServer()
		var gotCode string
		f.onCode = func(code string) {
			gotCode = code
			f.snaps <- api.AuthPairSnapshot{State: "granted", AccountId: "Aacc"}
			f.snaps <- api.AuthPairSnapshot{State: "completed", AccountId: "Aacc", PeerId: "12D3KooW"}
			f.snaps <- api.SubscribeClosedSessionEnded
		}
		f.snaps <- api.AuthPairSnapshot{State: "awaiting_code"}
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr")
		_, _ = io.WriteString(c.stdin, "49320\n493201\n")
		assert.Equal(t, 0, c.waitExit(t), c.stderr.String())
		assert.Equal(t, "493201", gotCode)
		assert.False(t, f.hasCall(joinDel))
		assert.False(t, f.hasCall("POST /v1/auth/pair/p1/claim"), "standalone joiner must never call /claim")
		assert.Contains(t, c.stderr.String(), "Code must be 6 digits.")
		assert.NotContains(t, c.stdout.String(), "accountKey")
	})

	t.Run("blank_lines_reprompt_and_explicit_no_cancels", func(t *testing.T) {
		// Typed-ahead blank lines after token or code re-print the [y/N] prompt and wait for y/n.
		fHOK := newFakePairServer()
		fHOK.onConfirm = func() {
			fHOK.snaps <- api.DevicePairSnapshot{State: "completed", PeerId: "12D3KooW", KeySent: true}
			fHOK.snaps <- api.SubscribeClosedSessionEnded
		}
		fHOK.snaps <- api.DevicePairSnapshot{State: "awaiting_approval", Peer: &api.PairPeerInfo{Name: "x"}}
		cHOK := startPairCLIChild(t, startFakePairHTTP(t, fHOK), "devices", "pair")
		_, _ = io.WriteString(cHOK.stdin, "TOK\n\ny\n")
		assert.Equal(t, 0, cHOK.waitExit(t), cHOK.stderr.String())
		assert.Equal(t, 2, strings.Count(cHOK.stderr.String(), "Approve this device? [y/N]: "))

		fJOK := newFakePairServer()
		fJOK.onCode = func(string) {
			fJOK.snaps <- api.AuthPairSnapshot{State: "offered", Offer: &api.PairOffer{AccountId: "Aacc", NetworkId: "N"}}
		}
		fJOK.onConfirm = func() {
			fJOK.snaps <- api.AuthPairSnapshot{State: "completed", AccountId: "Aacc", PeerId: "12D3KooW"}
			fJOK.snaps <- api.SubscribeClosedSessionEnded
		}
		fJOK.snaps <- api.AuthPairSnapshot{State: "awaiting_code"}
		cJOK := startPairCLIChild(t, startFakePairHTTP(t, fJOK), "auth", "pair", "--no-qr")
		_, _ = io.WriteString(cJOK.stdin, "493201\n\ny\n")
		assert.Equal(t, 0, cJOK.waitExit(t), cJOK.stderr.String())
		assert.Equal(t, 2, strings.Count(cJOK.stderr.String(), "Accept this account? [y/N]: "))

		// Explicit non-yes answers (even after blank lines) decline and cancel the session.
		for _, ans := range []string{"\nn\n", "n\n", "maybe\n"} {
			fH := newFakePairServer()
			fH.snaps <- api.DevicePairSnapshot{State: "awaiting_approval", Peer: &api.PairPeerInfo{Name: "x"}}
			cH := startPairCLIChild(t, startFakePairHTTP(t, fH), "devices", "pair", "--display", "--no-qr")
			_, _ = io.WriteString(cH.stdin, ans)
			assert.Equal(t, 1, cH.waitExit(t), "holder ans=%q stderr=%s", ans, cH.stderr.String())
			assert.False(t, fH.hasCall("POST /v1/devices/pair/p1/confirm"), "holder ans=%q", ans)
			assert.True(t, fH.hasCall(holdDel), "holder ans=%q", ans)

			fJ := newFakePairServer()
			fJ.snaps <- api.AuthPairSnapshot{State: "offered", Offer: &api.PairOffer{AccountId: "Aacc", NetworkId: "N"}}
			cJ := startPairCLIChild(t, startFakePairHTTP(t, fJ), "auth", "pair", "--no-qr")
			_, _ = io.WriteString(cJ.stdin, ans)
			assert.Equal(t, 1, cJ.waitExit(t), "joiner ans=%q stderr=%s", ans, cJ.stderr.String())
			assert.False(t, fJ.hasCall("POST /v1/auth/pair/p1/confirm"), "joiner ans=%q", ans)
			assert.True(t, fJ.hasCall(joinDel), "joiner ans=%q", ans)
		}
	})

	t.Run("session_ends_while_waiting_at_prompt", func(t *testing.T) {
		f := newFakePairServer()
		f.snaps <- api.DevicePairSnapshot{State: "awaiting_approval", Peer: &api.PairPeerInfo{Name: "x"}}
		f.snaps <- api.DevicePairSnapshot{State: "failed", Error: &api.APIError{Code: "pair.peer_disconnected", Message: "peer disconnected"}}
		f.snaps <- api.SubscribeClosedSessionEnded
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "devices", "pair", "--display", "--no-qr")
		assert.Equal(t, 1, c.waitExit(t))
		assert.Contains(t, c.stderr.String(), "pair.peer_disconnected")
	})
}

func TestPairCLI_HostileServerStringsAndExitCodes(t *testing.T) {
	const holdDel = "DELETE /v1/devices/pair/p1"

	t.Run("hostile_strings_sanitized_in_stderr_and_stdout", func(t *testing.T) {
		hostile := "a\x1b[2Jb\u202ecod\u009b31m\nnext\r" + strings.Repeat("W", 5000)
		f := newFakePairServer()
		offer := &api.PairOffer{AccountId: "A", AccountName: hostile, NetworkId: "N"}
		f.onConfirm = func() {
			f.snaps <- api.AuthPairSnapshot{State: "completed", AccountId: "A", Offer: offer}
			f.snaps <- api.SubscribeClosedSessionEnded
		}
		f.snaps <- api.AuthPairSnapshot{State: "offered", Offer: offer}
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr", "--yes")
		require.Equal(t, 0, c.waitExit(t), c.stderr.String())
		for name, s := range map[string]string{"stderr": c.stderr.String(), "stdout": c.stdout.String()} {
			for _, bad := range []string{"\x1b", "\u202e", "\u009b", "\r"} {
				assert.NotContains(t, s, bad, "%s carries %q", name, bad)
			}
		}
		assert.Less(t, len(c.stderr.String()), 1024)

		// Holder peer metadata is also sanitized in both stderr and stdout JSON.
		fH := newFakePairServer()
		peer := &api.PairPeerInfo{Name: hostile, OS: "linux\x1b[31m", Version: "1.0\u202e"}
		fH.onConfirm = func() {
			fH.snaps <- api.DevicePairSnapshot{State: "completed", Peer: peer, PeerId: "12D3KooW\x1b[0m", KeySent: true}
			fH.snaps <- api.SubscribeClosedSessionEnded
		}
		fH.snaps <- api.DevicePairSnapshot{State: "awaiting_approval", Peer: peer}
		cH := startPairCLIChild(t, startFakePairHTTP(t, fH), "devices", "pair", "--display", "--no-qr", "--yes")
		require.Equal(t, 0, cH.waitExit(t), cH.stderr.String())
		for name, s := range map[string]string{"stderr": cH.stderr.String(), "stdout": cH.stdout.String()} {
			for _, bad := range []string{"\x1b", "\u202e", "\u009b", "\r"} {
				assert.NotContains(t, s, bad, "holder %s carries %q", name, bad)
			}
		}
	})

	t.Run("exit_codes_and_stream_close_reasons", func(t *testing.T) {
		for _, tc := range []struct {
			code string
			want int
		}{
			{"pair.wrong_code", 1},
			{"storage.no_space", 2},
			{"pair.boot_failed", 2},
			{"internal", 2},
		} {
			f := newFakePairServer()
			f.snaps <- api.AuthPairSnapshot{State: "failed", Error: &api.APIError{Code: tc.code, Message: "m"}}
			f.snaps <- api.SubscribeClosedSessionEnded
			c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr")
			assert.Equal(t, tc.want, c.waitExit(t), tc.code)
		}

		for _, tc := range []struct {
			reason   string
			wantDel  bool
			wantCode int
		}{
			{"cut", true, 2},
			{api.SubscribeClosedServerShutdown, false, 2},
			{api.SubscribeClosedDeauthorized, false, 1},
		} {
			f := newFakePairServer()
			f.snaps <- api.DevicePairSnapshot{State: "waiting"}
			f.snaps <- tc.reason
			c := startPairCLIChild(t, startFakePairHTTP(t, f), "devices", "pair", "--display", "--no-qr")
			assert.Equal(t, tc.wantCode, c.waitExit(t), tc.reason)
			assert.Equal(t, tc.wantDel, f.hasCall(holdDel), tc.reason)
			if tc.reason != "cut" {
				assert.Contains(t, c.stderr.String(), tc.reason)
			}
		}
	})
}

func TestPairCLI_ManagedPrecheckAndSlowBoot(t *testing.T) {
	const joinDel = "DELETE /v1/auth/pair/p1"

	t.Run("managed_preflight_no_replace", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			acctID  string
			pending bool
		}{
			{"authorized", "Aother", false},
			{"login_pending", "", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakePairServer()
				f.mode, f.accountId, f.loginPending = "managed", tc.acctID, tc.pending
				c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr", "--yes")
				assert.Equal(t, 1, c.waitExit(t))
				assert.False(t, f.hasCall("POST /v1/auth/pair"))
				assert.Contains(t, c.stderr.String(), "--replace")
			})
		}
	})

	t.Run("slow_claim_and_boot_ignore_short_http_timeout", func(t *testing.T) {
		f := newFakePairServer()
		f.mode = "managed"
		f.claimFn = func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(500 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(api.AuthPairClaimResponse{AccountId: "Aacc", AccountKey: "SEEDSEEDSEED"})
		}
		f.authFn = func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(500 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(api.AuthResponse{AccountId: "Aacc"})
			f.snaps <- api.AuthPairSnapshot{State: "completed", AccountId: "Aacc", PeerId: "12D3KooW"}
			f.snaps <- api.SubscribeClosedSessionEnded
		}
		f.snaps <- api.AuthPairSnapshot{State: "granted", AccountId: "Aacc"}
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "--timeout", "250ms", "auth", "pair", "--no-qr", "--yes")
		require.Equal(t, 0, c.waitExit(t), c.stderr.String())
		assert.False(t, f.hasCall(joinDel))
		var out authPairCLIOutput
		require.NoError(t, json.Unmarshal([]byte(c.stdout.String()), &out))
		assert.Equal(t, "SEEDSEEDSEED", out.AccountKey)
	})

	t.Run("managed_prints_claimed_key_on_post_claim_failure", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			authFn   func(w http.ResponseWriter, r *http.Request)
			wantDel  bool
			wantExit int
		}{
			{
				name: "authorize_500",
				authFn: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					_ = json.NewEncoder(w).Encode(api.ErrorEnvelope{Error: api.APIError{Code: "internal", Message: "boot failed"}})
				},
				wantDel:  true,
				wantExit: 2,
			},
			{
				name: "authorize_connection_drop",
				authFn: func(_ http.ResponseWriter, _ *http.Request) {
					panic(http.ErrAbortHandler)
				},
				wantDel:  false,
				wantExit: 3,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakePairServer()
				f.mode = "managed"
				f.authFn = tc.authFn
				f.snaps <- api.AuthPairSnapshot{State: "granted", AccountId: "Aacc"}
				c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr", "--yes")
				assert.Equal(t, tc.wantExit, c.waitExit(t), "stderr=%s", c.stderr.String())
				var out authPairCLIOutput
				require.NoError(t, json.Unmarshal([]byte(c.stdout.String()), &out), "stdout=%q", c.stdout.String())
				assert.Equal(t, "SEEDSEEDSEED", out.AccountKey)
				assert.Equal(t, "Aacc", out.AccountId)
				assert.NotContains(t, c.stderr.String(), "SEEDSEEDSEED")
				assert.Contains(t, strings.ToLower(c.stderr.String()), "account key")
				assert.Equal(t, tc.wantDel, f.hasCall(joinDel), tc.name)
				if tc.name == "authorize_connection_drop" {
					assert.Contains(t, c.stderr.String(), "outcome is unknown")
					assert.Contains(t, c.stderr.String(), "GET /v1/auth")
				}
			})
		}
	})
}

func TestPairCLI_HolderKeySentWarning(t *testing.T) {
	t.Run("warns_after_key_sent_on_stream_end", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			event    any
			wantExit int
		}{
			{name: "stream_cut", event: "cut", wantExit: 2},
			{name: "server_shutdown", event: api.SubscribeClosedServerShutdown, wantExit: 2},
			{name: "deauthorized", event: api.SubscribeClosedDeauthorized, wantExit: 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakePairServer()
				f.snaps <- api.DevicePairSnapshot{State: "granted", KeySent: true}
				f.snaps <- tc.event
				c := startPairCLIChild(t, startFakePairHTTP(t, f), "devices", "pair", "--display", "--no-qr")
				assert.Equal(t, tc.wantExit, c.waitExit(t), "stderr=%s", c.stderr.String())
				assert.Contains(t, c.stderr.String(), "WARNING: account key was already sent")
			})
		}
	})
}

// TestPairCLI_ContextCancellationPortable exercises runner cancellation logic
// on all platforms (including Windows) without os.Process.Signal.
func TestPairCLI_ContextCancellationPortable(t *testing.T) {
	t.Run("standalone_cancel_detects_committed_login", func(t *testing.T) {
		f := newFakePairServer()
		f.joinerGetSnap = &api.AuthPairSnapshot{PairingId: "p1", Mode: "display", State: "completed", AccountId: "Aacc", PeerId: "12D3KooW"}
		addr := startFakePairHTTP(t, f)

		parentCtx := context.Background()
		sigCtx, cancelSig := context.WithCancel(parentCtx)
		var outBuf, errBuf bytes.Buffer
		lr := newLineReader(strings.NewReader(""))
		defer lr.close()

		r := &authPairRunner{
			parentCtx: parentCtx,
			ctx:       sigCtx,
			opts:      authPairOpts{noQR: true},
			stdout:    &outBuf,
			outErr:    &pairStderr{w: &errBuf},
			lr:        lr,
			cl:        client.New(addr, 5*time.Second),
			streamCl:  client.New(addr, 0).WithoutTimeout(),
		}
		done := make(chan error, 1)
		go func() { done <- r.run() }()
		require.Eventually(t, func() bool { return f.hasCall("GET /v1/auth/pair/p1/subscribe") }, 5*time.Second, 10*time.Millisecond)
		cancelSig()
		err := <-done
		require.Error(t, err)
		assert.Contains(t, err.Error(), "authorized on server before signal")
		assert.True(t, f.hasCall("DELETE /v1/auth/pair/p1"))
		assert.True(t, f.hasCall("GET /v1/auth/pair/p1"))
	})

	t.Run("failed_cancel_warns_on_stderr", func(t *testing.T) {
		f := newFakePairServer()
		f.deleteErr = http.StatusInternalServerError
		addr := startFakePairHTTP(t, f)

		parentCtx := context.Background()
		sigCtx, cancelSig := context.WithCancel(parentCtx)
		var outBuf, errBuf bytes.Buffer
		lr := newLineReader(strings.NewReader(""))
		defer lr.close()

		r := &authPairRunner{
			parentCtx: parentCtx,
			ctx:       sigCtx,
			opts:      authPairOpts{noQR: true},
			stdout:    &outBuf,
			outErr:    &pairStderr{w: &errBuf},
			lr:        lr,
			cl:        client.New(addr, 5*time.Second),
			streamCl:  client.New(addr, 0).WithoutTimeout(),
		}
		done := make(chan error, 1)
		go func() { done <- r.run() }()
		require.Eventually(t, func() bool { return f.hasCall("GET /v1/auth/pair/p1/subscribe") }, 5*time.Second, 10*time.Millisecond)
		cancelSig()
		err := <-done
		require.Error(t, err)
		assert.Contains(t, errBuf.String(), "WARNING: failed to cancel pairing session")
	})

	t.Run("holder_cancel_checks_post_cancel_get_for_key_sent", func(t *testing.T) {
		f := newFakePairServer()
		f.holderGetSnap = &api.DevicePairSnapshot{PairingId: "p1", State: "failed", KeySent: true}
		addr := startFakePairHTTP(t, f)

		parentCtx := context.Background()
		sigCtx, cancelSig := context.WithCancel(parentCtx)
		var outBuf, errBuf bytes.Buffer
		lr := newLineReader(strings.NewReader(""))
		defer lr.close()

		r := &devicePairRunner{
			parentCtx: parentCtx,
			ctx:       sigCtx,
			opts:      devicePairOpts{display: true, noQR: true},
			stdout:    &outBuf,
			outErr:    &pairStderr{w: &errBuf},
			lr:        lr,
			cl:        client.New(addr, 5*time.Second),
			streamCl:  client.New(addr, 0).WithoutTimeout(),
		}
		done := make(chan error, 1)
		go func() { done <- r.run() }()
		require.Eventually(t, func() bool { return f.hasCall("GET /v1/devices/pair/p1/subscribe") }, 5*time.Second, 10*time.Millisecond)
		cancelSig()
		err := <-done
		require.Error(t, err)
		assert.Contains(t, errBuf.String(), "WARNING: account key was already sent")
	})

	t.Run("start_post_cancel_grace_cancels_session", func(t *testing.T) {
		inStart := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
		f := newFakePairServer()
		f.startFn = func(w http.ResponseWriter, _ *http.Request) {
			close(inStart)
			<-release
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(api.PairStartResponse{
				PairingId: "p1",
				Mode:      "display",
				Payload:   "ANYPAIR1" + strings.Repeat("A", 64),
				ExpiresAt: time.Now().UTC().Add(2 * time.Minute),
			})
		}
		addr := startFakePairHTTP(t, f)
		t.Cleanup(releaseNow)

		parentCtx := context.Background()
		sigCtx, cancelSig := context.WithCancel(parentCtx)
		var outBuf, errBuf bytes.Buffer
		lr := newLineReader(strings.NewReader(""))
		defer lr.close()

		r := &authPairRunner{
			parentCtx: parentCtx,
			ctx:       sigCtx,
			opts:      authPairOpts{noQR: true},
			stdout:    &outBuf,
			outErr:    &pairStderr{w: &errBuf},
			lr:        lr,
			cl:        client.New(addr, 5*time.Second),
			streamCl:  client.New(addr, 0).WithoutTimeout(),
		}
		done := make(chan error, 1)
		go func() { done <- r.run() }()
		select {
		case <-inStart:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "POST /v1/auth/pair was never reached")
		}
		cancelSig()
		time.Sleep(30 * time.Millisecond)
		releaseNow()
		err := <-done
		require.Error(t, err)
		assert.True(t, f.hasCall("DELETE /v1/auth/pair/p1"), "expected session cancel after in-flight start completed")
	})

	t.Run("start_post_hang_cancelled_by_signal", func(t *testing.T) {
		inStart := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
		f := newFakePairServer()
		f.startFn = func(_ http.ResponseWriter, r *http.Request) {
			close(inStart)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		addr := startFakePairHTTP(t, f)
		t.Cleanup(releaseNow)

		parentCtx := context.Background()
		sigCtx, cancelSig := context.WithCancel(parentCtx)
		var outBuf, errBuf bytes.Buffer
		lr := newLineReader(strings.NewReader(""))
		defer lr.close()

		r := &authPairRunner{
			parentCtx: parentCtx,
			ctx:       sigCtx,
			opts:      authPairOpts{noQR: true},
			stdout:    &outBuf,
			outErr:    &pairStderr{w: &errBuf},
			lr:        lr,
			cl:        client.New(addr, 5*time.Second),
			streamCl:  client.New(addr, 0).WithoutTimeout(),
		}
		done := make(chan error, 1)
		go func() { done <- r.run() }()
		select {
		case <-inStart:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "POST /v1/auth/pair was never reached")
		}
		start := time.Now()
		cancelSig()
		select {
		case err := <-done:
			require.Error(t, err)
		case <-time.After(2 * time.Second):
			require.FailNow(t, "hung start POST was not cancelled on signal")
		}
		assert.Less(t, time.Since(start), time.Second)
	})

	t.Run("managed_post_claim_cancel_finishes_authorize_without_delete", func(t *testing.T) {
		inAuth := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
		f := newFakePairServer()
		f.mode = "managed"
		f.authFn = func(w http.ResponseWriter, _ *http.Request) {
			close(inAuth)
			<-release
			_ = json.NewEncoder(w).Encode(api.AuthResponse{AccountId: "Aacc"})
		}
		f.snaps <- api.AuthPairSnapshot{State: "granted", AccountId: "Aacc"}
		addr := startFakePairHTTP(t, f)
		t.Cleanup(releaseNow)

		parentCtx := context.Background()
		sigCtx, cancelSig := context.WithCancel(parentCtx)
		var outBuf, errBuf bytes.Buffer
		lr := newLineReader(strings.NewReader(""))
		defer lr.close()

		r := &authPairRunner{
			parentCtx: parentCtx,
			ctx:       sigCtx,
			opts:      authPairOpts{noQR: true, yes: true},
			stdout:    &outBuf,
			outErr:    &pairStderr{w: &errBuf},
			lr:        lr,
			cl:        client.New(addr, 5*time.Second),
			streamCl:  client.New(addr, 0).WithoutTimeout(),
		}
		done := make(chan error, 1)
		go func() { done <- r.run() }()
		select {
		case <-inAuth:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "POST /v1/auth was never reached")
		}
		cancelSig()
		time.Sleep(30 * time.Millisecond)
		releaseNow()
		err := <-done
		require.Error(t, err)
		assert.Contains(t, err.Error(), "authorized on server before signal")
		assert.Contains(t, outBuf.String(), "SEEDSEEDSEED")
		assert.False(t, f.hasCall("DELETE /v1/auth/pair/p1"), "must not send DELETE after key was claimed and authorized")
	})

	t.Run("managed_finished_login_sends_no_delete", func(t *testing.T) {
		f := newFakePairServer()
		f.mode = "managed"
		f.authFn = func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(api.AuthResponse{AccountId: "Aacc"})
			f.snaps <- api.AuthPairSnapshot{State: "completed", AccountId: "Aacc", PeerId: "12D3KooW"}
			f.snaps <- api.SubscribeClosedSessionEnded
		}
		f.snaps <- api.AuthPairSnapshot{State: "granted", AccountId: "Aacc"}
		addr := startFakePairHTTP(t, f)

		stdout, _, err := runCLICmd(t, addr, "", "", "auth", "pair", "--no-qr", "--yes")
		require.NoError(t, err)
		assert.Contains(t, stdout, "SEEDSEEDSEED")
		assert.True(t, f.hasCall("POST /v1/auth"))
		assert.False(t, f.hasCall("DELETE /v1/auth/pair/p1"), "completed managed login must not send DELETE")
	})

	t.Run("managed_authorize_outliving_grace_cancels_and_reports_unknown", func(t *testing.T) {
		prevGrace := pairClaimCancelGrace
		pairClaimCancelGrace = 120 * time.Millisecond
		t.Cleanup(func() { pairClaimCancelGrace = prevGrace })

		inAuth := make(chan struct{})
		release := make(chan struct{})
		f := newFakePairServer()
		f.mode = "managed"
		f.authFn = func(w http.ResponseWriter, r *http.Request) {
			close(inAuth)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		f.snaps <- api.AuthPairSnapshot{State: "granted", AccountId: "Aacc"}
		addr := startFakePairHTTP(t, f)
		t.Cleanup(func() { close(release) })

		parentCtx := context.Background()
		sigCtx, cancelSig := context.WithCancel(parentCtx)
		var outBuf, errBuf bytes.Buffer
		lr := newLineReader(strings.NewReader(""))
		defer lr.close()

		r := &authPairRunner{
			parentCtx: parentCtx,
			ctx:       sigCtx,
			opts:      authPairOpts{noQR: true, yes: true},
			stdout:    &outBuf,
			outErr:    &pairStderr{w: &errBuf},
			lr:        lr,
			cl:        client.New(addr, 5*time.Second),
			streamCl:  client.New(addr, 0).WithoutTimeout(),
		}
		done := make(chan error, 1)
		go func() { done <- r.run() }()
		select {
		case <-inAuth:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "POST /v1/auth was never reached")
		}
		start := time.Now()
		cancelSig()
		var err error
		select {
		case err = <-done:
		case <-time.After(2 * time.Second):
			require.FailNow(t, "post-claim grace was not bounded")
		}
		assert.Less(t, time.Since(start), time.Second)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "outcome is unknown")
		assert.Contains(t, err.Error(), "GET /v1/auth")
		assert.Contains(t, outBuf.String(), "SEEDSEEDSEED")
		assert.Contains(t, errBuf.String(), "outcome is unknown")
		assert.Contains(t, errBuf.String(), "GET /v1/auth")
		assert.False(t, f.hasCall("DELETE /v1/auth/pair/p1"))
	})
}

func TestPairCLI_PipeIsNotNullDevice(t *testing.T) {
	r, w, err := os.Pipe()
	require.NoError(t, err)
	defer r.Close()
	defer w.Close()
	assert.False(t, isNullDeviceWriter(w))
}

func TestPairCLI_PromptRetryCapStopsSpin(t *testing.T) {
	blanks := strings.Repeat("\n", maxPromptRetries+20)

	t.Run("code_prompt", func(t *testing.T) {
		f := newFakePairServer()
		f.snaps <- api.AuthPairSnapshot{State: "awaiting_code"}
		_, stderr, err := runCLICmd(t, startFakePairHTTP(t, f), "", blanks, "auth", "pair", "--no-qr")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "too many invalid verification code attempts")
		assert.Equal(t, maxPromptRetries, strings.Count(stderr, "Code must be 6 digits."))
		assert.True(t, f.hasCall("DELETE /v1/auth/pair/p1"))
	})

	t.Run("offer_prompt", func(t *testing.T) {
		f := newFakePairServer()
		f.snaps <- api.AuthPairSnapshot{State: "offered", Offer: &api.PairOffer{AccountId: "Aacc", NetworkId: "N"}}
		_, stderr, err := runCLICmd(t, startFakePairHTTP(t, f), "", blanks, "auth", "pair", "--no-qr")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "too many blank responses")
		assert.Equal(t, maxPromptRetries, strings.Count(stderr, "Accept this account? [y/N]: "))
		assert.True(t, f.hasCall("DELETE /v1/auth/pair/p1"))
	})

	t.Run("approval_prompt", func(t *testing.T) {
		f := newFakePairServer()
		f.snaps <- api.DevicePairSnapshot{State: "awaiting_approval", Peer: &api.PairPeerInfo{Name: "x"}}
		_, stderr, err := runCLICmd(t, startFakePairHTTP(t, f), "", blanks, "devices", "pair", "--display", "--no-qr")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "too many blank responses")
		assert.Equal(t, maxPromptRetries, strings.Count(stderr, "Approve this device? [y/N]: "))
		assert.True(t, f.hasCall("DELETE /v1/devices/pair/p1"))
	})
}

func TestPairCLI_QRInvertAndLightTerminalAutoDetect(t *testing.T) {
	renderQR := func(t *testing.T, cmdArgs, extraEnv []string, extraArgs ...string) (art, fullStderr string) {
		t.Helper()
		f := newFakePairServer()
		if cmdArgs[0] == "auth" {
			f.snaps <- api.AuthPairSnapshot{State: "completed", AccountId: "Aacc", PeerId: "12D3KooW"}
		} else {
			f.snaps <- api.DevicePairSnapshot{State: "completed", PeerId: "12D3KooW", KeySent: true}
		}
		f.snaps <- api.SubscribeClosedSessionEnded
		args := append(append([]string(nil), cmdArgs...), extraArgs...)
		c := startPairCLIChildEnv(t, startFakePairHTTP(t, f), extraEnv, args...)
		require.Equal(t, 0, c.waitExit(t), c.stderr.String())
		stderr := c.stderr.String()
		beforeTok, _, ok := strings.Cut(stderr, "Pairing token:")
		require.True(t, ok, "missing pairing token header in stderr: %q", stderr)
		return strings.TrimRight(beforeTok, "\n"), stderr
	}

	// Both auth pair and devices pair --display honor --invert-qr, --invert-qr=false, and COLORFGBG.
	for _, cmdArgs := range [][]string{{"auth", "pair"}, {"devices", "pair", "--display"}} {
		dark, darkStderr := renderQR(t, cmdArgs, []string{"COLORFGBG=15;0"})
		lightFlag, _ := renderQR(t, cmdArgs, []string{"COLORFGBG=15;0"}, "--invert-qr")
		lightEnv, _ := renderQR(t, cmdArgs, []string{"COLORFGBG=0;15"})
		overrideOff, _ := renderQR(t, cmdArgs, []string{"COLORFGBG=0;15"}, "--invert-qr=false")

		assert.NotEmpty(t, dark)
		assert.NotEqual(t, dark, lightFlag, "%v --invert-qr should invert QR polarity", cmdArgs)
		assert.Equal(t, lightFlag, lightEnv, "%v COLORFGBG=0;15 should auto-enable inverted QR", cmdArgs)
		assert.Equal(t, dark, overrideOff, "%v --invert-qr=false should override COLORFGBG=0;15", cmdArgs)

		// Full QR + wrapped token + waiting status must fit within 24 terminal rows (80 cols).
		rows := 0
		for _, line := range strings.Split(strings.TrimSuffix(darkStderr, "\n"), "\n") {
			if len(line) == 0 {
				rows++
				continue
			}
			rows += (len([]rune(line)) + 79) / 80
		}
		assert.LessOrEqual(t, rows, 24, "%v exceeded 24 rows on 80x24 terminal", cmdArgs)
	}
}
