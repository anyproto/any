package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/anyproto/any-sync-sdk/space"
	"github.com/anyproto/any-sync/util/crypto"

	"github.com/anyproto/any/internal/api"
)

// TestE2E_MultipeerInviteRefusals: a join with an invite the owner
// revoked is 410 invite.revoked and posts no request. A guest token
// over a pending member request answers with the joining row, and any
// token from an active member is 409 space.already_member. A space
// holds one request-to-join invite, so an admin's mint is 409
// invite.duplicate while the owner's exists. The admin revokes it and
// mints its own: the ACL lets an admin do both, and only the owner's
// mint asks the coordinator to make the space shareable.
func TestE2E_MultipeerInviteRefusals(t *testing.T) {
	if _, err := os.Stat(stagingFixture); err != nil {
		t.Skipf("staging fixture not present at %s: %v", stagingFixture, err)
	}
	if testing.Short() {
		t.Skip("multipeer test takes ~60s; rerun without -short")
	}

	bin := buildBinary(t)
	owner := startPeer(t, bin, "owner")
	defer owner.stop(t)
	joiner := startPeer(t, bin, "joiner")
	defer joiner.stop(t)

	var sp api.SpaceInfo
	mustJSON(t, http.MethodPost, owner.base+"/v1/spaces",
		`{"name":"invite-refusals"}`, http.StatusCreated, &sp)

	var minted api.InviteCreateResponse
	mustJSON(t, http.MethodPost, owner.base+"/v1/spaces/"+sp.Id+"/invites",
		"", http.StatusCreated, &minted)
	var invs api.InvitesListResponse
	mustJSON(t, http.MethodGet, owner.base+"/v1/spaces/"+sp.Id+"/invites",
		"", http.StatusOK, &invs)
	if len(invs.Invites) != 1 {
		t.Fatalf("invites = %+v, want one", invs.Invites)
	}
	mustStatus(t, http.MethodDelete,
		owner.base+"/v1/spaces/"+sp.Id+"/invites/"+invs.Invites[0].RecordId,
		"", http.StatusNoContent)

	// A node that has not applied the revoke yet builds the request,
	// and consensus then refuses it: a 500 that posts nothing. Retry
	// until the joiner reads an ACL with the revoke.
	body, _ := json.Marshal(api.SpaceJoinRequest{InviteToken: minted.InviteToken})
	var (
		status int
		raw    []byte
	)
	pollUntil(30*time.Second, func() bool {
		resp, b := doRequest(t, http.MethodPost, joiner.base+"/v1/spaces/join", string(body))
		status, raw = resp.StatusCode, b
		return status != http.StatusInternalServerError
	})
	if status != http.StatusGone {
		t.Fatalf("join with a revoked invite: %d %s, want 410", status, raw)
	}
	var env api.ErrorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode error envelope: %v (%s)", err, raw)
	}
	if env.Error.Code != "invite.revoked" {
		t.Fatalf("join with a revoked invite: code = %q, want invite.revoked (%+v)", env.Error.Code, env.Error)
	}
	if env.Error.Details["spaceId"] != sp.Id {
		t.Errorf("details.spaceId = %v, want %s", env.Error.Details["spaceId"], sp.Id)
	}

	// The refused join posted nothing: the owner sees no request.
	if pollUntil(15*time.Second, func() bool {
		var resp api.JoinRequestsResponse
		mustJSON(t, http.MethodGet, owner.base+"/v1/spaces/"+sp.Id+"/members/requests",
			"", http.StatusOK, &resp)
		return len(resp.Requests) > 0
	}) {
		t.Fatalf("owner saw a join request from a revoked invite")
	}

	// A guest token over a pending member request answers with the
	// joining row; once the account is a member it is refused.
	req := awaitJoinRequest(t, owner, joiner, sp.Id)
	guestKey, _, err := crypto.GenerateRandomEd25519KeyPair()
	if err != nil {
		t.Fatalf("guest key: %v", err)
	}
	guestToken, err := space.EncodeInvite(space.Invite{SpaceId: sp.Id, InviteKey: guestKey, Kind: space.InviteKindGuest})
	if err != nil {
		t.Fatalf("guest token: %v", err)
	}
	guestBody, _ := json.Marshal(api.SpaceJoinRequest{InviteToken: guestToken})
	var pending api.SpaceInfo
	mustJSON(t, http.MethodPost, joiner.base+"/v1/spaces/join", string(guestBody), http.StatusAccepted, &pending)
	if pending.Id != sp.Id || pending.Status != api.SpaceStatusJoining {
		t.Fatalf("guest token over a pending request: %+v, want %s joining", pending, sp.Id)
	}
	acceptJoin(t, owner, joiner, sp.Id, req, api.SpacePermissionAdmin)
	if code := mustErrorCode(t, http.MethodPost, joiner.base+"/v1/spaces/join",
		string(guestBody), http.StatusConflict); code != "space.already_member" {
		t.Fatalf("guest token from a member: code = %q, want space.already_member", code)
	}

	mustJSON(t, http.MethodGet, owner.base+"/v1/spaces/"+sp.Id+"/invites",
		"", http.StatusOK, &invs)
	if len(invs.Invites) != 1 || invs.Invites[0].InviteToken == "" {
		t.Fatalf("invites = %+v, want one with a token", invs.Invites)
	}
	body, _ = json.Marshal(api.SpaceJoinRequest{InviteToken: invs.Invites[0].InviteToken})
	resp, raw := doRequest(t, http.MethodPost, joiner.base+"/v1/spaces/join", string(body))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("join by an active member: %d %s, want 409", resp.StatusCode, raw)
	}
	env = api.ErrorEnvelope{}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode error envelope: %v (%s)", err, raw)
	}
	if env.Error.Code != "space.already_member" || env.Error.Details["spaceId"] != sp.Id {
		t.Fatalf("join by an active member: %+v, want space.already_member for %s", env.Error, sp.Id)
	}

	// The join left the owner's invite in place.
	require.Equal(t, "invite.duplicate", mustErrorCode(t, http.MethodPost,
		joiner.base+"/v1/spaces/"+sp.Id+"/invites", "", http.StatusConflict),
		"admin invite create beside the owner's invite")

	mustStatus(t, http.MethodDelete, joiner.base+"/v1/spaces/"+sp.Id+"/invites",
		"", http.StatusNoContent)
	require.Equal(t, "space.already_member", mustErrorCode(t, http.MethodPost,
		joiner.base+"/v1/spaces/join", string(body), http.StatusConflict),
		"join by an active member with a revoked invite")

	var byAdmin api.InviteCreateResponse
	mustJSON(t, http.MethodPost, joiner.base+"/v1/spaces/"+sp.Id+"/invites",
		"", http.StatusCreated, &byAdmin)
	require.Equal(t, sp.Id, byAdmin.SpaceId, "admin invite create after the revoke")
	require.NotEmpty(t, byAdmin.InviteToken, "admin invite create after the revoke")
}
