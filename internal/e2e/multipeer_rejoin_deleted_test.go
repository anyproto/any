package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
)

// TestE2E_MultipeerRejoinDeleted deletes a joined space and joins it again
// with a valid invite: without the owner while the account is still a
// member, with a new request once the owner removed it. The owner cannot
// join the space it deleted.
func TestE2E_MultipeerRejoinDeleted(t *testing.T) {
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
		`{"name":"rejoin-deleted"}`, http.StatusCreated, &sp)
	var minted api.InviteCreateResponse
	mustJSON(t, http.MethodPost, owner.base+"/v1/spaces/"+sp.Id+"/invites",
		"", http.StatusCreated, &minted)

	accept := func(req api.JoinRequest) {
		t.Helper()
		body, err := json.Marshal(api.ACLAcceptRequest{
			RequestRecordId: req.RecordId,
			Permission:      api.SpacePermissionWriter,
		})
		require.NoError(t, err)
		mustStatus(t, http.MethodPost, owner.base+"/v1/spaces/"+sp.Id+"/acl/accept",
			string(body), http.StatusNoContent)
	}
	var me api.Member
	awaitMember := func() {
		t.Helper()
		require.True(t, pollUntil(90*time.Second, func() bool {
			resp, raw := doRequest(t, http.MethodGet, joiner.base+"/v1/spaces/"+sp.Id+"/members/me", "")
			if resp.StatusCode != http.StatusOK {
				return false
			}
			require.NoError(t, json.Unmarshal(raw, &me))
			return me.Status == api.MemberStatusActive
		}), "the joiner never became a member")
	}
	deleteJoined := func() {
		t.Helper()
		mustStatus(t, http.MethodDelete, joiner.base+"/v1/spaces/"+sp.Id, "", http.StatusNoContent)
		var row api.SpaceInfo
		mustJSON(t, http.MethodGet, joiner.base+"/v1/spaces/"+sp.Id, "", http.StatusOK, &row)
		require.Equal(t, api.SpaceStatusDeleted, row.Status)
	}

	accept(requestJoin(t, owner, joiner, sp.Id, minted.InviteToken))
	awaitMember()

	// Still a member: no request reaches the owner.
	deleteJoined()
	body, err := json.Marshal(api.SpaceJoinRequest{InviteToken: minted.InviteToken})
	require.NoError(t, err)
	var joined api.SpaceInfo
	mustJSON(t, http.MethodPost, joiner.base+"/v1/spaces/join", string(body), http.StatusAccepted, &joined)
	assert.Equal(t, sp.Id, joined.Id)
	awaitMember()
	var reqs api.JoinRequestsResponse
	mustJSON(t, http.MethodGet, owner.base+"/v1/spaces/"+sp.Id+"/members/requests", "", http.StatusOK, &reqs)
	assert.Empty(t, reqs.Requests)

	// Removed by the owner: the same call asks again.
	deleteJoined()
	removal, err := json.Marshal(api.ACLRemoveRequest{Identities: []string{me.Identity}})
	require.NoError(t, err)
	mustStatus(t, http.MethodPost, owner.base+"/v1/spaces/"+sp.Id+"/acl/remove", string(removal), http.StatusNoContent)
	accept(requestJoin(t, owner, joiner, sp.Id, minted.InviteToken))
	awaitMember()

	// The owner's delete is final for the owner.
	mustStatus(t, http.MethodDelete, owner.base+"/v1/spaces/"+sp.Id, "", http.StatusNoContent)
	resp, raw := doRequest(t, http.MethodPost, owner.base+"/v1/spaces/join", string(body))
	require.Equal(t, http.StatusConflict, resp.StatusCode, "%s", raw)
	assert.Contains(t, []string{"space.deleted", "acl.space_deleted"}, errorCode(t, raw))
}
