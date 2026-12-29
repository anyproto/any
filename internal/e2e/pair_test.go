package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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
	addr := freeLoopbackAddr(t)
	cfgPath := filepath.Join(dataDir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(e.configYAML(config.ModeStandalone)), 0o600))
	t.Logf("peer %s: addr=%s data=%s (standalone)", name, addr, dataDir)
	srv := execServer(t, e.bin, cfgPath, dataDir, addr)
	waitForReady(t, addr, 30*time.Second)
	p := &peer{name: name, addr: addr, dataDir: dataDir, base: "http://" + addr, srv: srv}
	t.Cleanup(func() { p.stop(t) })
	return p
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

// TestE2E_Pair exercises relay-only device pairing end to end against real
// compiled `any` binaries, an unreachable any-sync nodeconf, and in-process
// iroh relay and pkarr servers.
func TestE2E_Pair(t *testing.T) {
	if testing.Short() {
		t.Skip("pairing e2e boots multiple real servers; rerun without -short")
	}

	relaySrv := httptest.NewServer(relayserver.New())
	defer relaySrv.Close()
	pkarrSrv := httptest.NewServer(dnsserver.New())
	defer pkarrSrv.Close()

	env := &pairEnv{
		bin:          buildBinary(t),
		nodeconfPath: writeDeadNodeconf(t),
		relayURL:     relaySrv.URL,
		pkarrURL:     pkarrSrv.URL,
	}

	// Device A: standalone holder with a fresh account and one space.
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
	streamA := client.New(devA.addr, 0)

	var (
		devB  *peer
		selfB string
	)

	parentT := t

	// 1. Standalone Joiner displays / Holder scans.
	t.Run("standalone_joiner_displays_holder_scans", func(t *testing.T) {
		devB = env.startStandalone(parentT, "devB")
		res := runPairExchange(t, pairExchangeOpts{
			holderClient:   clA,
			holderStreamCl: streamA,
			joinerClient:   client.New(devB.addr, 30*time.Second),
			joinerStreamCl: client.New(devB.addr, 0),
			deviceName:     "SSH Box",
			wantAccountID:  created.AccountId,
			joinerDisplays: true,
		})

		stB := waitForAuthorized(t, devB.base, 2*time.Minute)
		assert.Equal(t, created.AccountId, stB.AccountId)
		assert.True(t, stB.Capabilities.Pair)

		selfB = devicesOn(t, devB.base).Self
		require.NotEmpty(t, selfB)
		assert.Equal(t, res.joinerSnap.PeerId, selfB)
		assert.NotEqual(t, selfA, selfB)

		// Verify seed-only wallet persisted on disk under devB's account dir.
		acctDirB := config.AccountDir(devB.dataDir, created.AccountId)
		_, err := os.Stat(config.WalletPath(config.Config{}, acctDirB))
		require.NoError(t, err, "standalone paired joiner must persist wallet.key")

		waitForSpace(t, devB.base, space.Id, 2*time.Minute)
		waitForDeviceName(t, devB.base, selfB, "SSH Box", 2*time.Minute)
		waitForDeviceName(t, devA.base, selfB, "SSH Box", 2*time.Minute)
	})

	var (
		devM  *peer
		tokM  string
		selfM string
	)

	// 2. Holder displays / Managed Joiner scans.
	t.Run("holder_displays_managed_joiner_scans", func(t *testing.T) {
		devM, tokM = env.startManaged(parentT, "devM")
		clM := client.New(devM.addr, 30*time.Second).WithControlToken(tokM)
		streamM := client.New(devM.addr, 0).WithControlToken(tokM)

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

		// Managed mode must never write wallet.key to disk.
		acctDirM := config.AccountDir(devM.dataDir, created.AccountId)
		_, err := os.Stat(config.WalletPath(config.Config{}, acctDirM))
		assert.True(t, os.IsNotExist(err), "managed joiner must not write wallet.key")

		selfM = devicesOn(t, devM.base).Self
		require.NotEmpty(t, selfM)
		assert.Equal(t, res.joinerSnap.PeerId, selfM)
		assert.NotEqual(t, selfA, selfM)
		if selfB != "" {
			assert.NotEqual(t, selfB, selfM)
		}

		waitForSpace(t, devM.base, space.Id, 2*time.Minute)
		waitForDeviceName(t, devM.base, selfM, "Managed App", 2*time.Minute)
	})

	// 3. Managed alreadyAuthorized boot notification completes pairing.
	t.Run("managed_already_authorized_completes_pairing", func(t *testing.T) {
		require.NotNil(t, devM, "managed joiner from prior subtest required")
		clM := client.New(devM.addr, 30*time.Second).WithControlToken(tokM)
		streamM := client.New(devM.addr, 0).WithControlToken(tokM)

		res := runPairExchange(t, pairExchangeOpts{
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
		assert.Equal(t, selfM, res.joinerSnap.PeerId)
		assert.Equal(t, selfM, res.holderSnap.PeerId)
	})

	// 4. Chained pairing from seed-only holder (Device A -> Device B -> Device C).
	t.Run("chained_pairing_from_seed_only_holder", func(t *testing.T) {
		require.NotNil(t, devB, "seed-only holder from first subtest required")
		devC := env.startStandalone(t, "devC")

		res := runPairExchange(t, pairExchangeOpts{
			holderClient:   client.New(devB.addr, 30*time.Second),
			holderStreamCl: client.New(devB.addr, 0),
			joinerClient:   client.New(devC.addr, 30*time.Second),
			joinerStreamCl: client.New(devC.addr, 0),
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
}
