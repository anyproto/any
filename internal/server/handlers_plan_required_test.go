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
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anyproto/any-sync/app"
	"github.com/anyproto/any-sync/app/ldiff"
	"github.com/anyproto/any-sync/app/logger"
	anyauth "github.com/anyproto/any-sync/auth"
	"github.com/anyproto/any-sync/auth/authproto"
	"github.com/anyproto/any-sync/commonspace/headsync"
	"github.com/anyproto/any-sync/commonspace/object/accountdata"
	"github.com/anyproto/any-sync/commonspace/object/acl/list/listtest"
	"github.com/anyproto/any-sync/commonspace/object/keyvalue"
	"github.com/anyproto/any-sync/commonspace/object/tree/treechangeproto"
	"github.com/anyproto/any-sync/commonspace/spacesyncproto"
	"github.com/anyproto/any-sync/consensus/consensusproto"
	"github.com/anyproto/any-sync/coordinator/coordinatorproto"
	"github.com/anyproto/any-sync/identityrepo/identityrepoproto"
	"github.com/anyproto/any-sync/net/peer"
	"github.com/anyproto/any-sync/net/peerservice"
	"github.com/anyproto/any-sync/net/pool"
	"github.com/anyproto/any-sync/net/rpc"
	rpcserver "github.com/anyproto/any-sync/net/rpc/server"
	"github.com/anyproto/any-sync/net/secureservice"
	"github.com/anyproto/any-sync/net/transport/yamux"
	"github.com/anyproto/any-sync/nodeconf"
	"github.com/anyproto/any-sync/testutil/accounttest"
	"github.com/anyproto/any-sync/util/crypto"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"storj.io/drpc"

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

type planTestTree struct {
	root    *treechangeproto.RawTreeChangeWithId
	heads   []string
	changes []*treechangeproto.RawTreeChangeWithId
}

type planTreeUpdate struct {
	spaceId  string
	objectId string
	root     *treechangeproto.RawTreeChangeWithId
	heads    []string
	changes  []*treechangeproto.RawTreeChangeWithId
}

type planSyncServer struct {
	spacesyncproto.DRPCSpaceSyncUnimplementedServer

	auth           anyauth.AuthService
	pool           pool.Pool
	netKey         crypto.PrivKey
	holdObjectPull atomic.Pointer[chan struct{}]
	pullStarted    atomic.Pointer[chan struct{}]
	hold           sync.Map // space or object id → chan struct{}: its pulls wait for the close
	mu             sync.Mutex
	spaces         map[string]*spacesyncproto.SpacePayload
	aclRecords     map[string][]*consensusproto.RawRecordWithId
	trees          map[string]map[string]*planTestTree
}

func (s *planSyncServer) spacesWithNonEmptyTrees() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, spaceTrees := range s.trees {
		for objId, tr := range spaceTrees {
			if len(tr.heads) > 0 && !(len(tr.heads) == 1 && tr.heads[0] == objId) {
				count++
				break
			}
		}
	}
	return count
}

func (s *planSyncServer) acceptRecord(rec *consensusproto.RawRecord) (*consensusproto.RawRecordWithId, error) {
	identity, err := s.netKey.GetPublic().Marshall()
	if err != nil {
		return nil, err
	}
	rec.AcceptorIdentity = identity
	rec.AcceptorSignature, err = s.netKey.Sign(rec.Payload)
	if err != nil {
		return nil, err
	}
	return listtest.WrapAclRecord(rec), nil
}

func (s *planSyncServer) upsertTree(u planTreeUpdate) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.trees == nil {
		s.trees = map[string]map[string]*planTestTree{}
	}
	if s.trees[u.spaceId] == nil {
		s.trees[u.spaceId] = map[string]*planTestTree{}
	}
	tr := s.trees[u.spaceId][u.objectId]
	root := u.root
	var existing []*treechangeproto.RawTreeChangeWithId
	if tr != nil {
		if tr.root != nil {
			root = tr.root
		}
		existing = tr.changes
	}
	merged := slices.Clone(existing)
	have := make(map[string]struct{}, len(existing)+len(u.changes)+1)
	if root != nil {
		have[root.Id] = struct{}{}
	}
	for _, ch := range merged {
		have[ch.Id] = struct{}{}
	}
	if root != nil && len(merged) == 0 {
		merged = append(merged, root)
	}
	for _, ch := range u.changes {
		if ch != nil {
			if _, ok := have[ch.Id]; !ok {
				merged = append(merged, ch)
				have[ch.Id] = struct{}{}
			}
		}
	}
	parents := make(map[string]struct{}, len(merged))
	for _, ch := range merged {
		if ch == nil || (root != nil && ch.Id == root.Id) {
			continue
		}
		var raw treechangeproto.RawTreeChange
		if err := raw.UnmarshalVT(ch.GetRawChange()); err != nil {
			return false
		}
		var tc treechangeproto.TreeChange
		if err := tc.UnmarshalVT(raw.GetPayload()); err != nil {
			return false
		}
		for _, pid := range tc.GetTreeHeadIds() {
			if _, ok := have[pid]; !ok {
				return false
			}
			parents[pid] = struct{}{}
		}
	}
	for _, h := range u.heads {
		if _, ok := have[h]; !ok {
			return false
		}
	}
	leaves := make([]string, 0, len(u.heads)+1)
	for _, ch := range merged {
		if ch == nil {
			continue
		}
		if _, isParent := parents[ch.Id]; !isParent {
			leaves = append(leaves, ch.Id)
		}
	}
	if tr == nil {
		tr = &planTestTree{}
		s.trees[u.spaceId][u.objectId] = tr
	}
	tr.root = root
	tr.changes = merged
	if len(leaves) > 0 {
		tr.heads = leaves
	} else if len(u.heads) > 0 {
		tr.heads = slices.Clone(u.heads)
	}
	return true
}

func (s *planSyncServer) pullTreeFromPeer(ctx context.Context, peerId string, u planTreeUpdate) {
	if peerId == "" || s.pool == nil {
		return
	}
	p, err := s.pool.Get(ctx, peerId)
	if err != nil {
		return
	}
	reqBytes, err := treechangeproto.WrapFullRequest(&treechangeproto.TreeFullSyncRequest{}, u.root).MarshalVT()
	if err != nil {
		return
	}
	_ = p.DoDrpc(ctx, func(conn drpc.Conn) error {
		st, callErr := spacesyncproto.NewDRPCSpaceSyncClient(conn).ObjectSyncRequestStream(ctx, &spacesyncproto.ObjectSyncMessage{
			SpaceId:  u.spaceId,
			ObjectId: u.objectId,
			Payload:  reqBytes,
		})
		if callErr != nil {
			return callErr
		}
		defer func() { _ = st.Close() }()
		for {
			msg, recvErr := st.Recv()
			if recvErr != nil {
				return nil
			}
			var tsm treechangeproto.TreeSyncMessage
			if err := tsm.UnmarshalVT(msg.GetPayload()); err != nil {
				return err
			}
			if rsp := tsm.GetContent().GetFullSyncResponse(); rsp != nil {
				s.upsertTree(planTreeUpdate{
					spaceId:  u.spaceId,
					objectId: u.objectId,
					root:     tsm.GetRootChange(),
					heads:    rsp.GetHeads(),
					changes:  rsp.GetChanges(),
				})
			}
		}
	})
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
	if s.aclRecords == nil {
		s.aclRecords = map[string][]*consensusproto.RawRecordWithId{}
	}
	s.spaces[spaceId] = req.GetPayload()
	if len(s.aclRecords[spaceId]) == 0 && req.GetPayload().GetAclPayloadId() != "" {
		s.aclRecords[spaceId] = []*consensusproto.RawRecordWithId{{
			Id:      req.GetPayload().GetAclPayloadId(),
			Payload: req.GetPayload().GetAclPayload(),
		}}
	}
	s.mu.Unlock()
	if settingsId := req.GetPayload().GetSpaceSettingsPayloadId(); settingsId != "" {
		root := &treechangeproto.RawTreeChangeWithId{
			Id:        settingsId,
			RawChange: req.GetPayload().GetSpaceSettingsPayload(),
		}
		s.upsertTree(planTreeUpdate{
			spaceId:  spaceId,
			objectId: settingsId,
			root:     root,
			heads:    []string{settingsId},
			changes:  []*treechangeproto.RawTreeChangeWithId{root},
		})
	}
	return &spacesyncproto.SpacePushResponse{}, nil
}

// held waits while the pulls of a space or an object are on hold.
func (s *planSyncServer) held(ctx context.Context, id string) error {
	hold, ok := s.hold.Load(id)
	if !ok {
		return nil
	}
	select {
	case <-hold.(chan struct{}):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *planSyncServer) SpacePull(ctx context.Context, req *spacesyncproto.SpacePullRequest) (*spacesyncproto.SpacePullResponse, error) {
	if err := s.held(ctx, req.GetId()); err != nil {
		return nil, err
	}
	s.mu.Lock()
	payload := s.spaces[req.GetId()]
	s.mu.Unlock()
	if payload == nil {
		return nil, spacesyncproto.ErrSpaceMissing
	}
	return &spacesyncproto.SpacePullResponse{Payload: payload}, nil
}

func (s *planSyncServer) ObjectSyncStream(stream spacesyncproto.DRPCSpaceSync_ObjectSyncStreamStream) error {
	ctx := stream.Context()
	peerId, _ := peer.CtxPeerId(ctx)
	for {
		msg, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if msg.GetSpaceId() == "" || msg.GetObjectId() == "" || len(msg.GetPayload()) == 0 {
			continue
		}
		if !s.auth.IsAllow(ctx, anyauth.Action{SpaceId: msg.GetSpaceId(), Op: "ObjectSyncStream", Perm: authproto.Permission_SyncWrite}) {
			_ = stream.Send(&spacesyncproto.ObjectSyncMessage{
				WriteDenied: &spacesyncproto.WriteDenied{
					SpaceId: msg.GetSpaceId(),
					Perm:    authproto.Permission_SyncWrite,
				},
			})
			continue
		}
		var tsm treechangeproto.TreeSyncMessage
		if err := tsm.UnmarshalVT(msg.GetPayload()); err != nil {
			continue
		}
		if hu := tsm.GetContent().GetHeadUpdate(); hu != nil {
			u := planTreeUpdate{
				spaceId:  msg.GetSpaceId(),
				objectId: msg.GetObjectId(),
				root:     tsm.GetRootChange(),
				heads:    hu.GetHeads(),
				changes:  hu.GetChanges(),
			}
			if !s.upsertTree(u) {
				s.pullTreeFromPeer(ctx, peerId, u)
			}
		}
	}
}

func (s *planSyncServer) ObjectSyncRequestStream(msg *spacesyncproto.ObjectSyncMessage, stream spacesyncproto.DRPCSpaceSync_ObjectSyncRequestStreamStream) error {
	if started := s.pullStarted.Load(); started != nil {
		select {
		case *started <- struct{}{}:
		default:
		}
	}
	if hold := s.holdObjectPull.Load(); hold != nil {
		select {
		case <-*hold:
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
	if err := s.held(stream.Context(), msg.GetObjectId()); err != nil {
		return err
	}
	s.mu.Lock()
	var tr *planTestTree
	if spaceTrees := s.trees[msg.GetSpaceId()]; spaceTrees != nil {
		if orig := spaceTrees[msg.GetObjectId()]; orig != nil {
			tr = &planTestTree{
				root:    orig.root,
				heads:   slices.Clone(orig.heads),
				changes: slices.Clone(orig.changes),
			}
		}
	}
	s.mu.Unlock()
	var tsm treechangeproto.TreeSyncMessage
	if err := tsm.UnmarshalVT(msg.GetPayload()); err != nil {
		return err
	}
	req := tsm.GetContent().GetFullSyncRequest()
	if req == nil {
		return treechangeproto.ErrGetTree
	}
	if tr == nil || tr.root == nil {
		if !req.GetProbe() && len(req.GetHeads()) > 0 && tsm.GetRootChange() != nil &&
			s.auth.IsAllow(stream.Context(), anyauth.Action{SpaceId: msg.GetSpaceId(), Op: "ObjectSyncRequestStream", Perm: authproto.Permission_SyncWrite}) {
			peerId, _ := peer.CtxPeerId(stream.Context())
			s.pullTreeFromPeer(stream.Context(), peerId, planTreeUpdate{
				spaceId:  msg.GetSpaceId(),
				objectId: msg.GetObjectId(),
				root:     tsm.GetRootChange(),
			})
		}
		return treechangeproto.ErrGetTree
	}
	rsp := &treechangeproto.TreeFullSyncResponse{
		Heads:        tr.heads,
		SnapshotPath: []string{tr.root.Id},
	}
	if !req.GetProbe() {
		rsp.Changes = tr.changes
	}
	payload, err := treechangeproto.WrapFullResponse(rsp, tr.root).MarshalVT()
	if err != nil {
		return err
	}
	return stream.Send(&spacesyncproto.ObjectSyncMessage{
		SpaceId:  msg.GetSpaceId(),
		ObjectId: msg.GetObjectId(),
		Payload:  payload,
	})
}

func (s *planSyncServer) HeadSync(ctx context.Context, req *spacesyncproto.HeadSyncRequest) (*spacesyncproto.HeadSyncResponse, error) {
	hasher := ldiff.NewHasher()
	defer ldiff.ReleaseHasher(hasher)

	s.mu.Lock()
	payload := s.spaces[req.GetSpaceId()]
	recs := slices.Clone(s.aclRecords[req.GetSpaceId()])
	var elems []ldiff.Element
	for objId, tr := range s.trees[req.GetSpaceId()] {
		if len(tr.heads) == 0 || (len(tr.heads) == 1 && tr.heads[0] == objId) {
			continue
		}
		heads := slices.Clone(tr.heads)
		slices.Sort(heads)
		elems = append(elems, ldiff.Element{
			Id:   objId,
			Head: hasher.HashId(strings.Join(heads, "")),
		})
	}
	s.mu.Unlock()
	if payload == nil {
		return nil, spacesyncproto.ErrSpaceMissing
	}
	d := ldiff.New(32, 256)
	for _, el := range elems {
		d.Set(el)
	}
	if len(recs) > 0 {
		d.Set(ldiff.Element{
			Id:   recs[0].Id,
			Head: hasher.HashId(recs[len(recs)-1].Id),
		})
	} else if aclId := payload.GetAclPayloadId(); aclId != "" {
		d.Set(ldiff.Element{
			Id:   aclId,
			Head: hasher.HashId(aclId),
		})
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
	var rawRec consensusproto.RawRecord
	if err := rawRec.UnmarshalVT(req.GetPayload()); err != nil {
		return nil, err
	}
	accepted, err := s.acceptRecord(&rawRec)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.aclRecords == nil {
		s.aclRecords = map[string][]*consensusproto.RawRecordWithId{}
	}
	s.aclRecords[req.GetSpaceId()] = append(s.aclRecords[req.GetSpaceId()], accepted)
	s.mu.Unlock()
	return &spacesyncproto.AclAddRecordResponse{
		RecordId: accepted.Id,
		Payload:  accepted.Payload,
	}, nil
}

func (s *planSyncServer) AclGetRecords(_ context.Context, req *spacesyncproto.AclGetRecordsRequest) (*spacesyncproto.AclGetRecordsResponse, error) {
	s.mu.Lock()
	recs := slices.Clone(s.aclRecords[req.GetSpaceId()])
	s.mu.Unlock()
	start := 0
	if head := req.GetAclHead(); head != "" {
		idx := slices.IndexFunc(recs, func(r *consensusproto.RawRecordWithId) bool {
			return r.Id == head
		})
		if idx < 0 {
			start = len(recs)
		} else {
			start = idx + 1
		}
	}
	out := make([][]byte, 0, len(recs)-start)
	for _, r := range recs[start:] {
		raw, err := r.MarshalVT()
		if err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	return &spacesyncproto.AclGetRecordsResponse{Records: out}, nil
}

type planTestNode struct {
	coordinatorproto.DRPCCoordinatorUnimplementedServer
	identityrepoproto.DRPCIdentityRepoUnimplementedServer

	auth                 anyauth.AuthService
	netKey               crypto.PrivKey
	syncSrv              *planSyncServer
	gateDataPut          atomic.Bool
	unimplementedReceipt atomic.Bool
	receiptCalls         atomic.Int64
	revertDeletionCalls  atomic.Int64
	receipt              *coordinatorproto.GetSyncReceiptResponse
	receiptQueue         []*coordinatorproto.GetSyncReceiptResponse
	mu                   sync.Mutex
}

func (n *planTestNode) Name() string { return "test.planNode" }

func (n *planTestNode) Init(a *app.App) error {
	n.auth = a.MustComponent(anyauth.CName).(anyauth.AuthService)
	pl := a.MustComponent(pool.CName).(pool.Pool)
	srv := a.MustComponent(rpcserver.CName).(rpcserver.DRPCServer)
	if err := coordinatorproto.DRPCRegisterCoordinator(srv, n); err != nil {
		return err
	}
	if err := identityrepoproto.DRPCRegisterIdentityRepo(srv, n); err != nil {
		return err
	}
	n.syncSrv = &planSyncServer{
		auth:       n.auth,
		pool:       pl,
		netKey:     n.netKey,
		spaces:     map[string]*spacesyncproto.SpacePayload{},
		aclRecords: map[string][]*consensusproto.RawRecordWithId{},
		trees:      map[string]map[string]*planTestTree{},
	}
	return spacesyncproto.DRPCRegisterSpaceSync(srv, n.syncSrv)
}

func (n *planTestNode) setReceipt(resp *coordinatorproto.GetSyncReceiptResponse) {
	n.mu.Lock()
	n.receiptQueue = nil
	n.receipt = resp
	n.mu.Unlock()
}

func (n *planTestNode) queueReceipts(first *coordinatorproto.GetSyncReceiptResponse, rest ...*coordinatorproto.GetSyncReceiptResponse) {
	n.mu.Lock()
	n.receiptQueue = append([]*coordinatorproto.GetSyncReceiptResponse{first}, rest...)
	if len(rest) > 0 {
		n.receipt = rest[len(rest)-1]
	} else {
		n.receipt = first
	}
	n.mu.Unlock()
}

func (n *planTestNode) GetSyncReceipt(ctx context.Context, req *coordinatorproto.GetSyncReceiptRequest) (*coordinatorproto.GetSyncReceiptResponse, error) {
	if n.unimplementedReceipt.Load() {
		return n.DRPCCoordinatorUnimplementedServer.GetSyncReceipt(ctx, req)
	}
	n.receiptCalls.Add(1)
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.receiptQueue) > 0 {
		resp := n.receiptQueue[0]
		n.receiptQueue = n.receiptQueue[1:]
		return resp, nil
	}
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

func (n *planTestNode) AccountRevertDeletion(context.Context, *coordinatorproto.AccountRevertDeletionRequest) (*coordinatorproto.AccountRevertDeletionResponse, error) {
	n.revertDeletionCalls.Add(1)
	return &coordinatorproto.AccountRevertDeletionResponse{}, nil
}

func (n *planTestNode) DataPut(ctx context.Context, _ *identityrepoproto.DataPutRequest) (*identityrepoproto.Ok, error) {
	if n.gateDataPut.Load() && !n.auth.IsAllow(ctx, anyauth.Action{Op: "DataPut", Perm: authproto.Permission_SyncWrite}) {
		return nil, anyauth.ErrGrantRequired
	}
	return &identityrepoproto.Ok{}, nil
}

func (n *planTestNode) DataPull(context.Context, *identityrepoproto.DataPullRequest) (*identityrepoproto.DataPullResponse, error) {
	return &identityrepoproto.DataPullResponse{}, nil
}

type blockingBodyReader struct {
	entered chan struct{}
	release chan struct{}
	rest    *strings.Reader
	once    sync.Once
}

func (r *blockingBodyReader) Read(p []byte) (int, error) {
	r.once.Do(func() { close(r.entered) })
	<-r.release
	return r.rest.Read(p)
}

func startPlanTestServer(t *testing.T) (d *deps, e *echo.Echo, node *planTestNode) {
	t.Helper()
	return startPlanTestServerWithMode(t, true, false)
}

func startPlanTestServerWithMode(t *testing.T, nodeEnforced, unimplementedReceipt bool) (d *deps, e *echo.Echo, node *planTestNode) {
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
		receipt: &coordinatorproto.GetSyncReceiptResponse{Enforced: nodeEnforced, RetryAfter: 60},
	}
	node.unimplementedReceipt.Store(unimplementedReceipt)
	y := yamux.New()
	a := new(app.App)
	a.Register(&planNodeConfig{nodeConf: nc, auth: anyauth.Config{Enforced: nodeEnforced}}).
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

	if nodeEnforced && !unimplementedReceipt {
		require.Eventually(t, func() bool {
			st := d.sdk.Account().Grants()
			return st.Fetched && st.Enforced && st.PlanRequired
		}, 5*time.Second, 20*time.Millisecond)
	}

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
// file durability status + stats, 409 account.plan_required responses
// across space retry-push and sharing/ACL writes, and local profile persistence.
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
	frames := make(chan client.SSEFrame, 256)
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
	fileFrames := make(chan client.SSEFrame, 256)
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

	// Account profile metadata and avatar routes store changes locally without a sync plan
	// (identityRepo publication and avatar backup wait until a grant arrives).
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
	callsBefore := node.receiptCalls.Load()
	node.queueReceipts(
		&coordinatorproto.GetSyncReceiptResponse{Enforced: true, RetryAfter: 21600},
		&coordinatorproto.GetSyncReceiptResponse{Receipt: fullReceipt, Enforced: true},
	)

	rec = doJSON(t, e, http.MethodPost, "/v1/account/access-code", `{"code":"PLAN-1234"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Eventually(t, func() bool {
		return !d.sdk.Account().Grants().PlanRequired
	}, 20*time.Second, 50*time.Millisecond)
	assert.GreaterOrEqual(t, node.receiptCalls.Load(), callsBefore+2)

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

func TestGrantLapseSurfacesOnSSE(t *testing.T) {
	d, e, node := startPlanTestServer(t)
	srv := httptest.NewServer(e)
	defer srv.Close()
	cl := client.New(strings.TrimPrefix(srv.URL, "http://"), 0)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	frames := make(chan client.SSEFrame, 256)
	go func() {
		_ = cl.StreamSyncStatusAccount(ctx, func(f client.SSEFrame) error {
			select {
			case frames <- f:
			case <-ctx.Done():
			}
			return nil
		})
	}()
	require.Equal(t, "ready", waitFrame(t, frames, 5*time.Second).Event)

	rec := doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"LapseSpace"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var sp api.SpaceInfo
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sp))

	waitState := func(pred func(string) bool, what string) {
		deadline := time.After(15 * time.Second)
		for {
			select {
			case f := <-frames:
				if f.Event != "status" {
					continue
				}
				var st api.SpaceSyncStatusResponse
				require.NoError(t, json.Unmarshal(f.Data, &st))
				if st.SpaceId == sp.Id && pred(st.State) {
					return
				}
			case <-deadline:
				require.FailNow(t, "timed out waiting for sync-status SSE frame: "+what)
			}
		}
	}
	waitState(func(s string) bool { return s == "plan_required" }, "initial plan_required")

	nowUnix := uint64(time.Now().Unix())
	endUnix := nowUnix + 3600
	grantRaw, err := anyauth.IssueReceipt(node.netKey, anyauth.ReceiptParams{
		Account:    d.signKey.GetPublic(),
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
	d.sdk.Account().RefreshGrants()
	waitState(func(s string) bool { return s != "plan_required" }, "grant arrival")

	node.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Enforced: true, RetryAfter: 60})
	d.sdk.Account().RefreshGrants()
	waitState(func(s string) bool { return s == "plan_required" }, "grant lapse")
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

	// Create a space on d1, push d1's tech space and space trees to planSyncServer,
	// then clear grants back to ungranted enforced mode.
	createRec := doJSON(t, e1, http.MethodPost, "/v1/spaces", `{"name":"Restored Without Plan"}`)
	require.Equal(t, http.StatusCreated, createRec.Code, createRec.Body.String())
	var createdSpace api.SpaceInfo
	require.NoError(t, json.Unmarshal(createRec.Body.Bytes(), &createdSpace))

	require.Eventually(t, func() bool {
		_ = d1.sdk.Spaces().SyncSpaceList(context.Background())
		return node.syncSrv.spacesWithNonEmptyTrees() >= 2
	}, 5*time.Second, 50*time.Millisecond)

	node.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Enforced: true, RetryAfter: 60})

	// Restore d1's mnemonic on a brand-new second device d2 with NO firstSync stub, while ungranted.
	// Hold ObjectSyncRequestStream so we verify d2 stays closed while its techspace read is still in flight.
	holdPull := make(chan struct{})
	pullStarted := make(chan struct{}, 1)
	node.syncSrv.holdObjectPull.Store(&holdPull)
	node.syncSrv.pullStarted.Store(&pullStarted)
	defer func() {
		node.syncSrv.holdObjectPull.Store(nil)
		node.syncSrv.pullStarted.Store(nil)
	}()

	d2 := newUnauthorizedDeps(t)
	d2.cfg.Network = config.Network{Nodeconf: netYAML}
	d2.cfg.P2P.Enabled = &off
	d2.cfg.Index.Enabled = false
	e2 := buildEcho(d2)

	rec := doJSON(t, e2, http.MethodPost, "/v1/auth", `{"mnemonic":`+strconv.Quote(created.Mnemonic)+`}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	select {
	case <-pullStarted:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "timed out waiting for d2 to start pulling techspace tree")
	}
	time.Sleep(150 * time.Millisecond)
	require.False(t, authStatusOf(t, e2).Authorized, "login must not open before techspace tree read settles")
	close(holdPull)

	require.Eventually(t, func() bool {
		st := authStatusOf(t, e2)
		return st.Authorized && st.AccountId == created.AccountId
	}, 15*time.Second, 50*time.Millisecond)
	assert.True(t, d2.sdk.Account().Grants().PlanRequired)

	listRec := doJSON(t, e2, http.MethodGet, "/v1/spaces", "")
	require.Equal(t, http.StatusOK, listRec.Code, listRec.Body.String())
	var listed api.SpaceListResponse
	require.NoError(t, json.Unmarshal(listRec.Body.Bytes(), &listed))
	assert.True(t, slices.ContainsFunc(listed.Spaces, func(sp api.SpaceInfo) bool {
		return sp.Id == createdSpace.Id
	}), "restored device must project device 1's space list without a grant")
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
	callsBefore := node.receiptCalls.Load()
	node.queueReceipts(
		&coordinatorproto.GetSyncReceiptResponse{Enforced: true, RetryAfter: 21600},
		&coordinatorproto.GetSyncReceiptResponse{Receipt: grantRaw, Enforced: true},
	)

	rec = doJSON(t, e, http.MethodPost, "/v1/account/access-code", `{"code":"WAIT-PLAN"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Eventually(t, func() bool {
		cur := d.login.Load()
		return cur != nil && !cur.sdk.Account().Grants().PlanRequired
	}, 20*time.Second, 50*time.Millisecond)
	assert.GreaterOrEqual(t, node.receiptCalls.Load(), callsBefore+2)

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

// TestPlanRequired_NeverSurfacedWhenNotEnforced verifies that when a coordinator
// reports Enforced: false, space sync status, login.sync, and file durability
// status never report "plan_required".
func TestPlanRequired_NeverSurfacedWhenNotEnforced(t *testing.T) {
	d, e, _ := startPlanTestServerWithMode(t, false, false)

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

func TestProfileWritesWithoutGrant_StoredLocallyWithout5xx(t *testing.T) {
	d, e, node := startPlanTestServer(t)
	node.gateDataPut.Store(true)

	err := d.sdk.Account().UpdateMetadata(context.Background(), space.AccountMetadata{Name: "Direct"})
	require.ErrorIs(t, err, space.ErrPlanRequired)

	rec := doJSON(t, e, http.MethodPut, "/v1/account/metadata", `{"name":"Zed"}`)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	rec = doJSON(t, e, http.MethodGet, "/v1/account", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var acc api.AccountResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &acc))
	require.NotNil(t, acc.Metadata)
	assert.Equal(t, "Zed", acc.Metadata.Name)

	rec = doRaw(t, e, http.MethodPut, "/v1/account/icon?name=a.png", "image/png", pngBytes)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var meta api.AccountMetadata
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &meta))
	assert.NotEmpty(t, meta.IconCID)

	rec = doRaw(t, e, http.MethodGet, "/v1/account/icon", "", nil)
	require.Equal(t, http.StatusOK, rec.Code)

	rec = doJSON(t, e, http.MethodDelete, "/v1/account/icon", "")
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
}

func TestPreGrantsNetwork_NeverSurfacesPlanRequired(t *testing.T) {
	dPre, ePre, _ := startPlanTestServerWithMode(t, false, true)
	require.Eventually(t, func() bool {
		g := dPre.sdk.Account().Grants()
		return g.Fetched && !g.Enforced && !g.PlanRequired
	}, 5*time.Second, 20*time.Millisecond)

	rec := doJSON(t, ePre, http.MethodPost, "/v1/spaces", `{"name":"PreGrants"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var sp api.SpaceInfo
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sp))

	rec = doJSON(t, ePre, http.MethodPost, "/v1/spaces/"+sp.Id+"/objects", `{"type":"page"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var obj api.ObjectsCreateResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &obj))

	blob := bytes.Repeat([]byte("pre-grants-file-"), 300)
	rec = doRaw(t, ePre, http.MethodPost, "/v1/spaces/"+sp.Id+"/objects/"+obj.ObjectId+"/files?name=o.bin", "application/octet-stream", blob)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var finfo api.FileInfo
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &finfo))

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		r := doJSON(t, ePre, http.MethodGet, "/v1/spaces/"+sp.Id+"/sync-status", "")
		require.Equal(t, http.StatusOK, r.Code, r.Body.String())
		var st api.SpaceSyncStatusResponse
		require.NoError(t, json.Unmarshal(r.Body.Bytes(), &st))
		require.NotEmpty(t, st.State)
		require.NotEqual(t, "plan_required", st.State)

		r = doJSON(t, ePre, http.MethodGet, "/v1/spaces/"+sp.Id+"/files/"+finfo.FileId+"/status", "")
		require.Equal(t, http.StatusOK, r.Code, r.Body.String())
		var fst api.FileStatus
		require.NoError(t, json.Unmarshal(r.Body.Bytes(), &fst))
		require.NotEmpty(t, fst.State)
		require.NotEqual(t, api.FileStatePlanRequired, fst.State)
		time.Sleep(50 * time.Millisecond)
	}

	rec = doJSON(t, ePre, http.MethodPut, "/v1/account/metadata", `{"name":"PreGrantsUser"}`)
	assert.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
}

func TestRedeemAccessCodeWaiting_FallsThroughWhenLoginJustOpened(t *testing.T) {
	d0, _, node := startPlanTestServer(t)
	inviteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"accepted","redemptionId":"red-opened"}`))
	}))
	defer inviteSrv.Close()

	phrase, account := otherMnemonic(t)
	off := false
	d := newUnauthorizedDeps(t)
	d.cfg.Network = config.Network{Nodeconf: d0.cfg.Network.Nodeconf}
	d.cfg.Access.RedeemUrl = inviteSrv.URL
	d.cfg.P2P.Enabled = &off
	d.cfg.Index.Enabled = false
	releaseSync := make(chan struct{})
	d.firstSync = func(ctx context.Context, _ *anysyncsdk.SDK) error {
		select {
		case <-releaseSync:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	e := buildEcho(d)

	rec := doJSON(t, e, http.MethodPost, "/v1/auth", `{"mnemonic":`+strconv.Quote(phrase)+`}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	w := d.login.Load()
	require.NotNil(t, w)
	require.False(t, w.opened.Load())

	nowUnix := uint64(time.Now().Unix())
	endUnix := nowUnix + 3600
	grantRaw, err := anyauth.IssueReceipt(node.netKey, anyauth.ReceiptParams{
		Account:    w.eng.signKey.GetPublic(),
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

	body := &blockingBodyReader{
		entered: make(chan struct{}),
		release: make(chan struct{}),
		rest:    strings.NewReader(`{"code":"JUST-OPENED"}`),
	}
	redeemDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/v1/account/access-code", body)
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rw := httptest.NewRecorder()
		e.ServeHTTP(rw, req)
		redeemDone <- rw
	}()
	select {
	case <-body.entered:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "timed out waiting for access-code handler to enter waiting dispatch")
	}

	// Complete the waiting login through the real awaitLogin -> openEngine path before releasing the body.
	close(releaseSync)
	require.Eventually(t, func() bool {
		st := authStatusOf(t, e)
		return st.Authorized && st.AccountId == account && d.login.Load() == nil
	}, 10*time.Second, 20*time.Millisecond)
	require.True(t, w.opened.Load())

	close(body.release)
	var redeemRec *httptest.ResponseRecorder
	select {
	case redeemRec = <-redeemDone:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "timed out waiting for access-code response")
	}
	require.Equal(t, http.StatusOK, redeemRec.Code, redeemRec.Body.String())
	require.Eventually(t, func() bool {
		return !d.sdk.Account().Grants().PlanRequired
	}, 5*time.Second, 20*time.Millisecond)
}

func TestDeletionRevertWaiting_FallsThroughWhenLoginJustOpened(t *testing.T) {
	d0, _, node := startPlanTestServer(t)
	phrase, account := otherMnemonic(t)
	off := false
	d := newUnauthorizedDeps(t)
	d.cfg.Network = config.Network{Nodeconf: d0.cfg.Network.Nodeconf}
	d.cfg.P2P.Enabled = &off
	d.cfg.Index.Enabled = false
	releaseSync := make(chan struct{})
	d.firstSync = func(ctx context.Context, _ *anysyncsdk.SDK) error {
		select {
		case <-releaseSync:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	e := buildEcho(d)

	rec := doJSON(t, e, http.MethodPost, "/v1/auth", `{"mnemonic":`+strconv.Quote(phrase)+`}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	w := d.login.Load()
	require.NotNil(t, w)
	require.False(t, w.opened.Load())

	close(releaseSync)
	require.Eventually(t, func() bool {
		st := authStatusOf(t, e)
		return st.Authorized && st.AccountId == account && d.login.Load() == nil
	}, 10*time.Second, 20*time.Millisecond)
	require.True(t, w.opened.Load())

	req := httptest.NewRequest(http.MethodDelete, "/v1/account/deletion", nil)
	revRec := httptest.NewRecorder()
	c := echo.New().NewContext(req, revRec)

	require.NoError(t, d.accountDeletionRevertWaiting(c, w))
	require.Equal(t, http.StatusOK, revRec.Code, revRec.Body.String())
	assert.Equal(t, int64(1), node.revertDeletionCalls.Load())
}

func TestRedeemAccessCode_WhileLoginCancelledInFlight_StillReturns200(t *testing.T) {
	d0, _, _ := startPlanTestServer(t)
	phrase, account := otherMnemonic(t)
	off := false
	d := newUnauthorizedDeps(t)
	d.cfg.Network = config.Network{Nodeconf: d0.cfg.Network.Nodeconf}
	d.cfg.P2P.Enabled = &off
	d.cfg.Index.Enabled = false
	d.firstSync = func(ctx context.Context, _ *anysyncsdk.SDK) error {
		<-ctx.Done()
		return ctx.Err()
	}
	e := buildEcho(d)

	inviteSrv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		// Cancel the waiting login while the invite service call is in flight:
		// the accepted response must still be returned as 200 rather than aborted into 503.
		cancelRec := doJSON(t, e, http.MethodDelete, "/v1/auth/login", "")
		assert.Equal(t, http.StatusNoContent, cancelRec.Code, cancelRec.Body.String())
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusAccepted)
		_, _ = rw.Write([]byte(`{"status":"accepted","redemptionId":"red-cancelled-inflight"}`))
	}))
	defer inviteSrv.Close()
	d.cfg.Access.RedeemUrl = inviteSrv.URL

	rec := doJSON(t, e, http.MethodPost, "/v1/auth", `{"mnemonic":`+strconv.Quote(phrase)+`}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	w := d.login.Load()
	require.NotNil(t, w)

	redeemRec := doJSON(t, e, http.MethodPost, "/v1/account/access-code", `{"code":"INFLIGHT-200"}`)
	require.Equal(t, http.StatusOK, redeemRec.Code, redeemRec.Body.String())
	var out api.AccessCodeResponse
	require.NoError(t, json.Unmarshal(redeemRec.Body.Bytes(), &out))
	assert.Equal(t, "accepted", out.Status)
	assert.Equal(t, "red-cancelled-inflight", out.RedemptionId)
	assert.True(t, w.discarded.Load())

	_, err := os.Stat(config.AccountDir(d.root, account))
	assert.ErrorIs(t, err, os.ErrNotExist, "cancelled waiting login dir must remain discarded")
}

func TestRedeemAccessCode_WhileLoginShutdownInFlight_PersistsMarker(t *testing.T) {
	d0, _, _ := startPlanTestServer(t)
	phrase, account := otherMnemonic(t)
	off := false
	d := newUnauthorizedDeps(t)
	d.cfg.Network = config.Network{Nodeconf: d0.cfg.Network.Nodeconf}
	d.cfg.P2P.Enabled = &off
	d.cfg.Index.Enabled = false
	d.firstSync = func(ctx context.Context, _ *anysyncsdk.SDK) error {
		<-ctx.Done()
		return ctx.Err()
	}
	e := buildEcho(d)

	inviteSrv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		// Graceful shutdown tears down the waiting engine (setting eng.done) without
		// discarding its directory: the redeem marker must still be persisted for the next start.
		d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
		assert.Nil(t, d.login.Load())
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusAccepted)
		_, _ = rw.Write([]byte(`{"status":"accepted","redemptionId":"red-shutdown-inflight"}`))
	}))
	defer inviteSrv.Close()
	d.cfg.Access.RedeemUrl = inviteSrv.URL

	rec := doJSON(t, e, http.MethodPost, "/v1/auth", `{"mnemonic":`+strconv.Quote(phrase)+`}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	w := d.login.Load()
	require.NotNil(t, w)

	redeemRec := doJSON(t, e, http.MethodPost, "/v1/account/access-code", `{"code":"SHUTDOWN-200"}`)
	require.Equal(t, http.StatusOK, redeemRec.Code, redeemRec.Body.String())
	assert.True(t, w.eng.done.Load())
	assert.False(t, w.discarded.Load())

	redeemedAt, ok := readAccessCodeRedeem(config.AccountDir(d.root, account))
	require.True(t, ok, "graceful shutdown during in-flight waiting-login redeem must persist access_redeem.json")
	assert.WithinDuration(t, time.Now(), redeemedAt, 10*time.Second)
}

func TestLogin_NeverGrantedAccountWaitsInPlanRequiredUntilRedeem(t *testing.T) {
	d0, _, node := startPlanTestServer(t)
	netYAML := d0.cfg.Network.Nodeconf
	off := false

	d1 := newUnauthorizedDeps(t)
	d1.cfg.Network = config.Network{Nodeconf: netYAML}
	d1.cfg.P2P.Enabled = &off
	d1.cfg.Index.Enabled = false
	e1 := buildEcho(d1)
	created := postAuth(t, e1, `{}`)
	createRec := doJSON(t, e1, http.MethodPost, "/v1/spaces", `{"name":"OnlyOnDevice1"}`)
	require.Equal(t, http.StatusCreated, createRec.Code, createRec.Body.String())

	// Restore on d2 with NO firstSync stub while the tech space is absent on sync nodes and P2P is off:
	// login must stay waiting in login.sync == "plan_required" rather than opening empty.
	d2 := newUnauthorizedDeps(t)
	d2.cfg.Network = config.Network{Nodeconf: netYAML}
	d2.cfg.P2P.Enabled = &off
	d2.cfg.Index.Enabled = false
	e2 := buildEcho(d2)

	rec := doJSON(t, e2, http.MethodPost, "/v1/auth", `{"mnemonic":`+strconv.Quote(created.Mnemonic)+`}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Eventually(t, func() bool {
		st := authStatusOf(t, e2)
		return !st.Authorized && st.Login != nil && st.Login.AccountId == created.AccountId &&
			st.Login.Sync == "plan_required" && st.Login.NetworkPeers >= 1
	}, 10*time.Second, 50*time.Millisecond)

	time.Sleep(1500 * time.Millisecond)
	st := authStatusOf(t, e2)
	require.False(t, st.Authorized, "ungranted mnemonic login with no techspace on node must not open empty")
	require.NotNil(t, st.Login)
	assert.Equal(t, "plan_required", st.Login.Sync)

	// Redeeming an access code during the wait fetches the new grant, pushes d2's techspace, and completes login.
	inviteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"accepted","redemptionId":"red-never-granted"}`))
	}))
	defer inviteSrv.Close()
	d2.cfg.Access.RedeemUrl = inviteSrv.URL

	w := d2.login.Load()
	require.NotNil(t, w)
	nowUnix := uint64(time.Now().Unix())
	grantRaw, err := anyauth.IssueReceipt(node.netKey, anyauth.ReceiptParams{
		Account:    w.eng.signKey.GetPublic(),
		IssuedAt:   nowUnix,
		ValidUntil: nowUnix + 3600,
		Grants: []*authproto.Grant{{
			Perms:      []authproto.Permission{authproto.Permission_SyncWrite},
			ValidUntil: nowUnix + 3600,
			Scope:      &authproto.Grant_AllSpaces{AllSpaces: true},
		}},
	})
	require.NoError(t, err)
	node.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Receipt: grantRaw, Enforced: true})

	rec = doJSON(t, e2, http.MethodPost, "/v1/account/access-code", `{"code":"ACTIVATE"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Eventually(t, func() bool {
		cur := authStatusOf(t, e2)
		return cur.Authorized && cur.AccountId == created.AccountId
	}, 10*time.Second, 50*time.Millisecond)

	listRec := doJSON(t, e2, http.MethodGet, "/v1/spaces", "")
	require.Equal(t, http.StatusOK, listRec.Code, listRec.Body.String())
	var listed api.SpaceListResponse
	require.NoError(t, json.Unmarshal(listRec.Body.Bytes(), &listed))
	assert.Empty(t, listed.Spaces)
}

func TestManualRetry_PicksUpGrantIssuedElsewhere(t *testing.T) {
	t.Run("space sync", func(t *testing.T) {
		d, e, node := startPlanTestServer(t)

		rec := doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"ManualSync"}`)
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
		var sp api.SpaceInfo
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sp))

		nowUnix := uint64(time.Now().Unix())
		grantRaw, err := anyauth.IssueReceipt(node.netKey, anyauth.ReceiptParams{
			Account:    d.signKey.GetPublic(),
			IssuedAt:   nowUnix,
			ValidUntil: nowUnix + 3600,
			Grants: []*authproto.Grant{{
				Perms:      []authproto.Permission{authproto.Permission_SyncWrite, authproto.Permission_FileWrite},
				ValidUntil: nowUnix + 3600,
				Scope:      &authproto.Grant_AllSpaces{AllSpaces: true},
			}},
		})
		require.NoError(t, err)
		node.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Receipt: grantRaw, Enforced: true})
		time.Sleep(100 * time.Millisecond)
		require.True(t, d.sdk.Account().Grants().PlanRequired)

		rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/sync", "")
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		require.Eventually(t, func() bool {
			return !d.sdk.Account().Grants().PlanRequired
		}, 5*time.Second, 20*time.Millisecond)
	})

	t.Run("file retry", func(t *testing.T) {
		d, e, node := startPlanTestServer(t)

		rec := doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"ManualFileRetry"}`)
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
		var sp api.SpaceInfo
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sp))

		rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/objects", `{"type":"page"}`)
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
		var obj api.ObjectsCreateResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &obj))

		rec = doRaw(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/objects/"+obj.ObjectId+"/files?name=o.bin", "application/octet-stream", bytes.Repeat([]byte("elsewhere-"), 600))
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
		var finfo api.FileInfo
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &finfo))

		require.Eventually(t, func() bool {
			r := doJSON(t, e, http.MethodGet, "/v1/spaces/"+sp.Id+"/files/"+finfo.FileId+"/status", "")
			if r.Code != http.StatusOK {
				return false
			}
			var fst api.FileStatus
			return json.Unmarshal(r.Body.Bytes(), &fst) == nil && fst.State == api.FileStatePlanRequired
		}, 5*time.Second, 20*time.Millisecond)

		nowUnix := uint64(time.Now().Unix())
		grantRaw, err := anyauth.IssueReceipt(node.netKey, anyauth.ReceiptParams{
			Account:    d.signKey.GetPublic(),
			IssuedAt:   nowUnix,
			ValidUntil: nowUnix + 3600,
			Grants: []*authproto.Grant{{
				Perms:      []authproto.Permission{authproto.Permission_SyncWrite, authproto.Permission_FileWrite},
				ValidUntil: nowUnix + 3600,
				Scope:      &authproto.Grant_AllSpaces{AllSpaces: true},
			}},
		})
		require.NoError(t, err)
		node.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Receipt: grantRaw, Enforced: true})
		time.Sleep(100 * time.Millisecond)
		require.True(t, d.sdk.Account().Grants().PlanRequired)

		rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/files/"+finfo.FileId+"/retry", "")
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		require.Eventually(t, func() bool {
			r := doJSON(t, e, http.MethodGet, "/v1/spaces/"+sp.Id+"/files/"+finfo.FileId+"/status", "")
			if r.Code != http.StatusOK {
				return false
			}
			var fst api.FileStatus
			return !d.sdk.Account().Grants().PlanRequired &&
				json.Unmarshal(r.Body.Bytes(), &fst) == nil &&
				fst.State != "" &&
				fst.State != api.FileStatePlanRequired
		}, 5*time.Second, 20*time.Millisecond)
	})
}

func TestWaitingLogin_CancelledThenAccountBOpens_NeverFallsThroughToB(t *testing.T) {
	d0, _, node := startPlanTestServer(t)
	inviteSrv, seen := fakeInviteService(t, map[string]struct {
		status int
		body   string
	}{
		"CODE-FOR-A": {http.StatusAccepted, `{"status":"accepted","redemptionId":"r-a"}`},
	})

	phraseA, accountA := otherMnemonic(t)
	off := false
	d := newUnauthorizedDeps(t)
	d.cfg.Network = config.Network{Nodeconf: d0.cfg.Network.Nodeconf}
	d.cfg.Access.RedeemUrl = inviteSrv.URL
	d.cfg.P2P.Enabled = &off
	d.cfg.Index.Enabled = false
	d.firstSync = func(ctx context.Context, _ *anysyncsdk.SDK) error {
		<-ctx.Done()
		return ctx.Err()
	}
	e := buildEcho(d)

	rec := doJSON(t, e, http.MethodPost, "/v1/auth", `{"mnemonic":`+strconv.Quote(phraseA)+`}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	wA := d.login.Load()
	require.NotNil(t, wA)
	require.Equal(t, accountA, wA.eng.account)

	body := &blockingBodyReader{
		entered: make(chan struct{}),
		release: make(chan struct{}),
		rest:    strings.NewReader(`{"code":"CODE-FOR-A"}`),
	}
	redeemDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/v1/account/access-code", body)
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		redeemDone <- w
	}()

	select {
	case <-body.entered:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "timed out waiting for access-code handler to read slow body")
	}

	// Cancel login A and open account B while A's access-code request body is still arriving.
	recCancel := doJSON(t, e, http.MethodDelete, "/v1/auth/login", "")
	require.Equal(t, http.StatusNoContent, recCancel.Code, recCancel.Body.String())

	createdB := postAuth(t, e, `{}`)
	require.NotEqual(t, accountA, createdB.AccountId)
	require.True(t, authStatusOf(t, e).Authorized)
	require.Equal(t, createdB.AccountId, authStatusOf(t, e).AccountId)

	close(body.release)
	var redeemRec *httptest.ResponseRecorder
	select {
	case redeemRec = <-redeemDone:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "timed out waiting for access-code response")
	}
	require.Equal(t, http.StatusServiceUnavailable, redeemRec.Code, redeemRec.Body.String())
	assert.Equal(t, "server.unavailable", errCode(t, redeemRec.Body.Bytes()))
	assert.Empty(t, *seen, "account B must never redeem login A's access code")

	// Deletion revert dispatched on wA must likewise refuse with 503 rather than falling through to B.
	revReq := httptest.NewRequest(http.MethodDelete, "/v1/account/deletion", nil)
	revRec := httptest.NewRecorder()
	c := echo.New().NewContext(revReq, revRec)
	require.NoError(t, d.accountDeletionRevertWaiting(c, wA))
	require.Equal(t, http.StatusServiceUnavailable, revRec.Code, revRec.Body.String())
	assert.Equal(t, "server.unavailable", errCode(t, revRec.Body.Bytes()))
	assert.Zero(t, node.revertDeletionCalls.Load())
}

func TestRedeemAccessCode_PersistsExpectGrantsAcrossRestart(t *testing.T) {
	d0, _, node := startPlanTestServer(t)
	inviteSrv, _ := fakeInviteService(t, map[string]struct {
		status int
		body   string
	}{
		"RESTART-CODE": {http.StatusAccepted, `{"status":"accepted","redemptionId":"r-restart"}`},
	})

	off := false
	d1 := newUnauthorizedDeps(t)
	d1.cfg.Network = config.Network{Nodeconf: d0.cfg.Network.Nodeconf}
	d1.cfg.Access.RedeemUrl = inviteSrv.URL
	d1.cfg.P2P.Enabled = &off
	d1.cfg.Index.Enabled = false
	d1.cfg.Mode = config.ModeManaged
	d1.controlToken = "tok"
	tok := map[string]string{api.ControlTokenHeader: "tok"}
	e1 := buildEcho(d1)

	rec := doJSONH(t, e1, http.MethodPost, "/v1/auth", `{}`, tok)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var created api.AuthResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	require.NotEmpty(t, created.Mnemonic)

	require.Eventually(t, func() bool {
		st := d1.sdk.Account().Grants()
		return st.Fetched && st.Enforced && st.PlanRequired
	}, 5*time.Second, 20*time.Millisecond)

	node.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Enforced: true, RetryAfter: 21600})
	rec = doJSON(t, e1, http.MethodPost, "/v1/account/access-code", `{"code":"RESTART-CODE"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	accountDir := config.AccountDir(d1.root, created.AccountId)
	_, err := os.Stat(accessRedeemPath(accountDir))
	require.NoError(t, err)

	accountPub := d1.signKey.GetPublic()

	// Log out before async grant provisioning finishes.
	rec = doJSONH(t, e1, http.MethodDelete, "/v1/auth", "", tok)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	// Queue empty receipts (6h RetryAfter) for BOTH the startup fetch and any immediate
	// forced fetch so replacing ExpectGrants() with RefreshGrants() would stall for 6h;
	// only ExpectGrants()'s timed poll reaches the third fetch and picks up the grant.
	nowUnix := uint64(time.Now().Unix())
	grantRaw, err := anyauth.IssueReceipt(node.netKey, anyauth.ReceiptParams{
		Account:    accountPub,
		IssuedAt:   nowUnix,
		ValidUntil: nowUnix + 3600,
		Grants: []*authproto.Grant{{
			Perms:      []authproto.Permission{authproto.Permission_SyncWrite, authproto.Permission_FileWrite},
			ValidUntil: nowUnix + 3600,
			Scope:      &authproto.Grant_AllSpaces{AllSpaces: true},
		}},
	})
	require.NoError(t, err)
	callsBefore := node.receiptCalls.Load()
	node.queueReceipts(
		&coordinatorproto.GetSyncReceiptResponse{Enforced: true, RetryAfter: 21600},
		&coordinatorproto.GetSyncReceiptResponse{Enforced: true, RetryAfter: 21600},
		&coordinatorproto.GetSyncReceiptResponse{Receipt: grantRaw, Enforced: true},
	)

	d2 := newUnauthorizedDeps(t)
	d2.root = d1.root
	d2.cfg.DataDir = d1.root
	d2.cfg.Network = config.Network{Nodeconf: d0.cfg.Network.Nodeconf}
	d2.cfg.Access.RedeemUrl = inviteSrv.URL
	d2.cfg.P2P.Enabled = &off
	d2.cfg.Index.Enabled = false
	d2.cfg.Mode = config.ModeManaged
	d2.controlToken = "tok"
	e2 := buildEcho(d2)
	t.Cleanup(func() {
		d2.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
	})

	rec = doJSONH(t, e2, http.MethodPost, "/v1/auth", `{"mnemonic":`+strconv.Quote(created.Mnemonic)+`}`, tok)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Eventually(t, func() bool {
		return d2.sdk != nil && !d2.sdk.Account().Grants().PlanRequired
	}, 35*time.Second, 50*time.Millisecond)
	assert.GreaterOrEqual(t, node.receiptCalls.Load(), callsBefore+3)
	_, err = os.Stat(accessRedeemPath(accountDir))
	assert.NoError(t, err, "active redeem marker within expectGrantsWindow remains during active session")

	// Once an enforcing coordinator's receipt already covers both SyncWrite and FileWrite,
	// a subsequent engine open prunes access_redeem.json and skips ExpectGrants().
	resumePendingAccessRedeem(d2.eng, time.Now())
	_, err = os.Stat(accessRedeemPath(accountDir))
	assert.ErrorIs(t, err, os.ErrNotExist)

	// A redeem record older than expectGrantsWindow is also pruned on open.
	expiredDir := t.TempDir()
	now := time.Now()
	recordAccessCodeRedeem(expiredDir, now.Add(-expectGrantsWindow))
	resumePendingAccessRedeem(&engine{dir: expiredDir, sdk: d2.sdk}, now)
	_, err = os.Stat(accessRedeemPath(expiredDir))
	assert.ErrorIs(t, err, os.ErrNotExist)

	t.Run("canary non-enforcing coordinator", func(t *testing.T) {
		dc0, _, canaryNode := startPlanTestServer(t)
		canaryNode.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Enforced: false, RetryAfter: 21600})
		canaryInviteSrv, _ := fakeInviteService(t, map[string]struct {
			status int
			body   string
		}{
			"CANARY-RESTART": {http.StatusAccepted, `{"status":"accepted","redemptionId":"r-canary"}`},
		})

		dc1 := newUnauthorizedDeps(t)
		dc1.cfg.Network = config.Network{Nodeconf: dc0.cfg.Network.Nodeconf}
		dc1.cfg.Access.RedeemUrl = canaryInviteSrv.URL
		dc1.cfg.P2P.Enabled = &off
		dc1.cfg.Index.Enabled = false
		dc1.cfg.Mode = config.ModeManaged
		dc1.controlToken = "tok"
		ec1 := buildEcho(dc1)

		rec := doJSONH(t, ec1, http.MethodPost, "/v1/auth", `{}`, tok)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var canaryAcc api.AuthResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &canaryAcc))

		require.Eventually(t, func() bool {
			g := dc1.sdk.Account().Grants()
			return g.Fetched && !g.Enforced && !g.PlanRequired
		}, 5*time.Second, 20*time.Millisecond)

		spRec := doJSON(t, ec1, http.MethodPost, "/v1/spaces", `{"name":"CanaryRestartSpace"}`)
		require.Equal(t, http.StatusCreated, spRec.Code, spRec.Body.String())
		var sp api.SpaceInfo
		require.NoError(t, json.Unmarshal(spRec.Body.Bytes(), &sp))

		require.Eventually(t, func() bool {
			return !dc1.sdk.Account().CanWrite(space.GrantPermSyncWrite, sp.Id)
		}, 10*time.Second, 50*time.Millisecond)
		require.False(t, dc1.sdk.Account().Grants().Enforced)

		rec = doJSON(t, ec1, http.MethodPost, "/v1/account/access-code", `{"code":"CANARY-RESTART"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		canaryDir := config.AccountDir(dc1.root, canaryAcc.AccountId)
		_, err := os.Stat(accessRedeemPath(canaryDir))
		require.NoError(t, err)
		canaryPub := dc1.signKey.GetPublic()

		rec = doJSONH(t, ec1, http.MethodDelete, "/v1/auth", "", tok)
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

		canaryNow := uint64(time.Now().Unix())
		canaryGrant, err := anyauth.IssueReceipt(canaryNode.netKey, anyauth.ReceiptParams{
			Account:    canaryPub,
			IssuedAt:   canaryNow,
			ValidUntil: canaryNow + 3600,
			Grants: []*authproto.Grant{{
				Perms:      []authproto.Permission{authproto.Permission_SyncWrite, authproto.Permission_FileWrite},
				ValidUntil: canaryNow + 3600,
				Scope:      &authproto.Grant_AllSpaces{AllSpaces: true},
			}},
		})
		require.NoError(t, err)
		canaryCallsBefore := canaryNode.receiptCalls.Load()
		canaryNode.queueReceipts(
			&coordinatorproto.GetSyncReceiptResponse{Enforced: false, RetryAfter: 21600},
			&coordinatorproto.GetSyncReceiptResponse{Enforced: false, RetryAfter: 21600},
			&coordinatorproto.GetSyncReceiptResponse{Receipt: canaryGrant, Enforced: false},
		)

		dc2 := newUnauthorizedDeps(t)
		dc2.root = dc1.root
		dc2.cfg.DataDir = dc1.root
		dc2.cfg.Network = config.Network{Nodeconf: dc0.cfg.Network.Nodeconf}
		dc2.cfg.Access.RedeemUrl = canaryInviteSrv.URL
		dc2.cfg.P2P.Enabled = &off
		dc2.cfg.Index.Enabled = false
		dc2.cfg.Mode = config.ModeManaged
		dc2.controlToken = "tok"
		ec2 := buildEcho(dc2)
		t.Cleanup(func() {
			dc2.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
		})

		rec = doJSONH(t, ec2, http.MethodPost, "/v1/auth", `{"mnemonic":`+strconv.Quote(canaryAcc.Mnemonic)+`}`, tok)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		// Marker must NOT be deleted when coordinator Enforced is false, and ExpectGrants() must poll.
		_, err = os.Stat(accessRedeemPath(canaryDir))
		require.NoError(t, err)

		require.Eventually(t, func() bool {
			return canaryNode.receiptCalls.Load() >= canaryCallsBefore+3 &&
				dc2.sdk != nil &&
				dc2.sdk.Account().CanWrite(space.GrantPermSyncWrite, sp.Id)
		}, 35*time.Second, 50*time.Millisecond)
	})
}

func TestManualSync_CanarySpaceDeniedWhileCoordinatorNotEnforcing(t *testing.T) {
	// Node auth is enforcing (canary node), while coordinator initially reports Enforced: false.
	d, e, node := startPlanTestServer(t)
	node.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Enforced: false, RetryAfter: 21600})
	d.sdk.Account().RefreshGrants()
	require.Eventually(t, func() bool {
		g := d.sdk.Account().Grants()
		return g.Fetched && !g.Enforced && !g.PlanRequired
	}, 5*time.Second, 20*time.Millisecond)

	rec := doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"CanaryDenied"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var sp api.SpaceInfo
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sp))

	require.Eventually(t, func() bool {
		return !d.sdk.Account().CanWrite(space.GrantPermSyncWrite, sp.Id)
	}, 10*time.Second, 50*time.Millisecond)
	require.False(t, d.sdk.Account().Grants().PlanRequired, "global PlanRequired remains false while coordinator is non-enforcing")

	nowUnix := uint64(time.Now().Unix())
	grantRaw, err := anyauth.IssueReceipt(node.netKey, anyauth.ReceiptParams{
		Account:    d.signKey.GetPublic(),
		IssuedAt:   nowUnix,
		ValidUntil: nowUnix + 3600,
		Grants: []*authproto.Grant{{
			Perms:      []authproto.Permission{authproto.Permission_SyncWrite},
			ValidUntil: nowUnix + 3600,
			Scope:      &authproto.Grant_AllSpaces{AllSpaces: true},
		}},
	})
	require.NoError(t, err)
	node.setReceipt(&coordinatorproto.GetSyncReceiptResponse{Receipt: grantRaw, Enforced: true})
	time.Sleep(100 * time.Millisecond)
	require.False(t, d.sdk.Account().CanWrite(space.GrantPermSyncWrite, sp.Id))

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/sync", "")
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Greater(t, d.lastManualGrantRefresh.Load(), int64(0))

	require.Eventually(t, func() bool {
		return d.sdk.Account().CanWrite(space.GrantPermSyncWrite, sp.Id)
	}, 5*time.Second, 20*time.Millisecond)
}
