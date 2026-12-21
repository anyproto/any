package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
)

// TestE2E_MultipeerRejoinDeleted deletes a joined space and joins it again
// with a valid invite: without the owner while the account is still a
// member, with a new request once the owner removed it. An event stream
// that stays open goes on after each re-join. The owner cannot join the
// space it deleted.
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

	// An event stream of the space stays open through every delete.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	frames, errc := openSSE(ctx, t, http.MethodGet,
		joiner.base+"/v1/events/subscribe?scope=space&spaceId="+sp.Id+"&type=test.*", "")
	waitSSE(t, frames, errc, "ready", 15*time.Second)
	awaitEvent := func(seq int) {
		t.Helper()
		event := fmt.Sprintf(`{"type":"test.ping","scope":"space","spaceId":%q,"data":{"seq":%d}}`, sp.Id, seq)
		require.True(t, pollUntil(60*time.Second, func() bool {
			mustStatus(t, http.MethodPost, owner.base+"/v1/events", event, http.StatusOK)
			for {
				select {
				case f, ok := <-frames:
					require.True(t, ok, "the event stream ended")
					if f.Event == "event" && strings.Contains(string(f.Data), fmt.Sprintf(`"seq":%d`, seq)) {
						return true
					}
				case <-time.After(500 * time.Millisecond):
					return false
				}
			}
		}), "the owner's event %d never arrived", seq)
	}
	awaitEvent(1)

	// Still a member: no request reaches the owner.
	deleteJoined()
	body, err := json.Marshal(api.SpaceJoinRequest{InviteToken: minted.InviteToken})
	require.NoError(t, err)
	var joined api.SpaceInfo
	mustJSON(t, http.MethodPost, joiner.base+"/v1/spaces/join", string(body), http.StatusAccepted, &joined)
	assert.Equal(t, sp.Id, joined.Id)
	awaitMember()
	awaitEvent(2)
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
	awaitEvent(3)

	// The owner's delete is final for the owner.
	mustStatus(t, http.MethodDelete, owner.base+"/v1/spaces/"+sp.Id, "", http.StatusNoContent)
	resp, raw := doRequest(t, http.MethodPost, owner.base+"/v1/spaces/join", string(body))
	require.Equal(t, http.StatusConflict, resp.StatusCode, "%s", raw)
	assert.Contains(t, []string{"space.deleted", "acl.space_deleted"}, errorCode(t, raw))
}
