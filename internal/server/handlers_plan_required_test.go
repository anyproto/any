package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anyproto/any-sync/app"
	anyauth "github.com/anyproto/any-sync/auth"
	"github.com/anyproto/any-sync/auth/authproto"
	"github.com/anyproto/any-sync/commonspace/headsync"
	"github.com/anyproto/any-sync/commonspace/object/accountdata"
	"github.com/anyproto/any-sync/commonspace/object/keyvalue"
	"github.com/anyproto/any-sync/commonspace/spacesyncproto"
	"github.com/anyproto/any-sync/consensus/consensusproto"
	"github.com/anyproto/any-sync/coordinator/coordinatorproto"
	"github.com/anyproto/any-sync/identityrepo/identityrepoproto"
	"github.com/anyproto/any-sync/net/peerservice"
	"github.com/anyproto/any-sync/net/pool"
	"github.com/anyproto/any-sync/net/rpc"
	rpcserver "github.com/anyproto/any-sync/net/rpc/server"
	"github.com/anyproto/any-sync/net/secureservice"
	"github.com/anyproto/any-sync/net/transport/yamux"
	"github.com/anyproto/any-sync/nodeconf"
	"github.com/anyproto/any-sync/app/ldiff"
	"github.com/anyproto/any-sync/testutil/accounttest"
	"github.com/anyproto/any-sync/util/crypto"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	anysyncsdk "github.com/anyproto/any-sync-sdk"
	"github.com/anyproto/any-sync-sdk/space"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
	"github.com/anyproto/any/internal/config"
)

type planNodeConfig struct {
	nodeConf nodeconf.Configuration
	auth     anyauth.Config
}

func (c *planNodeConfig) Init(*app.App) error                 { return nil }
func (c *planNodeConfig) Name() string                        { return "config" }
func (c *planNodeConfig) GetNodeConf() nodeconf.Configuration { return c.nodeConf }
func (c *planNodeConfig) GetAuth() anyauth.Config             { return c.auth }

func (c *planNodeConfig) GetDrpc() rpc.Config {
	return rpc.Config{Stream: rpc.StreamConfig{MaxMsgSizeMb: 1}}
}

func (c *planNodeConfig) GetYamux() yamux.Config {
	return yamux.Config{WriteTimeoutSec: 10, DialTimeoutSec: 10}
}

type planConfSource struct{}

func (planConfSource) Init(*app.App) error { return nil }
func (planConfSource) Name() string        { return nodeconf.CNameSource }

func (planConfSource) GetLast(context.Context, string) (nodeconf.Configuration, error) {
	return nodeconf.Configuration{}, nodeconf.ErrConfigurationNotFound
}

func (planConfSource) IsNetworkNeedsUpdate(context.Context) (bool, error) {
	return false, nil
}

type planConfStore struct{}

func (planConfStore) Init(*app.App) error { return nil }
func (planConfStore) Name() string        { return nodeconf.CNameStore }

func (planConfStore) GetLast(context.Context, string) (nodeconf.Configuration, error) {
	return nodeconf.Configuration{}, nodeconf.ErrConfigurationNotFound
}

func (planConfStore) SaveLast(context.Context, nodeconf.Configuration) error {
	return nil
}

type planSyncServer struct {
	spacesyncproto.DRPCSpaceSyncUnimplementedServer

	auth   anyauth.AuthService
	mu     sync.Mutex
	spaces map[string]*spacesyncproto.SpacePayload
}

func (s *planSyncServer) SpacePush(ctx context.Context, req *spacesyncproto.SpacePushRequest) (*spacesyncproto.SpacePushResponse, error) {
	spaceId := req.GetPayload().GetSpaceHeader().GetId()
	if !s.auth.IsAllow(ctx, anyauth.Action{SpaceId: spaceId, Op: "SpacePush", Perm: authproto.Permission_SyncWrite}) {
		return nil, anyauth.ErrGrantRequired
	}
	s.mu.Lock()
	if s.spaces == nil {
		s.spaces = map[string]*spacesyncproto.SpacePayload{}
	}
	s.spaces[spaceId] = req.GetPayload()
	s.mu.Unlock()
	return &spacesyncproto.SpacePushResponse{}, nil
}

func (s *planSyncServer) SpacePull(_ context.Context, req *spacesyncproto.SpacePullRequest) (*spacesyncproto.SpacePullResponse, error) {
	s.mu.Lock()
	payload := s.spaces[req.GetId()]
	s.mu.Unlock()
	if payload == nil {
		return nil, spacesyncproto.ErrSpaceMissing
	}
	return &spacesyncproto.SpacePullResponse{Payload: payload}, nil
}

func (s *planSyncServer) ObjectSyncStream(stream spacesyncproto.DRPCSpaceSync_ObjectSyncStreamStream) error {
	for {
		if _, err := stream.Recv(); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (s *planSyncServer) HeadSync(ctx context.Context, req *spacesyncproto.HeadSyncRequest) (*spacesyncproto.HeadSyncResponse, error) {
	s.mu.Lock()
	payload := s.spaces[req.GetSpaceId()]
	s.mu.Unlock()
	d := ldiff.New(32, 256)
	if payload != nil && payload.GetSpaceSettingsPayloadId() != "" {
		hasher := ldiff.NewHasher()
		d.Set(ldiff.Element{
			Id:   payload.GetSpaceSettingsPayloadId(),
			Head: hasher.HashId(payload.GetSpaceSettingsPayloadId()),
		})
		ldiff.ReleaseHasher(hasher)
	}
	return headsync.HandleRangeRequest(ctx, d, req)
}

func (s *planSyncServer) StoreDiff(ctx context.Context, req *spacesyncproto.StoreDiffRequest) (*spacesyncproto.StoreDiffResponse, error) {
	return keyvalue.HandleRangeRequest(ctx, ldiff.New(32, 256), req)
}

func (s *planSyncServer) StoreElements(stream spacesyncproto.DRPCSpaceSync_StoreElementsStream) error {
	for {
		if _, err := stream.Recv(); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (s *planSyncServer) AclAddRecord(ctx context.Context, req *spacesyncproto.AclAddRecordRequest) (*spacesyncproto.AclAddRecordResponse, error) {
	if !s.auth.IsAllow(ctx, anyauth.Action{SpaceId: req.GetSpaceId(), Op: "AclAddRecord", Perm: authproto.Permission_SyncWrite}) {
		return nil, anyauth.ErrGrantRequired
	}
	return &spacesyncproto.AclAddRecordResponse{RecordId: "rec-1"}, nil
}

func (s *planSyncServer) AclGetRecords(_ context.Context, req *spacesyncproto.AclGetRecordsRequest) (*spacesyncproto.AclGetRecordsResponse, error) {
	s.mu.Lock()
	payload := s.spaces[req.GetSpaceId()]
	s.mu.Unlock()
	if payload != nil && req.GetAclHead() == "" && payload.GetAclPayloadId() != "" {
		rec := &consensusproto.RawRecordWithId{
			Id:      payload.GetAclPayloadId(),
			Payload: payload.GetAclPayload(),
		}
		raw, err := rec.MarshalVT()
		if err != nil {
			return nil, err
		}
		return &spacesyncproto.AclGetRecordsResponse{Records: [][]byte{raw}}, nil
	}
	return &spacesyncproto.AclGetRecordsResponse{}, nil
}

type planTestNode struct {
	coordinatorproto.DRPCCoordinatorUnimplementedServer
	identityrepoproto.DRPCIdentityRepoUnimplementedServer

	auth    anyauth.AuthService
	netKey  crypto.PrivKey
	receipt *coordinatorproto.GetSyncReceiptResponse
	mu      sync.Mutex
}

func (n *planTestNode) Name() string { return "test.planNode" }

func (n *planTestNode) Init(a *app.App) error {
	n.auth = a.MustComponent(anyauth.CName).(anyauth.AuthService)
	srv := a.MustComponent(rpcserver.CName).(rpcserver.DRPCServer)
	if err := coordinatorproto.DRPCRegisterCoordinator(srv, n); err != nil {
		return err
	}
	if err := identityrepoproto.DRPCRegisterIdentityRepo(srv, n); err != nil {
		return err
	}
	return spacesyncproto.DRPCRegisterSpaceSync(srv, &planSyncServer{
		auth:   n.auth,
		spaces: map[string]*spacesyncproto.SpacePayload{},
	})
}

func (n *planTestNode) setReceipt(resp *coordinatorproto.GetSyncReceiptResponse) {
	n.mu.Lock()
	n.receipt = resp
	n.mu.Unlock()
}

func (n *planTestNode) GetSyncReceipt(context.Context, *coordinatorproto.GetSyncReceiptRequest) (*coordinatorproto.GetSyncReceiptResponse, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.receipt == nil {
		return &coordinatorproto.GetSyncReceiptResponse{Enforced: true, RetryAfter: 60}, nil
	}
	return n.receipt, nil
}

func (n *planTestNode) NetworkConfiguration(context.Context, *coordinatorproto.NetworkConfigurationRequest) (*coordinatorproto.NetworkConfigurationResponse, error) {
	return &coordinatorproto.NetworkConfigurationResponse{ConfigurationId: "conf1"}, nil
}

func (n *planTestNode) NotifySubscribe(_ *coordinatorproto.NotifySubscribeRequest, stream coordinatorproto.DRPCCoordinator_NotifySubscribeStream) error {
	<-stream.Context().Done()
	return stream.Context().Err()
}

func (n *planTestNode) InboxFetch(context.Context, *coordinatorproto.InboxFetchRequest) (*coordinatorproto.InboxFetchResponse, error) {
	return &coordinatorproto.InboxFetchResponse{}, nil
}

func (n *planTestNode) DeletionLog(context.Context, *coordinatorproto.DeletionLogRequest) (*coordinatorproto.DeletionLogResponse, error) {
	return &coordinatorproto.DeletionLogResponse{}, nil
}

func (n *planTestNode) SpaceSign(_ context.Context, _ *coordinatorproto.SpaceSignRequest) (*coordinatorproto.SpaceSignResponse, error) {
	return &coordinatorproto.SpaceSignResponse{Receipt: &coordinatorproto.SpaceReceiptWithSignature{}}, nil
}

func (n *planTestNode) SpaceMakeShareable(ctx context.Context, req *coordinatorproto.SpaceMakeShareableRequest) (*coordinatorproto.SpaceMakeShareableResponse, error) {
	if !n.auth.IsAllow(ctx, anyauth.Action{SpaceId: req.GetSpaceId(), Op: "SpaceMakeShareable", Perm: authproto.Permission_SyncWrite}) {
		return nil, anyauth.ErrGrantRequired
	}
	return &coordinatorproto.SpaceMakeShareableResponse{}, nil
}

func (n *planTestNode) AclAddRecord(ctx context.Context, req *coordinatorproto.AclAddRecordRequest) (*coordinatorproto.AclAddRecordResponse, error) {
	if !n.auth.IsAllow(ctx, anyauth.Action{SpaceId: req.GetSpaceId(), Op: "AclAddRecord", Perm: authproto.Permission_SyncWrite}) {
		return nil, anyauth.ErrGrantRequired
	}
	return &coordinatorproto.AclAddRecordResponse{RecordId: "coord-rec-1", Payload: req.GetPayload()}, nil
}

func (n *planTestNode) DataPut(_ context.Context, _ *identityrepoproto.DataPutRequest) (*identityrepoproto.Ok, error) {
	return &identityrepoproto.Ok{}, nil
}

func (n *planTestNode) DataPull(context.Context, *identityrepoproto.DataPullRequest) (*identityrepoproto.DataPullResponse, error) {
	return &identityrepoproto.DataPullResponse{}, nil
}

func startPlanTestServer(t *testing.T) (d *deps, e *echo.Echo, node *planTestNode) {
	t.Helper()
	logConfigOnce.Do(config.Defaults().Log.ApplyGlobal)

	netKey, _, err := crypto.GenerateRandomEd25519KeyPair()
	require.NoError(t, err)
	peerKey, _, err := crypto.GenerateRandomEd25519KeyPair()
	require.NoError(t, err)
	_, fileNetPub, err := crypto.GenerateRandomEd25519KeyPair()
	require.NoError(t, err)

	keys := accountdata.New(peerKey, netKey)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := "yamux://" + lis.Addr().String()

	nc := nodeconf.Configuration{
		Id:           "conf1",
		NetworkId:    netKey.GetPublic().Network(),
		CreationTime: time.Now(),
		Nodes: []nodeconf.Node{{
			PeerId:    keys.PeerId,
			Addresses: []string{addr},
			Types: []nodeconf.NodeType{
				nodeconf.NodeTypeCoordinator,
				nodeconf.NodeTypeTree,
				nodeconf.NodeTypeConsensus,
				nodeconf.NodeTypeFileV2,
			},
		}},
	}

	node = &planTestNode{
		netKey:  netKey,
		receipt: &coordinatorproto.GetSyncReceiptResponse{Enforced: true, RetryAfter: 60},
	}
	y := yamux.New()
	a := new(app.App)
	a.Register(&planNodeConfig{nodeConf: nc, auth: anyauth.Config{Enforced: true}}).
		Register(accounttest.NewWithAcc(keys)).
		Register(planConfSource{}).
		Register(planConfStore{}).
		Register(nodeconf.New()).
		Register(secureservice.New()).
		Register(rpcserver.New()).
		Register(pool.New()).
		Register(peerservice.New()).
		Register(anyauth.New()).
		Register(node).
		Register(y)

	require.NoError(t, a.Start(context.Background()))
	y.AddListener(lis)
	t.Cleanup(func() {
		_ = a.Close(context.Background())
	})

	rawYAML := fmt.Sprintf(`id: conf1
networkId: %s
fileNetworkId: %s
nodes:
  - peerId: %s
    addresses: [%q]
    types: [coordinator, tree, consensus, fileV2]
`, netKey.GetPublic().Network(), fileNetPub.Network(), keys.PeerId, addr)

	off := false
	d = newUnauthorizedDeps(t)
	d.cfg.Network = config.Network{Nodeconf: rawYAML}
	d.cfg.P2P.Enabled = &off
	d.cfg.Index.Enabled = false
	e = buildEcho(d)

	rec := doJSON(t, e, http.MethodPost, "/v1/auth", `{}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Eventually(t, func() bool {
		st := d.sdk.Account().Grants()
		return st.Fetched && st.Enforced && st.PlanRequired
	}, 5*time.Second, 20*time.Millisecond)

	return d, e, node
}

func assertPlanRequiredEnvelope(t *testing.T, what string, rec *httptest.ResponseRecorder, wantSpaceId string) {
	t.Helper()
	require.Equal(t, http.StatusConflict, rec.Code, "%s: body=%s", what, rec.Body.String())
	var env api.ErrorEnvelope
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env), what)
	assert.Equal(t, api.ErrAccountPlanRequired, env.Error.Code, what)
	assert.Equal(t, "a sync plan is required to write to the network", env.Error.Message, what)
	if wantSpaceId != "" {
		assert.Equal(t, wantSpaceId, env.Error.Details["spaceId"], what)
	}
}

// TestPlanRequiredError_AllMappers verifies that every write error mapper
// translates wrapped space.ErrPlanRequired — even when wrapping text that
// matches ACL permission-denied fallbacks — into 409 account.plan_required.
func TestPlanRequiredError_AllMappers(t *testing.T) {
	wrapped := fmt.Errorf("op failed: %w: permission denied", space.ErrPlanRequired)
	var d deps
	mappers := map[string]func(echo.Context) error{
		"retryPushError": func(c echo.Context) error {
			return retryPushError(c, wrapped, "s1", nil)
		},
		"spaceError": func(c echo.Context) error {
			return spaceError(c, wrapped, "s1")
		},
		"spaceDeleteError": func(c echo.Context) error {
			return d.spaceDeleteError(c, wrapped, "s1")
		},
		"childrenError": func(c echo.Context) error {
			return d.childrenError(c, wrapped, "s1")
		},
		"aclOpError": func(c echo.Context) error {
			return aclOpError(c, wrapped, map[string]any{"spaceId": "s1"})
		},
		"aclIdentityOpError": func(c echo.Context) error {
			return aclIdentityOpError(c, wrapped, "identities", map[string]any{"spaceId": "s1"})
		},
		"shareOpError": func(c echo.Context) error {
			return shareOpError(c, wrapped, "accounts", map[string]any{"spaceId": "s1"})
		},
		"childOpError": func(c echo.Context) error {
			return childOpError(c, wrapped, "s1", "identities")
		},
	}
	for name, fn := range mappers {
		rec, _ := mapErrorReply(t, fn)
		assertPlanRequiredEnvelope(t, name, rec, "s1")
	}

	// Read and stored-local-write mappers (sdkOpError, fileError) must not
	// misreport stored local writes as 409 account.plan_required.
	for name, fn := range map[string]func(echo.Context) error{
		"sdkOpError": func(c echo.Context) error {
			return sdkOpError(c, wrapped, map[string]any{"spaceId": "s1"})
		},
		"fileError": func(c echo.Context) error {
			return fileError(c, wrapped, map[string]any{"spaceId": "s1"})
		},
	} {
		rec, _ := mapErrorReply(t, fn)
		assert.NotEqual(t, http.StatusConflict, rec.Code, name)
	}
}

// TestServer_PlanRequired_EndToEnd verifies sync-status reads + SSE,
// file durability status + stats, and 409 account.plan_required responses
// across space retry-push, sharing/ACL writes, and account profile writes.
func TestServer_PlanRequired_EndToEnd(t *testing.T) {
	d, e, node := startPlanTestServer(t)

	srv := httptest.NewServer(e)
	defer srv.Close()
	cl := client.New(strings.TrimPrefix(srv.URL, "http://"), 0)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Subscribe to account-wide sync status before creating spaces and toggling grants.
	streamCtx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()
	frames := make(chan client.SSEFrame, 32)
	go func() {
		_ = cl.StreamSyncStatusAccount(streamCtx, func(f client.SSEFrame) error {
			select {
			case frames <- f:
			case <-streamCtx.Done():
			}
			return nil
		})
	}()
	first := waitFrame(t, frames, 5*time.Second)
	require.Equal(t, "ready", first.Event)

	// Create an organization space and wait until the node stream brings networkPeers > 0,
	// surfacing state: "plan_required" on GET /v1/spaces/:spaceId/sync-status and SSE.
	rec := doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"Org","spaceType":"any.organization"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var org api.SpaceInfo
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &org))

	require.Eventually(t, func() bool {
		r := doJSON(t, e, http.MethodGet, "/v1/spaces/"+org.Id+"/sync-status", "")
		if r.Code != http.StatusOK {
			return false
		}
		var st api.SpaceSyncStatusResponse
		return json.Unmarshal(r.Body.Bytes(), &st) == nil && st.State == "plan_required" && st.NetworkPeers >= 1
	}, 10*time.Second, 50*time.Millisecond)

	// Verify /v1/sync-status/subscribe delivers the initial status frame with state == "plan_required".
	sawPlanRequiredSSE := false
	deadline := time.After(5 * time.Second)
	for !sawPlanRequiredSSE {
		select {
		case f := <-frames:
			if f.Event != "status" {
				continue
			}
			var st api.SpaceSyncStatusResponse
			require.NoError(t, json.Unmarshal(f.Data, &st))
			if st.SpaceId == org.Id && st.State == "plan_required" {
				sawPlanRequiredSSE = true
			}
		case <-deadline:
			require.FailNow(t, "timed out waiting for initial plan_required sync-status SSE frame")
		}
	}
	assert.True(t, sawPlanRequiredSSE)

	// Create an object, subscribe to /files/subscribe, and attach a non-inline file (> 4096 bytes)
	// to verify file status, stats, and SSE frames surface plan_required.
	fileStreamCtx, fileStreamCancel := context.WithCancel(ctx)
	defer fileStreamCancel()
	fileFrames := make(chan client.SSEFrame, 32)
	go func() {
		_ = cl.StreamFileStatusSubscribe(fileStreamCtx, org.Id, func(f client.SSEFrame) error {
			select {
			case fileFrames <- f:
			case <-fileStreamCtx.Done():
			}
			return nil
		})
	}()
	require.Equal(t, "ready", waitFrame(t, fileFrames, 5*time.Second).Event)

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+org.Id+"/objects", `{"type":"page"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var obj api.ObjectsCreateResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &obj))

	blob := bytes.Repeat([]byte("plan-required-file-payload-"), 250)
	rec = doRaw(t, e, http.MethodPost,
		"/v1/spaces/"+org.Id+"/objects/"+obj.ObjectId+"/files?name=doc.bin",
		"application/octet-stream", blob)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var finfo api.FileInfo
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &finfo))
	assert.False(t, finfo.Inline)

	require.Eventually(t, func() bool {
		r := doJSON(t, e, http.MethodGet, "/v1/spaces/"+org.Id+"/files/"+finfo.FileId+"/status", "")
		if r.Code != http.StatusOK {
			return false
		}
		var fst api.FileStatus
		return json.Unmarshal(r.Body.Bytes(), &fst) == nil && fst.State == api.FileStatePlanRequired && fst.Attempts == 0
	}, 5*time.Second, 20*time.Millisecond)

	rec = doJSON(t, e, http.MethodGet, "/v1/spaces/"+org.Id+"/files/stats", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var fstats api.FileStats
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &fstats))
	assert.Equal(t, api.FileStats{Total: 1, PlanRequired: 1}, fstats)

	sawFilePlanRequired := false
	fileDeadline := time.After(5 * time.Second)
	for !sawFilePlanRequired {
		select {
		case f := <-fileFrames:
			if f.Event != "status" {
				continue
			}
			var fst api.FileStatus
			require.NoError(t, json.Unmarshal(f.Data, &fst))
			if fst.FileId == finfo.FileId && fst.State == api.FileStatePlanRequired {
				sawFilePlanRequired = true
			}
		case <-fileDeadline:
			require.FailNow(t, "timed out waiting for file status SSE frame with plan_required")
		}
	}

	// Create a child space and verify retry-push answers 409 account.plan_required.
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces",
		fmt.Sprintf(`{"name":"Child","parentSpaceId":%q}`, org.Id))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var child api.SpaceInfo
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &child))

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+child.Id+"/retry-push", "")
	assertPlanRequiredEnvelope(t, "POST /retry-push", rec, child.Id)

	// Create a regular space for guest-key and sharing/ACL write checks.
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"Regular"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var regular api.SpaceInfo
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &regular))

	_, peerPub, err := crypto.GenerateRandomEd25519KeyPair()
	require.NoError(t, err)

	for name, call := range map[string]struct {
		method string
		path   string
		body   string
	}{
		"invite create": {
			method: http.MethodPost,
			path:   "/v1/spaces/" + regular.Id + "/invites",
		},
		"guest key create": {
			method: http.MethodPost,
			path:   "/v1/spaces/" + regular.Id + "/guest-key",
		},
		"acl add": {
			method: http.MethodPost,
			path:   "/v1/spaces/" + regular.Id + "/acl/add",
			body:   fmt.Sprintf(`{"accounts":[{"identity":%q,"permission":"writer"}]}`, peerPub.Account()),
		},
	} {
		rec = doJSON(t, e, call.method, call.path, call.body)
		assertPlanRequiredEnvelope(t, name, rec, regular.Id)
	}

	// Account profile metadata and avatar routes remain usable without a sync plan
	// (identityRepo DataPut and coordinator SpaceSign are ungated; avatar backup parks in plan_required).
	rec = doJSON(t, e, http.MethodPut, "/v1/account/metadata", `{"name":"Alice"}`)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	rec = doRaw(t, e, http.MethodPut, "/v1/account/icon?name=me.png", "image/png", pngBytes)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	rec = doJSON(t, e, http.MethodDelete, "/v1/account/icon", "")
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	// Redeeming an access code via POST /v1/account/access-code triggers ExpectGrants(),
	// automatically picking up the newly issued sync + file grant receipt, transitioning
	// sync-status SSE out of plan_required, and waking parked file uploads.
	inviteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"accepted","redemptionId":"red-1"}`))
	}))
	defer inviteSrv.Close()
	d.cfg.Access.RedeemUrl = inviteSrv.URL

	nowUnix := uint64(time.Now().Unix())
	endUnix := nowUnix + 3600
	fullReceipt, err := anyauth.IssueReceipt(node.netKey, anyauth.ReceiptParams{
		Account:    d.signKey.GetPublic(),
		IssuedAt:   nowUnix,
		ValidUntil: endUnix,
		Grants: []*authproto.Grant{{
			Perms: []authproto.Permission{
				authproto.Permission_SyncWrite,
				authproto.Permission_FileWrite,
			},
			ValidUntil: endUnix,
			Scope:      &authproto.Grant_AllSpaces{AllSpaces: true},
		}},
	})
	require.NoError(t, err)
	node.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Receipt: fullReceipt, Enforced: true})

	rec = doJSON(t, e, http.MethodPost, "/v1/account/access-code", `{"code":"PLAN-1234"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Eventually(t, func() bool {
		return !d.sdk.Account().Grants().PlanRequired
	}, 5*time.Second, 20*time.Millisecond)

	// Sync-status SSE transitions org.Id out of "plan_required".
	sawExitedPlanRequired := false
	exitDeadline := time.After(5 * time.Second)
	for !sawExitedPlanRequired {
		select {
		case f := <-frames:
			if f.Event != "status" {
				continue
			}
			var st api.SpaceSyncStatusResponse
			require.NoError(t, json.Unmarshal(f.Data, &st))
			if st.SpaceId == org.Id && st.State != "plan_required" {
				sawExitedPlanRequired = true
			}
		case <-exitDeadline:
			require.FailNow(t, "timed out waiting for sync-status SSE to exit plan_required")
		}
	}

	// Parked file backup wakes out of plan_required (PlanRequired count drops to 0).
	require.Eventually(t, func() bool {
		r := doJSON(t, e, http.MethodGet, "/v1/spaces/"+org.Id+"/files/stats", "")
		if r.Code != http.StatusOK {
			return false
		}
		var st api.FileStats
		return json.Unmarshal(r.Body.Bytes(), &st) == nil && st.PlanRequired == 0
	}, 5*time.Second, 50*time.Millisecond)
}

// TestLogin_CompletesWithoutPlanWhenTechSpaceOnNode verifies that restoring an
// existing account via mnemonic login (POST /v1/auth {"mnemonic": ...}) does not
// deadlock in WaitListSynced when the account's tech space is on the sync node
// and the account currently lacks a sync-write grant.
func TestLogin_CompletesWithoutPlanWhenTechSpaceOnNode(t *testing.T) {
	d0, _, node := startPlanTestServer(t)
	netYAML := d0.cfg.Network.Nodeconf

	off := false
	d1 := newUnauthorizedDeps(t)
	d1.cfg.Network = config.Network{Nodeconf: netYAML}
	d1.cfg.P2P.Enabled = &off
	d1.cfg.Index.Enabled = false
	e1 := buildEcho(d1)

	created := postAuth(t, e1, `{}`)
	require.NotEmpty(t, created.Mnemonic)

	nowUnix := uint64(time.Now().Unix())
	endUnix := nowUnix + 3600
	grantRaw, err := anyauth.IssueReceipt(node.netKey, anyauth.ReceiptParams{
		Account:    d1.signKey.GetPublic(),
		IssuedAt:   nowUnix,
		ValidUntil: endUnix,
		Grants: []*authproto.Grant{{
			Perms:      []authproto.Permission{authproto.Permission_SyncWrite},
			ValidUntil: endUnix,
			Scope:      &authproto.Grant_AllSpaces{AllSpaces: true},
		}},
	})
	require.NoError(t, err)
	node.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Receipt: grantRaw, Enforced: true})
	d1.sdk.Account().RefreshGrants()
	require.Eventually(t, func() bool {
		return d1.sdk.Account().CanWrite(space.GrantPermSyncWrite, "")
	}, 5*time.Second, 20*time.Millisecond)

	// Push d1's tech space to planSyncServer, then clear grants back to ungranted enforced mode.
	require.Eventually(t, func() bool {
		return d1.sdk.Spaces().SyncSpaceList(context.Background()) == nil
	}, 5*time.Second, 50*time.Millisecond)

	node.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Enforced: true, RetryAfter: 60})

	// Restore d1's mnemonic on a brand-new second device d2 with NO firstSync stub, while ungranted.
	d2 := newUnauthorizedDeps(t)
	d2.cfg.Network = config.Network{Nodeconf: netYAML}
	d2.cfg.P2P.Enabled = &off
	d2.cfg.Index.Enabled = false
	e2 := buildEcho(d2)

	rec := doJSON(t, e2, http.MethodPost, "/v1/auth", `{"mnemonic":`+strconv.Quote(created.Mnemonic)+`}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Eventually(t, func() bool {
		st := authStatusOf(t, e2)
		return st.Authorized && st.AccountId == created.AccountId
	}, 15*time.Second, 50*time.Millisecond)
	assert.True(t, d2.sdk.Account().Grants().PlanRequired)
}

// TestLogin_SurfacesPlanRequired verifies that a pending login waiting for
// first sync surfaces login.sync == "plan_required" on GET /v1/auth once
// connected to a grant-enforcing network without a sync grant, and that
// redeeming an access code during the wait triggers ExpectGrants().
func TestLogin_SurfacesPlanRequired(t *testing.T) {
	d0, _, node := startPlanTestServer(t)
	netYAML := d0.cfg.Network.Nodeconf

	phrase, account := otherMnemonic(t)
	off := false
	d := newUnauthorizedDeps(t)
	d.cfg.Network = config.Network{Nodeconf: netYAML}
	d.cfg.P2P.Enabled = &off
	d.cfg.Index.Enabled = false
	d.firstSync = func(ctx context.Context, _ *anysyncsdk.SDK) error {
		<-ctx.Done()
		return ctx.Err()
	}
	e := buildEcho(d)

	rec := doJSON(t, e, http.MethodPost, "/v1/auth", `{"mnemonic":`+strconv.Quote(phrase)+`}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Eventually(t, func() bool {
		st := authStatusOf(t, e)
		return !st.Authorized && st.Login != nil && st.Login.AccountId == account &&
			st.Login.Sync == "plan_required" && st.Login.NetworkPeers >= 1
	}, 10*time.Second, 50*time.Millisecond)

	// Redeeming an access code during waiting login triggers ExpectGrants() and clears PlanRequired.
	inviteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"accepted","redemptionId":"red-wait"}`))
	}))
	defer inviteSrv.Close()
	d.cfg.Access.RedeemUrl = inviteSrv.URL

	w := d.login.Load()
	require.NotNil(t, w)
	nowUnix := uint64(time.Now().Unix())
	endUnix := nowUnix + 3600
	grantRaw, err := anyauth.IssueReceipt(node.netKey, anyauth.ReceiptParams{
		Account:    w.eng.signKey.GetPublic(),
		IssuedAt:   nowUnix,
		ValidUntil: endUnix,
		Grants: []*authproto.Grant{{
			Perms:      []authproto.Permission{authproto.Permission_SyncWrite, authproto.Permission_FileWrite},
			ValidUntil: endUnix,
			Scope:      &authproto.Grant_AllSpaces{AllSpaces: true},
		}},
	})
	require.NoError(t, err)
	node.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Receipt: grantRaw, Enforced: true})

	rec = doJSON(t, e, http.MethodPost, "/v1/account/access-code", `{"code":"WAIT-PLAN"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Eventually(t, func() bool {
		cur := d.login.Load()
		return cur != nil && !cur.sdk.Account().Grants().PlanRequired
	}, 5*time.Second, 50*time.Millisecond)

	require.Eventually(t, func() bool {
		st := authStatusOf(t, e)
		return !st.Authorized && st.Login != nil && st.Login.Sync != "plan_required"
	}, 5*time.Second, 50*time.Millisecond)
}

// TestRedeemAccessCode_WhileLoginOpens_PicksUpGrant verifies that when a waiting
// login finishes its first sync while POST /v1/account/access-code is in flight,
// ExpectGrants() still runs on the newly opened engine.
func TestRedeemAccessCode_WhileLoginOpens_PicksUpGrant(t *testing.T) {
	d0, _, node := startPlanTestServer(t)
	phrase, account := otherMnemonic(t)
	off := false
	d := newUnauthorizedDeps(t)
	d.cfg.Network = config.Network{Nodeconf: d0.cfg.Network.Nodeconf}
	d.cfg.P2P.Enabled = &off
	d.cfg.Index.Enabled = false
	release := make(chan struct{})
	d.firstSync = func(ctx context.Context, _ *anysyncsdk.SDK) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	e := buildEcho(d)

	rec := doJSON(t, e, http.MethodPost, "/v1/auth", `{"mnemonic":`+strconv.Quote(phrase)+`}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Eventually(t, func() bool {
		st := authStatusOf(t, e)
		return !st.Authorized && st.Login != nil && st.Login.AccountId == account &&
			st.Login.Sync == "plan_required"
	}, 10*time.Second, 50*time.Millisecond)

	w := d.login.Load()
	require.NotNil(t, w)
	nowUnix := uint64(time.Now().Unix())
	endUnix := nowUnix + 3600
	grantRaw, err := anyauth.IssueReceipt(node.netKey, anyauth.ReceiptParams{
		Account:    w.eng.signKey.GetPublic(),
		IssuedAt:   nowUnix,
		ValidUntil: endUnix,
		Grants: []*authproto.Grant{{
			Perms:      []authproto.Permission{authproto.Permission_SyncWrite, authproto.Permission_FileWrite},
			ValidUntil: endUnix,
			Scope:      &authproto.Grant_AllSpaces{AllSpaces: true},
		}},
	})
	require.NoError(t, err)
	node.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Receipt: grantRaw, Enforced: true})

	inviteSrv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		close(release)
		deadline := time.Now().Add(10 * time.Second)
		for !d.ready.Load() && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write([]byte(`{"status":"accepted","redemptionId":"red-open"}`))
	}))
	defer inviteSrv.Close()
	d.cfg.Access.RedeemUrl = inviteSrv.URL

	rec = doJSON(t, e, http.MethodPost, "/v1/account/access-code", `{"code":"RACE-PLAN"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.True(t, d.ready.Load())

	require.Eventually(t, func() bool {
		return !d.sdk.Account().Grants().PlanRequired
	}, 5*time.Second, 50*time.Millisecond)
}

// TestPlanRequired_NeverSurfacedWhenNotEnforced verifies that on a non-enforcing
// network (Enforced: false) and on offline servers, space sync status, login.sync,
// and file durability status never report "plan_required".
func TestPlanRequired_NeverSurfacedWhenNotEnforced(t *testing.T) {
	d, e, node := startPlanTestServer(t)
	node.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Enforced: false, RetryAfter: 60})
	d.sdk.Account().RefreshGrants()

	require.Eventually(t, func() bool {
		g := d.sdk.Account().Grants()
		return g.Fetched && !g.Enforced && !g.PlanRequired
	}, 5*time.Second, 20*time.Millisecond)

	rec := doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"OpenNetSpace"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var sp api.SpaceInfo
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sp))

	require.Eventually(t, func() bool {
		r := doJSON(t, e, http.MethodGet, "/v1/spaces/"+sp.Id+"/sync-status", "")
		if r.Code != http.StatusOK {
			return false
		}
		var st api.SpaceSyncStatusResponse
		return json.Unmarshal(r.Body.Bytes(), &st) == nil && st.NetworkPeers >= 1 && st.State != "plan_required"
	}, 5*time.Second, 50*time.Millisecond)

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/objects", `{"type":"page"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var obj api.ObjectsCreateResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &obj))

	blob := bytes.Repeat([]byte("observe-mode-file-"), 300)
	rec = doRaw(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/objects/"+obj.ObjectId+"/files?name=obs.bin", "application/octet-stream", blob)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var finfo api.FileInfo
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &finfo))

	rec = doJSON(t, e, http.MethodGet, "/v1/spaces/"+sp.Id+"/files/"+finfo.FileId+"/status", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var fst api.FileStatus
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &fst))
	assert.NotEqual(t, api.FileStatePlanRequired, fst.State)

	// Waiting login against non-enforcing network never reports login.sync == "plan_required".
	phrase, account := otherMnemonic(t)
	off := false
	dWait := newUnauthorizedDeps(t)
	dWait.cfg.Network = config.Network{Nodeconf: d.cfg.Network.Nodeconf}
	dWait.cfg.P2P.Enabled = &off
	dWait.cfg.Index.Enabled = false
	dWait.firstSync = func(ctx context.Context, _ *anysyncsdk.SDK) error {
		<-ctx.Done()
		return ctx.Err()
	}
	eWait := buildEcho(dWait)
	rec = doJSON(t, eWait, http.MethodPost, "/v1/auth", `{"mnemonic":`+strconv.Quote(phrase)+`}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Eventually(t, func() bool {
		st := authStatusOf(t, eWait)
		return !st.Authorized && st.Login != nil && st.Login.AccountId == account &&
			st.Login.NetworkPeers >= 1 && st.Login.Sync != "plan_required"
	}, 10*time.Second, 50*time.Millisecond)
}
