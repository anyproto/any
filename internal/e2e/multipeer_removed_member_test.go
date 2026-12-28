package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
)

// listedSpace reads p's row of spaceId from GET /v1/spaces?status=all.
func listedSpace(t *testing.T, p *peer, spaceId string) (api.SpaceInfo, bool) {
	t.Helper()
	var list api.SpaceListResponse
	mustJSON(t, http.MethodGet, p.base+"/v1/spaces?status=all", "", http.StatusOK, &list)
	for _, si := range list.Spaces {
		if si.Id == spaceId {
			return si, true
		}
	}
	return api.SpaceInfo{}, false
}

// waitListedStatus waits until p's list reads spaceId with status.
func waitListedStatus(t *testing.T, p *peer, spaceId, status string) {
	t.Helper()
	require.True(t, pollUntil(2*time.Minute, func() bool {
		si, ok := listedSpace(t, p, spaceId)
		return ok && si.Status == status
	}), "%s: space %s never listed as %s", p.name, spaceId, status)
}

// TestE2E_MultipeerRemovedMember: an account removed before it accepts
// its invite gets no space, and its server does not keep trying to read
// one. A member that is removed loses the space, and added again reads
// what was written before and during its absence and writes again.
func TestE2E_MultipeerRemovedMember(t *testing.T) {
	if _, err := os.Stat(stagingFixture); err != nil {
		t.Skipf("staging fixture not present at %s: %v", stagingFixture, err)
	}
	if testing.Short() {
		t.Skip("multipeer test takes ~2min; rerun without -short")
	}
	bin := buildBinary(t)
	owner := startPeer(t, bin, "owner")
	defer owner.stop(t)

	t.Run("removed before the accept", func(t *testing.T) {
		member := startPeer(t, bin, "late")
		defer member.stop(t)
		var sp api.SpaceInfo
		mustJSON(t, http.MethodPost, owner.base+"/v1/spaces", `{"name":"removed-early"}`, http.StatusCreated, &sp)
		createType(t, owner.base, sp.Id, "Before")
		addToSpace(t, owner, sp.Id, api.SpacePermissionWriter, member)
		waitListedStatus(t, member, sp.Id, api.SpaceStatusInvitePending)
		mustStatus(t, http.MethodPost, owner.base+"/v1/spaces/"+sp.Id+"/acl/remove",
			removeBody(accountId(t, member.base)), http.StatusNoContent)
		createType(t, owner.base, sp.Id, "After")

		wantError(t, member, http.MethodPost, "/v1/spaces/"+sp.Id+"/invite/accept", "",
			http.StatusConflict, "space.not_a_member")
		waitListedStatus(t, member, sp.Id, api.SpaceStatusDeleted)
		wantError(t, member, http.MethodGet, "/v1/spaces/"+sp.Id+"/types", "", http.StatusConflict, "space.deleted")

		// The server is left alone for a while: nothing reads the space.
		time.Sleep(20 * time.Second)
		si, ok := listedSpace(t, member, sp.Id)
		require.True(t, ok)
		assert.Equal(t, api.SpaceStatusDeleted, si.Status)
		log := member.srv.output()
		assert.Zero(t, strings.Count(log, "advance failed, retrying"), "the indexer retries nothing")
		assert.Zero(t, strings.Count(log, "no read key"), "nothing meets a missing read key")
	})

	t.Run("removed and added again", func(t *testing.T) {
		member := startPeer(t, bin, "member")
		defer member.stop(t)
		var sp api.SpaceInfo
		mustJSON(t, http.MethodPost, owner.base+"/v1/spaces", `{"name":"removed-late"}`, http.StatusCreated, &sp)
		before := createType(t, owner.base, sp.Id, "Before")
		addToSpace(t, owner, sp.Id, api.SpacePermissionWriter, member)
		acceptAdd(t, member, sp.Id)
		waitNote(t, member, sp.Id, before, "Before")
		own := createType(t, member.base, sp.Id, "Own")
		waitNote(t, owner, sp.Id, own, "Own")

		mustStatus(t, http.MethodPost, owner.base+"/v1/spaces/"+sp.Id+"/acl/remove",
			removeBody(accountId(t, member.base)), http.StatusNoContent)
		waitListedStatus(t, member, sp.Id, api.SpaceStatusDeleted)
		wantError(t, member, http.MethodGet, "/v1/spaces/"+sp.Id+"/types", "", http.StatusConflict, "space.deleted")
		during := createType(t, owner.base, sp.Id, "During")

		addToSpace(t, owner, sp.Id, api.SpacePermissionWriter, member)
		acceptAdd(t, member, sp.Id)
		for id, name := range map[string]string{before: "Before", own: "Own", during: "During"} {
			waitNote(t, member, sp.Id, id, name)
		}
		// The write waits for the member's new role to reach its device.
		var again string
		require.True(t, pollUntil(90*time.Second, func() bool {
			resp, raw := doRequest(t, http.MethodPost, member.base+"/v1/spaces/"+sp.Id+"/types", `{"name":"Again","xKey":"again"}`)
			var created struct {
				TypeId string `json:"typeId"`
			}
			if resp.StatusCode != http.StatusCreated || json.Unmarshal(raw, &created) != nil {
				return false
			}
			again = created.TypeId
			return again != ""
		}), "the member added again never wrote")
		waitNote(t, owner, sp.Id, again, "Again")
		assert.Zero(t, strings.Count(member.srv.output(), "advance failed, retrying"), "the indexer retries nothing")
	})
}
