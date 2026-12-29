package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

	// QR art, token, and %q-escaped offer name appear on stderr, never raw ESC.
	assert.Contains(t, stderr, "█")
	assert.Contains(t, stderr, token)
	assert.Contains(t, stderr, `\x1b[31m`)
	assert.NotContains(t, stderr, "\x1b[31m")

	// Final AuthPairSnapshot JSON on stdout without payload.
	var final api.AuthPairSnapshot
	require.NoError(t, json.Unmarshal([]byte(stdout), &final))
	assert.Equal(t, "completed", final.State)
	assert.Equal(t, accountID, final.AccountId)
	assert.Equal(t, "12D3KooWNew", final.PeerId)
	assert.Empty(t, final.Payload)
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
		assert.Contains(t, stderr, `\x1b[32m`)
		assert.NotContains(t, stderr, "\x1b[32m")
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
