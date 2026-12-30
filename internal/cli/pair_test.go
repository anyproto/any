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
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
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

func TestPairCLI_SignalCancelsSession(t *testing.T) {
	const joinDel, holdDel = "DELETE /v1/auth/pair/p1", "DELETE /v1/devices/pair/p1"
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run("joiner_waiting_"+sig.String(), func(t *testing.T) {
			f := newFakePairServer()
			c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr")
			c.waitStderr(t, "Waiting for the other device")
			require.NoError(t, c.cmd.Process.Signal(sig))
			assert.Equal(t, 1, c.waitExit(t))
			assert.True(t, f.hasCall(joinDel))
		})
		t.Run("holder_at_prompt_"+sig.String(), func(t *testing.T) {
			f := newFakePairServer()
			f.snaps <- api.DevicePairSnapshot{State: "awaiting_approval", Peer: &api.PairPeerInfo{Name: "x"}}
			c := startPairCLIChild(t, startFakePairHTTP(t, f), "devices", "pair")
			_, _ = io.WriteString(c.stdin, "TOK\n")
			c.waitStderr(t, "Approve this device?")
			require.NoError(t, c.cmd.Process.Signal(sig))
			assert.Equal(t, 1, c.waitExit(t))
			assert.True(t, f.hasCall(holdDel))
		})
		t.Run("holder_code_shown_"+sig.String(), func(t *testing.T) {
			f := newFakePairServer()
			f.snaps <- api.DevicePairSnapshot{State: "awaiting_approval", Peer: &api.PairPeerInfo{Name: "x"}}
			c := startPairCLIChild(t, startFakePairHTTP(t, f), "devices", "pair", "--yes")
			_, _ = io.WriteString(c.stdin, "TOK\n")
			c.waitStderr(t, "Verification code:")
			require.NoError(t, c.cmd.Process.Signal(sig))
			assert.Equal(t, 1, c.waitExit(t))
			assert.True(t, f.hasCall(holdDel))
		})
	}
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

	t.Run("empty_line_and_decline_at_yes_no_cancel", func(t *testing.T) {
		for _, ans := range []string{"\n", "n\n", "maybe\n"} {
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

	t.Run("slow_boot_ignores_default_http_timeout", func(t *testing.T) {
		f := newFakePairServer()
		f.mode = "managed"
		f.authFn = func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(1200 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(api.AuthResponse{AccountId: "Aacc"})
			f.snaps <- api.AuthPairSnapshot{State: "completed", AccountId: "Aacc", PeerId: "12D3KooW"}
			f.snaps <- api.SubscribeClosedSessionEnded
		}
		f.snaps <- api.AuthPairSnapshot{State: "granted", AccountId: "Aacc"}
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "--timeout", "500ms", "auth", "pair", "--no-qr", "--yes")
		require.Equal(t, 0, c.waitExit(t), c.stderr.String())
		assert.False(t, f.hasCall(joinDel))
		var out authPairCLIOutput
		require.NoError(t, json.Unmarshal([]byte(c.stdout.String()), &out))
		assert.Equal(t, "SEEDSEEDSEED", out.AccountKey)
	})

	t.Run("managed_prints_claimed_key_on_post_claim_failure_and_signal", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			authFn   func(inAuth chan struct{}, w http.ResponseWriter, r *http.Request)
			sendSig  bool
			wantExit int
		}{
			{
				name: "authorize_500",
				authFn: func(_ chan struct{}, w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					_ = json.NewEncoder(w).Encode(api.ErrorEnvelope{Error: api.APIError{Code: "internal", Message: "boot failed"}})
				},
				wantExit: 2,
			},
			{
				name: "authorize_connection_drop",
				authFn: func(_ chan struct{}, _ http.ResponseWriter, _ *http.Request) {
					panic(http.ErrAbortHandler)
				},
				wantExit: 3,
			},
			{
				name: "signal_during_authorize",
				authFn: func(inAuth chan struct{}, _ http.ResponseWriter, r *http.Request) {
					close(inAuth)
					<-r.Context().Done()
				},
				sendSig:  true,
				wantExit: 1,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				inAuth := make(chan struct{})
				f := newFakePairServer()
				f.mode = "managed"
				f.authFn = func(w http.ResponseWriter, r *http.Request) {
					tc.authFn(inAuth, w, r)
				}
				f.snaps <- api.AuthPairSnapshot{State: "granted", AccountId: "Aacc"}
				c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr", "--yes")
				if tc.sendSig {
					select {
					case <-inAuth:
					case <-time.After(5 * time.Second):
						require.FailNow(t, "POST /v1/auth was never reached")
					}
					require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
				}
				assert.Equal(t, tc.wantExit, c.waitExit(t), "stderr=%s", c.stderr.String())
				var out authPairCLIOutput
				require.NoError(t, json.Unmarshal([]byte(c.stdout.String()), &out), "stdout=%q", c.stdout.String())
				assert.Equal(t, "SEEDSEEDSEED", out.AccountKey)
				assert.Equal(t, "Aacc", out.AccountId)
				assert.NotContains(t, c.stderr.String(), "SEEDSEEDSEED")
				assert.Contains(t, strings.ToLower(c.stderr.String()), "account key")
			})
		}
	})

	t.Run("signal_during_in_flight_claim_preserves_key", func(t *testing.T) {
		inClaim := make(chan struct{})
		release := make(chan struct{})
		f := newFakePairServer()
		f.mode = "managed"
		f.claimFn = func(w http.ResponseWriter, _ *http.Request) {
			close(inClaim)
			<-release
			_ = json.NewEncoder(w).Encode(api.AuthPairClaimResponse{AccountId: "Aacc", AccountKey: "SEEDSEEDSEED"})
		}
		f.snaps <- api.AuthPairSnapshot{State: "granted", AccountId: "Aacc"}
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr", "--yes")
		select {
		case <-inClaim:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "POST /claim was never reached")
		}
		require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
		time.Sleep(40 * time.Millisecond)
		close(release)
		assert.Equal(t, 1, c.waitExit(t))
		assert.Contains(t, c.stdout.String(), "SEEDSEEDSEED")
		assert.NotContains(t, c.stderr.String(), "SEEDSEEDSEED")
		assert.True(t, f.hasCall(joinDel), "expected DELETE to free pairing slot when interrupted after claim")
	})
}

func TestPairCLI_HolderKeySentWarning(t *testing.T) {
	t.Run("warns_after_key_sent_on_every_non_completed_exit", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			event    any
			sendSig  bool
			wantExit int
		}{
			{name: "sigint", sendSig: true, wantExit: 1},
			{name: "stream_cut", event: "cut", wantExit: 2},
			{name: "server_shutdown", event: api.SubscribeClosedServerShutdown, wantExit: 2},
			{name: "deauthorized", event: api.SubscribeClosedDeauthorized, wantExit: 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakePairServer()
				f.snaps <- api.DevicePairSnapshot{State: "granted", KeySent: true}
				if tc.event != nil {
					f.snaps <- tc.event
				}
				c := startPairCLIChild(t, startFakePairHTTP(t, f), "devices", "pair", "--display", "--no-qr")
				c.waitStderr(t, "Account key sent")
				if tc.sendSig {
					require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
				}
				assert.Equal(t, tc.wantExit, c.waitExit(t), "stderr=%s", c.stderr.String())
				assert.Contains(t, c.stderr.String(), "WARNING: account key was already sent")
			})
		}
	})

	t.Run("does_not_warn_when_key_not_sent", func(t *testing.T) {
		f := newFakePairServer()
		f.holderGetSnap = &api.DevicePairSnapshot{PairingId: "p1", State: "failed", KeySent: false}
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "devices", "pair", "--display", "--no-qr")
		c.waitStderr(t, "Waiting for the joining device")
		require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
		assert.Equal(t, 1, c.waitExit(t))
		assert.NotContains(t, c.stderr.String(), "WARNING: account key was already sent")
	})

	t.Run("warns_via_post_cancel_get_when_grant_raced_sigint", func(t *testing.T) {
		f := newFakePairServer()
		f.holderGetSnap = &api.DevicePairSnapshot{PairingId: "p1", State: "failed", KeySent: true}
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "devices", "pair", "--display", "--no-qr")
		c.waitStderr(t, "Waiting for the joining device")
		require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
		assert.Equal(t, 1, c.waitExit(t))
		assert.Contains(t, c.stderr.String(), "WARNING: account key was already sent")
	})
}

func TestPairCLI_StartPostSignalGraceCancelsSession(t *testing.T) {
	inStart := make(chan struct{})
	release := make(chan struct{})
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
	c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr")
	select {
	case <-inStart:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "POST /v1/auth/pair was never reached")
	}
	require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
	time.Sleep(30 * time.Millisecond)
	close(release)
	assert.Equal(t, 1, c.waitExit(t), "stderr=%s", c.stderr.String())
	assert.True(t, f.hasCall("DELETE /v1/auth/pair/p1"), "expected session cancel after in-flight start completed")
}

func TestPairCLI_FailedCancelWarnsOnStderr(t *testing.T) {
	f := newFakePairServer()
	f.deleteErr = http.StatusInternalServerError
	c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr")
	c.waitStderr(t, "Waiting for the other device")
	require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
	assert.Equal(t, 1, c.waitExit(t))
	assert.Contains(t, c.stderr.String(), "WARNING: failed to cancel pairing session")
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
