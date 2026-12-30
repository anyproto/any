package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tmc/go-iroh/dnsserver"
	"github.com/tmc/go-iroh/relayserver"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
	"github.com/anyproto/any/internal/config"
)

type pairEnv struct {
	bin          string
	nodeconfPath string
	relayURL     string
	pkarrURL     string
}

func (e *pairEnv) configYAML(mode string) string {
	return fmt.Sprintf(`mode: %s
network:
  nodeconfPath: %q
p2p:
  enabled: false
  localDiscovery: false
  global:
    enabled: true
    relayUrls:
      - %q
    pkarrRelayUrls:
      - %q
    insecureRelay: true
    insecurePkarr: true
index:
  enabled: false
webUI:
  enabled: false
`, mode, e.nodeconfPath, e.relayURL, e.pkarrURL)
}

func (e *pairEnv) startStandalone(t *testing.T, name string) *peer {
	t.Helper()
	dataDir := t.TempDir()
	captureDir := t.TempDir()
	cfgPath := filepath.Join(dataDir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(e.configYAML(config.ModeStandalone)), 0o600))

	stdoutPath := filepath.Join(captureDir, "stdout.log")
	stderrPath := filepath.Join(captureDir, "stderr.log")
	stdoutFile, err := os.Create(stdoutPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = stdoutFile.Close() })
	stderrFile, err := os.Create(stderrPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = stderrFile.Close() })

	cmd := exec.Command(e.bin, "run", "--config", cfgPath, "--data-dir", dataDir, "--addr", "127.0.0.1:0")
	cmd.Env = append(os.Environ(), "ANY_DATA_DIR="+dataDir)
	cmd.Stdout = stdoutFile
	cmd.Stderr = stderrFile
	require.NoError(t, cmd.Start())

	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	t.Cleanup(func() {
		select {
		case <-done:
		default:
			stopPairServerProcess(cmd)
			select {
			case <-done:
			case <-time.After(15 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		}
		if t.Failed() || os.Getenv("ANY_E2E_DUMP") != "" {
			t.Logf("standalone peer %s output:\n%s", name, dumpCaptures(stdoutPath, stderrPath))
		}
	})

	addr := readListeningAddr(t, stdoutPath, stderrPath, done)
	waitForReady(t, addr, 30*time.Second)
	t.Logf("peer %s: addr=%s data=%s (standalone)", name, addr, dataDir)
	return &peer{name: name, addr: addr, dataDir: dataDir, base: "http://" + addr}
}

func (e *pairEnv) startManaged(t *testing.T, name string) (p *peer, controlTok string) {
	t.Helper()
	dataDir := t.TempDir()
	captureDir := t.TempDir()
	cfgPath := filepath.Join(dataDir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(e.configYAML(config.ModeManaged)), 0o600))

	stdoutPath := filepath.Join(captureDir, "stdout.log")
	stderrPath := filepath.Join(captureDir, "stderr.log")
	stdoutFile, err := os.Create(stdoutPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = stdoutFile.Close() })
	stderrFile, err := os.Create(stderrPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = stderrFile.Close() })

	cmd := exec.Command(e.bin, "run", "--mode", "managed", "--config", cfgPath, "--data-dir", dataDir, "--addr", "127.0.0.1:0")
	cmd.Env = append(os.Environ(), "ANY_DATA_DIR="+dataDir)
	cmd.Stdout = stdoutFile
	cmd.Stderr = stderrFile
	require.NoError(t, cmd.Start())

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	addr, tok := readHandshake(t, stdoutPath, stderrPath, exited)
	waitForReady(t, addr, 30*time.Second)
	t.Logf("peer %s: addr=%s data=%s (managed)", name, addr, dataDir)

	t.Cleanup(func() {
		_, _ = controlPost(t, addr, "/v1/shutdown", "", tok)
		select {
		case <-exited:
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
		if t.Failed() || os.Getenv("ANY_E2E_DUMP") != "" {
			t.Logf("managed peer %s output:\n%s", name, dumpCaptures(stdoutPath, stderrPath))
		}
	})

	return &peer{name: name, addr: addr, dataDir: dataDir, base: "http://" + addr}, tok
}

func readListeningAddr(t *testing.T, stdoutPath, stderrPath string, done <-chan struct{}) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ := os.ReadFile(stdoutPath)
		for line := range strings.SplitSeq(string(raw), "\n") {
			if rest, ok := strings.CutPrefix(line, "LISTENING "); ok {
				if addr := strings.TrimSpace(rest); addr != "" && !strings.HasSuffix(addr, ":0") {
					return addr
				}
			}
		}
		select {
		case <-done:
			t.Fatalf("server exited before announcing:\n%s", dumpCaptures(stdoutPath, stderrPath))
		case <-time.After(50 * time.Millisecond):
		}
	}
	t.Fatalf("no LISTENING line on stdout within 30s\n%s", dumpCaptures(stdoutPath, stderrPath))
	return ""
}

type pairExchangeOpts struct {
	holderClient    *client.Client
	joinerClient    *client.Client
	holderStreamCl  *client.Client
	joinerStreamCl  *client.Client
	deviceName      string
	wantAccountID   string
	joinerDisplays  bool
	managedJoiner   bool
	managedReplace  bool
	wantAlreadyAuth bool
}

type pairExchangeResult struct {
	holderSnap api.DevicePairSnapshot
	joinerSnap api.AuthPairSnapshot
	authResp   *api.AuthResponse
}

func runPairExchange(t *testing.T, opts pairExchangeOpts) pairExchangeResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	var (
		jStart *api.PairStartResponse
		hStart *api.PairStartResponse
		err    error
	)
	if opts.joinerDisplays {
		jStart, err = opts.joinerClient.AuthPairStart(ctx, api.AuthPairStartRequest{
			Mode:       "display",
			DeviceName: opts.deviceName,
		})
		require.NoError(t, err)
		require.NotEmpty(t, jStart.Payload)

		hStart, err = opts.holderClient.DevicePairStart(ctx, api.DevicePairStartRequest{
			Mode:    "scan",
			Payload: jStart.Payload,
		})
		require.NoError(t, err)
	} else {
		hStart, err = opts.holderClient.DevicePairStart(ctx, api.DevicePairStartRequest{
			Mode: "display",
		})
		require.NoError(t, err)
		require.NotEmpty(t, hStart.Payload)

		jStart, err = opts.joinerClient.AuthPairStart(ctx, api.AuthPairStartRequest{
			Mode:       "scan",
			Payload:    hStart.Payload,
			DeviceName: opts.deviceName,
		})
		require.NoError(t, err)
	}

	codeCh := make(chan string, 1)
	var (
		wg         sync.WaitGroup
		holderDone api.DevicePairSnapshot
		joinerDone api.AuthPairSnapshot
		authResp   *api.AuthResponse
		holderErr  error
		joinerErr  error
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		var approved bool
		streamErr := opts.holderStreamCl.StreamDevicePairSubscribe(ctx, hStart.PairingId, func(f client.SSEFrame) error {
			if f.Event != "snapshot" {
				return nil
			}
			var snap api.DevicePairSnapshot
			if err := json.Unmarshal(f.Data, &snap); err != nil {
				return err
			}
			holderDone = snap
			switch snap.State {
			case "awaiting_approval":
				if approved {
					return nil
				}
				approved = true
				if opts.deviceName != "" && (snap.Peer == nil || snap.Peer.Name != opts.deviceName) {
					return fmt.Errorf("holder saw peer=%+v, want name %q", snap.Peer, opts.deviceName)
				}
				confirmResp, err := opts.holderClient.DevicePairConfirm(ctx, hStart.PairingId)
				if err != nil {
					return err
				}
				codeCh <- confirmResp.Code
			case "completed":
				return nil
			case "failed":
				return fmt.Errorf("holder pairing failed: %+v", snap.Error)
			}
			return nil
		})
		if holderDone.State != "completed" && streamErr != nil {
			holderErr = streamErr
		}
	}()

	go func() {
		defer wg.Done()
		var (
			codeSent       bool
			offerConfirmed bool
			claimed        bool
		)
		streamErr := opts.joinerStreamCl.StreamAuthPairSubscribe(ctx, jStart.PairingId, func(f client.SSEFrame) error {
			if f.Event != "snapshot" {
				return nil
			}
			var snap api.AuthPairSnapshot
			if err := json.Unmarshal(f.Data, &snap); err != nil {
				return err
			}
			joinerDone = snap
			switch snap.State {
			case "awaiting_code":
				if codeSent {
					return nil
				}
				codeSent = true
				select {
				case code := <-codeCh:
					return opts.joinerClient.AuthPairSubmitCode(ctx, jStart.PairingId, code)
				case <-ctx.Done():
					return ctx.Err()
				}
			case "offered":
				if offerConfirmed {
					return nil
				}
				offerConfirmed = true
				if opts.wantAccountID != "" && (snap.Offer == nil || snap.Offer.AccountId != opts.wantAccountID) {
					return fmt.Errorf("joiner saw offer=%+v, want accountId %q", snap.Offer, opts.wantAccountID)
				}
				return opts.joinerClient.AuthPairConfirm(ctx, jStart.PairingId)
			case "granted":
				if !opts.managedJoiner || claimed {
					return nil
				}
				claimed = true
				claimResp, err := opts.joinerClient.AuthPairClaim(ctx, jStart.PairingId)
				if err != nil {
					return err
				}
				if claimResp.AccountId != opts.wantAccountID || claimResp.AccountKey == "" {
					return fmt.Errorf("unexpected claim response: %+v", claimResp)
				}
				resp, err := opts.joinerClient.Authorize(ctx, api.AuthRequest{
					AccountKey: claimResp.AccountKey,
					Replace:    opts.managedReplace,
				})
				if err != nil {
					return err
				}
				authResp = resp
				return nil
			case "completed":
				return nil
			case "failed":
				return fmt.Errorf("joiner pairing failed: %+v", snap.Error)
			}
			return nil
		})
		if joinerDone.State != "completed" && streamErr != nil {
			joinerErr = streamErr
		}
	}()

	wg.Wait()
	require.NoError(t, holderErr)
	require.NoError(t, joinerErr)
	require.Equal(t, "completed", holderDone.State)
	require.Equal(t, "completed", joinerDone.State)
	require.NotEmpty(t, holderDone.PeerId)
	assert.Equal(t, holderDone.PeerId, joinerDone.PeerId)
	assert.Equal(t, opts.wantAccountID, joinerDone.AccountId)
	assert.True(t, holderDone.KeySent)
	if opts.managedJoiner {
		require.NotNil(t, authResp)
		assert.Equal(t, opts.wantAccountID, authResp.AccountId)
		assert.Equal(t, opts.wantAlreadyAuth, authResp.AlreadyAuthorized)
	}
	return pairExchangeResult{
		holderSnap: holderDone,
		joinerSnap: joinerDone,
		authResp:   authResp,
	}
}

func waitForSpace(t *testing.T, base, spaceID string, d time.Duration) {
	t.Helper()
	require.True(t, pollUntil(d, func() bool {
		var list api.SpaceListResponse
		mustJSON(t, http.MethodGet, base+"/v1/spaces", "", http.StatusOK, &list)
		for _, sp := range list.Spaces {
			if sp.Id == spaceID {
				return true
			}
		}
		return false
	}), "space %s never synced to %s", spaceID, base)
}

func waitForDeviceName(t *testing.T, base, peerID, wantName string, d time.Duration) {
	t.Helper()
	require.True(t, pollUntil(d, func() bool {
		dev, ok := rowOn(t, base, peerID)
		return ok && dev.Name == wantName
	}), "device %s with name %q never converged on %s (got=%+v)", peerID, wantName, base, devicesOn(t, base).Devices)
}

type cliSyncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *cliSyncBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *cliSyncBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type pairCLIProc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout cliSyncBuf
	stderr cliSyncBuf
	done   chan int
}

func (e *pairEnv) runCLI(t *testing.T, p *peer, controlTok string, args ...string) *pairCLIProc {
	t.Helper()
	c := &pairCLIProc{done: make(chan int, 1)}
	c.cmd = exec.Command(e.bin, append([]string{"--addr", p.addr}, args...)...)
	c.cmd.Env = append(os.Environ(), "ANY_DATA_DIR="+p.dataDir, "ANY_CONTROL_TOKEN="+controlTok)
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

func (c *pairCLIProc) waitStderrMatch(t *testing.T, pattern string) string {
	t.Helper()
	rx := regexp.MustCompile(pattern)
	var match []string
	require.Eventually(t, func() bool {
		match = rx.FindStringSubmatch(c.stderr.String())
		return match != nil
	}, 30*time.Second, 20*time.Millisecond, "missing %s", pattern)
	return match[len(match)-1]
}

func (c *pairCLIProc) waitExit(t *testing.T) int {
	t.Helper()
	select {
	case code := <-c.done:
		return code
	case <-time.After(60 * time.Second):
		require.FailNowf(t, "CLI still running", "stderr=%s", c.stderr.String())
		return 0
	}
}

func buildPairBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "any")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	args := []string{"build"}
	if raceEnabled {
		args = append(args, "-race")
	}
	args = append(args, "-o", out, "github.com/anyproto/any/cmd/any")
	cmd := exec.Command("go", args...)
	b, err := cmd.CombinedOutput()
	require.NoError(t, err, "go build failed:\n%s", b)
	return out
}

// TestE2E_Pair exercises relay-only device pairing end to end against real
// compiled `any` binaries, an unreachable any-sync nodeconf, and in-process
// iroh relay and pkarr servers. Every subtest is self-contained.
func TestE2E_Pair(t *testing.T) {
	if testing.Short() {
		t.Skip("pairing e2e boots multiple real servers; rerun without -short")
	}

	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()
	pkarrSrv := httptest.NewServer(dnsserver.New())
	defer pkarrSrv.Close()

	env := &pairEnv{
		bin:          buildPairBinary(t),
		nodeconfPath: writeDeadNodeconf(t),
		relayURL:     relaySrv.URL,
		pkarrURL:     pkarrSrv.URL,
	}

	// Device A: shared read-only standalone holder with a fresh account and one space.
	devA := env.startStandalone(t, "devA")
	var created api.AuthResponse
	mustJSON(t, http.MethodPost, devA.base+"/v1/auth", `{}`, http.StatusOK, &created)
	require.NotEmpty(t, created.AccountId)
	require.NotEmpty(t, created.Mnemonic)

	var space api.SpaceInfo
	mustJSON(t, http.MethodPost, devA.base+"/v1/spaces", `{"name":"paired-space"}`, http.StatusCreated, &space)
	require.NotEmpty(t, space.Id)

	selfA := devicesOn(t, devA.base).Self
	require.NotEmpty(t, selfA)

	clA := client.New(devA.addr, 30*time.Second)
	streamA := client.New(devA.addr, 0).WithoutTimeout()

	// 1. Standalone Joiner displays / Holder scans + phrase upgrade on running seed-only server.
	t.Run("standalone_joiner_displays_and_phrase_upgrade", func(t *testing.T) {
		devB := env.startStandalone(t, "devB")
		res := runPairExchange(t, pairExchangeOpts{
			holderClient:   clA,
			holderStreamCl: streamA,
			joinerClient:   client.New(devB.addr, 30*time.Second),
			joinerStreamCl: client.New(devB.addr, 0).WithoutTimeout(),
			deviceName:     "SSH Box",
			wantAccountID:  created.AccountId,
			joinerDisplays: true,
		})

		stB := waitForAuthorized(t, devB.base, 2*time.Minute)
		assert.Equal(t, created.AccountId, stB.AccountId)
		assert.True(t, stB.Capabilities.Pair)

		selfB := devicesOn(t, devB.base).Self
		require.NotEmpty(t, selfB)
		assert.Equal(t, res.joinerSnap.PeerId, selfB)
		assert.NotEqual(t, selfA, selfB)

		// Verify seed-only wallet.key contents on disk (accountSeed present, no mnemonic).
		walletPath := config.WalletPath(config.Config{}, config.AccountDir(devB.dataDir, created.AccountId))
		rawWallet, err := os.ReadFile(walletPath)
		require.NoError(t, err)
		assert.Contains(t, string(rawWallet), `"accountSeed"`)
		assert.NotContains(t, string(rawWallet), `"mnemonic"`)

		waitForSpace(t, devB.base, space.Id, 2*time.Minute)
		waitForDeviceName(t, devB.base, selfB, "SSH Box", 2*time.Minute)
		waitForDeviceName(t, devA.base, selfB, "SSH Box", 2*time.Minute)

		// Phrase upgrade works in place on the running standalone seed-only server.
		var upResp api.AuthResponse
		mustJSON(t, http.MethodPost, devB.base+"/v1/auth", `{"mnemonic":"`+created.Mnemonic+`"}`, http.StatusOK, &upResp)
		assert.True(t, upResp.AlreadyAuthorized)
		rawUpgraded, err := os.ReadFile(walletPath)
		require.NoError(t, err)
		assert.Contains(t, string(rawUpgraded), `"mnemonic"`)
		assert.Equal(t, selfB, devicesOn(t, devB.base).Self)
	})

	// 2. Holder displays / Managed Joiner scans + idempotent re-pair on already-authorized managed server.
	t.Run("holder_displays_managed_joiner_and_repair", func(t *testing.T) {
		devM, tokM := env.startManaged(t, "devM")
		clM := client.New(devM.addr, 30*time.Second).WithControlToken(tokM)
		streamM := client.New(devM.addr, 0).WithoutTimeout().WithControlToken(tokM)

		res := runPairExchange(t, pairExchangeOpts{
			holderClient:   clA,
			holderStreamCl: streamA,
			joinerClient:   clM,
			joinerStreamCl: streamM,
			deviceName:     "Managed App",
			wantAccountID:  created.AccountId,
			joinerDisplays: false,
			managedJoiner:  true,
		})

		stM := waitForAuthorized(t, devM.base, 2*time.Minute)
		assert.Equal(t, created.AccountId, stM.AccountId)

		acctDirM := config.AccountDir(devM.dataDir, created.AccountId)
		_, err := os.Stat(config.WalletPath(config.Config{}, acctDirM))
		assert.True(t, os.IsNotExist(err), "managed joiner must not write wallet.key")

		selfM := devicesOn(t, devM.base).Self
		require.NotEmpty(t, selfM)
		assert.Equal(t, res.joinerSnap.PeerId, selfM)
		assert.NotEqual(t, selfA, selfM)

		waitForSpace(t, devM.base, space.Id, 2*time.Minute)
		waitForDeviceName(t, devM.base, selfM, "Managed App", 2*time.Minute)

		// Re-pairing the same account completes via alreadyAuthorized boot notification.
		res2 := runPairExchange(t, pairExchangeOpts{
			holderClient:    clA,
			holderStreamCl:  streamA,
			joinerClient:    clM,
			joinerStreamCl:  streamM,
			deviceName:      "Managed Re-Pair",
			wantAccountID:   created.AccountId,
			joinerDisplays:  false,
			managedJoiner:   true,
			wantAlreadyAuth: true,
		})
		assert.Equal(t, selfM, res2.joinerSnap.PeerId)
		assert.Equal(t, selfM, res2.holderSnap.PeerId)
	})

	// 3. Chained pairing from a seed-only holder (Device A -> Device B -> Device C).
	t.Run("chained_pairing_from_seed_only_holder", func(t *testing.T) {
		devB := env.startStandalone(t, "devB-chain")
		runPairExchange(t, pairExchangeOpts{
			holderClient:   clA,
			holderStreamCl: streamA,
			joinerClient:   client.New(devB.addr, 30*time.Second),
			joinerStreamCl: client.New(devB.addr, 0).WithoutTimeout(),
			deviceName:     "Chain Middle",
			wantAccountID:  created.AccountId,
			joinerDisplays: true,
		})
		waitForAuthorized(t, devB.base, 2*time.Minute)
		selfB := devicesOn(t, devB.base).Self

		devC := env.startStandalone(t, "devC-chain")
		res := runPairExchange(t, pairExchangeOpts{
			holderClient:   client.New(devB.addr, 30*time.Second),
			holderStreamCl: client.New(devB.addr, 0).WithoutTimeout(),
			joinerClient:   client.New(devC.addr, 30*time.Second),
			joinerStreamCl: client.New(devC.addr, 0).WithoutTimeout(),
			deviceName:     "Chained Box",
			wantAccountID:  created.AccountId,
			joinerDisplays: true,
		})

		stC := waitForAuthorized(t, devC.base, 2*time.Minute)
		assert.Equal(t, created.AccountId, stC.AccountId)

		selfC := devicesOn(t, devC.base).Self
		require.NotEmpty(t, selfC)
		assert.Equal(t, res.joinerSnap.PeerId, selfC)
		assert.NotEqual(t, selfA, selfC)
		assert.NotEqual(t, selfB, selfC)

		waitForSpace(t, devC.base, space.Id, 2*time.Minute)
		waitForDeviceName(t, devC.base, selfC, "Chained Box", 2*time.Minute)
	})

	// 4. End-to-end CLI flow (`any auth pair` + `any devices pair`) against real servers,
	//    including typed-ahead blank lines after token and verification code.
	t.Run("cli_both_sides", func(t *testing.T) {
		devB := env.startStandalone(t, "devB-cli")
		jCLI := env.runCLI(t, devB, "", "auth", "pair", "--device-name", "CLI Box")
		tok := jCLI.waitStderrMatch(t, `Pairing token: (\S+)`)

		hCLI := env.runCLI(t, devA, "", "devices", "pair")
		_, _ = io.WriteString(hCLI.stdin, " "+strings.ToLower(tok)+" \r\n\ny\n")
		code := hCLI.waitStderrMatch(t, `Verification code: (\d{6})`)
		_, _ = io.WriteString(jCLI.stdin, code+"\n\ny\n")

		require.Equal(t, 0, jCLI.waitExit(t), jCLI.stderr.String())
		require.Equal(t, 0, hCLI.waitExit(t), hCLI.stderr.String())
		assert.GreaterOrEqual(t, strings.Count(hCLI.stderr.String(), "Approve this device? [y/N]: "), 2)
		assert.GreaterOrEqual(t, strings.Count(jCLI.stderr.String(), "Accept this account? [y/N]: "), 2)

		var jOut api.AuthPairSnapshot
		require.NoError(t, json.Unmarshal([]byte(jCLI.stdout.String()), &jOut))
		assert.Equal(t, "completed", jOut.State)
		assert.Equal(t, created.AccountId, jOut.AccountId)
		assert.Empty(t, jOut.Payload)

		var hOut api.DevicePairSnapshot
		require.NoError(t, json.Unmarshal([]byte(hCLI.stdout.String()), &hOut))
		assert.Equal(t, "completed", hOut.State)
		assert.True(t, hOut.KeySent)
		assert.Empty(t, hOut.Code)
		assert.Empty(t, hOut.Payload)
	})

	runPairUnixE2ESubtests(t, env, devA, clA, created.AccountId)

	// 5. Managed CLI post-claim POST /v1/auth failure still prints accountKey on stdout,
	//    and holder warns that the account key was already sent.
	t.Run("managed_cli_post_claim_failure_prints_account_key", func(t *testing.T) {
		devM, tokM := env.startManaged(t, "devM-custody")
		target, err := url.Parse(devM.base)
		require.NoError(t, err)
		rp := httputil.NewSingleHostReverseProxy(target)
		rp.FlushInterval = -1
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/v1/auth" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"error":{"code":"internal","message":"injected boot failure"}}`)
				return
			}
			rp.ServeHTTP(w, r)
		}))
		t.Cleanup(proxy.Close)

		proxyPeer := &peer{name: "devM-proxy", addr: proxy.Listener.Addr().String(), dataDir: devM.dataDir, base: proxy.URL}
		jCLI := env.runCLI(t, proxyPeer, tokM, "auth", "pair", "--no-qr")
		tok := jCLI.waitStderrMatch(t, `Pairing token: (\S+)`)

		hCLI := env.runCLI(t, devA, "", "devices", "pair", "--yes")
		_, _ = io.WriteString(hCLI.stdin, tok+"\n")
		code := hCLI.waitStderrMatch(t, `Verification code: (\d{6})`)
		_, _ = io.WriteString(jCLI.stdin, code+"\ny\n")

		assert.Equal(t, 2, jCLI.waitExit(t), jCLI.stderr.String())
		assert.Equal(t, 1, hCLI.waitExit(t), hCLI.stderr.String())

		var jOut struct {
			AccountId  string `json:"accountId"`
			AccountKey string `json:"accountKey"`
		}
		require.NoError(t, json.Unmarshal([]byte(jCLI.stdout.String()), &jOut), "stdout=%q", jCLI.stdout.String())
		assert.Equal(t, created.AccountId, jOut.AccountId)
		assert.NotEmpty(t, jOut.AccountKey)
		assert.Contains(t, hCLI.stderr.String(), "WARNING: account key was already sent")
	})

	// 6. SIGHUP cancels an active holder CLI session cleanly so the next holder session starts without 409 pair.busy.
	t.Run("holder_sighup_cancels_cleanly", func(t *testing.T) {
		hCLI := env.runCLIDefaultHangup(t, devA, "", "devices", "pair", "--display", "--no-qr")
		_ = hCLI.waitStderrMatch(t, `Pairing token: (\S+)`)
		require.NoError(t, hCLI.cmd.Process.Signal(pairHangupSignal))
		assert.Equal(t, 1, hCLI.waitExit(t), hCLI.stderr.String())

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		next, err := clA.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
		require.NoError(t, err)
		require.NoError(t, clA.DevicePairCancel(ctx, next.PairingId))
	})

	// 7. Managed CLI `any auth pair` succeeds end-to-end, printing and announcing accountKey.
	t.Run("managed_cli_both_sides", func(t *testing.T) {
		devM, tokM := env.startManaged(t, "devM-cli-ok")
		jCLI := env.runCLI(t, devM, tokM, "auth", "pair", "--device-name", "Managed CLI", "--no-qr")
		tok := jCLI.waitStderrMatch(t, `Pairing token: (\S+)`)

		hCLI := env.runCLI(t, devA, "", "devices", "pair", "--yes")
		_, _ = io.WriteString(hCLI.stdin, tok+"\n")
		code := hCLI.waitStderrMatch(t, `Verification code: (\d{6})`)
		_, _ = io.WriteString(jCLI.stdin, code+"\ny\n")

		require.Equal(t, 0, jCLI.waitExit(t), jCLI.stderr.String())
		require.Equal(t, 0, hCLI.waitExit(t), hCLI.stderr.String())

		var jOut struct {
			State      string `json:"state"`
			AccountId  string `json:"accountId"`
			AccountKey string `json:"accountKey"`
		}
		require.NoError(t, json.Unmarshal([]byte(jCLI.stdout.String()), &jOut), "stdout=%q", jCLI.stdout.String())
		assert.Equal(t, "completed", jOut.State)
		assert.Equal(t, created.AccountId, jOut.AccountId)
		assert.NotEmpty(t, jOut.AccountKey)
		assert.NotContains(t, jCLI.stderr.String(), jOut.AccountKey)
		assert.Contains(t, strings.ToLower(jCLI.stderr.String()), "account key")
		stM := waitForAuthorized(t, devM.base, 2*time.Minute)
		assert.Equal(t, created.AccountId, stM.AccountId)
	})

	// 8. SIGINT after 6-digit verification code is shown cancels the session cleanly.
	t.Run("signal_after_code_shown_cancels_session", func(t *testing.T) {
		devB := env.startStandalone(t, "devB-sig-code")
		clB := client.New(devB.addr, 30*time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		jStart, err := clB.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "display"})
		require.NoError(t, err)
		hCLI := env.runCLI(t, devA, "", "devices", "pair", "--yes", "--no-qr")
		_, _ = io.WriteString(hCLI.stdin, jStart.Payload+"\n")
		_ = hCLI.waitStderrMatch(t, `Verification code: (\d{6})`)

		require.NoError(t, hCLI.cmd.Process.Signal(os.Interrupt))
		assert.Equal(t, 1, hCLI.waitExit(t), hCLI.stderr.String())
		assert.NotContains(t, hCLI.stderr.String(), "WARNING: account key was already sent")

		require.Eventually(t, func() bool {
			s, err := clB.AuthPairGet(ctx, jStart.PairingId)
			return err == nil && s.State == "failed"
		}, 10*time.Second, 25*time.Millisecond)
	})

	// 9. Server shutdown mid-session closes an active pairing CLI stream cleanly with exit code 2.
	t.Run("server_shutdown_mid_session", func(t *testing.T) {
		devS, tokS := env.startManaged(t, "devS-shutdown")
		jCLI := env.runCLI(t, devS, tokS, "auth", "pair", "--no-qr")
		_ = jCLI.waitStderrMatch(t, `Pairing token: (\S+)`)

		req, err := http.NewRequest(http.MethodPost, devS.base+"/v1/shutdown", nil)
		require.NoError(t, err)
		req.Header.Set(api.ControlTokenHeader, tokS)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusNoContent, resp.StatusCode)
		assert.Equal(t, 2, jCLI.waitExit(t), jCLI.stderr.String())
		assert.Contains(t, jCLI.stderr.String(), "server_shutdown")
	})

	// 10. DELETE arriving while standalone boot publishes must agree with auth state and wallet on disk.
	t.Run("delete_during_publish_agrees_with_auth_state", func(t *testing.T) {
		devB := env.startStandalone(t, "devB-del-pub")
		acctDir := config.AccountDir(devB.dataDir, created.AccountId)
		require.NoError(t, os.MkdirAll(acctDir, 0o700))
		openFIFO, ok := makePairAddrFIFO(t, filepath.Join(acctDir, "server.addr"))
		if !ok {
			t.Skip("FIFO not supported on this OS")
		}

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		clB := client.New(devB.addr, 30*time.Second)

		js, err := clB.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "display"})
		require.NoError(t, err)
		hs, err := clA.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "scan", Payload: js.Payload})
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			s, err := clA.DevicePairGet(ctx, hs.PairingId)
			return err == nil && s.State == "awaiting_approval"
		}, 10*time.Second, 20*time.Millisecond)
		conf, err := clA.DevicePairConfirm(ctx, hs.PairingId)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			s, err := clB.AuthPairGet(ctx, js.PairingId)
			return err == nil && s.State == "awaiting_code"
		}, 10*time.Second, 20*time.Millisecond)
		require.NoError(t, clB.AuthPairSubmitCode(ctx, js.PairingId, conf.Code))
		require.Eventually(t, func() bool {
			s, err := clB.AuthPairGet(ctx, js.PairingId)
			return err == nil && s.State == "offered"
		}, 10*time.Second, 20*time.Millisecond)
		require.NoError(t, clB.AuthPairConfirm(ctx, js.PairingId))
		require.Eventually(t, func() bool {
			s, err := clB.AuthPairGet(ctx, js.PairingId)
			return err == nil && s.State == "granted"
		}, 10*time.Second, 20*time.Millisecond)

		// Wait until publishEngine blocks on server.addr FIFO (after prePublish committed).
		require.Eventually(t, func() bool {
			_, err := os.Stat(config.WalletPath(config.Config{}, acctDir))
			return err == nil
		}, 10*time.Second, 20*time.Millisecond)
		time.Sleep(500 * time.Millisecond)

		require.NoError(t, clB.AuthPairCancel(ctx, js.PairingId))
		openFIFO()

		require.Eventually(t, func() bool {
			s, err := clB.AuthPairGet(ctx, js.PairingId)
			return err == nil && (s.State == "completed" || s.State == "failed")
		}, 10*time.Second, 20*time.Millisecond)
		snap, err := clB.AuthPairGet(ctx, js.PairingId)
		require.NoError(t, err)
		st, err := clB.AuthStatus(ctx)
		require.NoError(t, err)
		loggedIn := st.Authorized || st.Login != nil
		_, statErr := os.Stat(config.WalletPath(config.Config{}, acctDir))
		assert.Equal(t, snap.State == "completed", loggedIn, "snapshot=%+v auth=%+v", snap, st)
		assert.Equal(t, snap.State == "completed", statErr == nil, "snapshot=%+v walletErr=%v", snap, statErr)
	})

	// 7. Network-pin mismatch fails joiner with pair.network_mismatch, and 3 wrong codes trigger 429 pair.cooldown.
	t.Run("network_mismatch_and_wrong_code_cooldown", func(t *testing.T) {
		devPin := env.startStandalone(t, "devPin")
		pinDir := config.AccountDir(devPin.dataDir, created.AccountId)
		require.NoError(t, os.MkdirAll(pinDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(pinDir, "network.json"), []byte(`{"version":1,"networkId":"N_OTHER_NETWORK_PIN"}`), 0o600))

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		clPin := client.New(devPin.addr, 30*time.Second)

		hStart, err := clA.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
		require.NoError(t, err)
		jStart, err := clPin.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "scan", Payload: hStart.Payload})
		require.NoError(t, err)

		require.Eventually(t, func() bool {
			snap, err := clA.DevicePairGet(ctx, hStart.PairingId)
			return err == nil && snap.State == "awaiting_approval"
		}, 10*time.Second, 25*time.Millisecond)
		confirmResp, err := clA.DevicePairConfirm(ctx, hStart.PairingId)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			snap, err := clPin.AuthPairGet(ctx, jStart.PairingId)
			return err == nil && snap.State == "awaiting_code"
		}, 10*time.Second, 25*time.Millisecond)
		require.NoError(t, clPin.AuthPairSubmitCode(ctx, jStart.PairingId, confirmResp.Code))
		require.Eventually(t, func() bool {
			snap, err := clPin.AuthPairGet(ctx, jStart.PairingId)
			return err == nil && snap.State == "failed" && snap.Error != nil && snap.Error.Code == "pair.network_mismatch"
		}, 10*time.Second, 25*time.Millisecond)
		_ = clA.DevicePairCancel(ctx, hStart.PairingId)
		require.Eventually(t, func() bool {
			snap, err := clA.DevicePairGet(ctx, hStart.PairingId)
			return err == nil && snap.State == "failed"
		}, 10*time.Second, 25*time.Millisecond)

		// Three wrong codes trigger 429 pair.cooldown with Retry-After on holder start.
		for range 3 {
			h, err := clA.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
			require.NoError(t, err)
			j, err := clPin.AuthPairStart(ctx, api.AuthPairStartRequest{Mode: "scan", Payload: h.Payload})
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				snap, err := clA.DevicePairGet(ctx, h.PairingId)
				return err == nil && snap.State == "awaiting_approval"
			}, 10*time.Second, 25*time.Millisecond)
			cResp, err := clA.DevicePairConfirm(ctx, h.PairingId)
			require.NoError(t, err)
			wrong := "000000"
			if cResp.Code == wrong {
				wrong = "999999"
			}
			require.Eventually(t, func() bool {
				snap, err := clPin.AuthPairGet(ctx, j.PairingId)
				return err == nil && snap.State == "awaiting_code"
			}, 10*time.Second, 25*time.Millisecond)
			require.NoError(t, clPin.AuthPairSubmitCode(ctx, j.PairingId, wrong))
			require.Eventually(t, func() bool {
				snap, err := clA.DevicePairGet(ctx, h.PairingId)
				return err == nil && snap.State == "failed" && snap.Error != nil && snap.Error.Code == "pair.wrong_code"
			}, 10*time.Second, 25*time.Millisecond)
			require.Eventually(t, func() bool {
				snap, err := clPin.AuthPairGet(ctx, j.PairingId)
				return err == nil && snap.State == "failed"
			}, 10*time.Second, 25*time.Millisecond)
		}

		resp, raw := doRequest(t, http.MethodPost, devA.base+"/v1/devices/pair", `{"mode":"display"}`)
		assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode, string(raw))
		assert.NotEmpty(t, resp.Header.Get("Retry-After"))
		var envErr api.ErrorEnvelope
		require.NoError(t, json.Unmarshal(raw, &envErr))
		assert.Equal(t, "pair.cooldown", envErr.Error.Code)
	})
}
