package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
)

// TestE2E_MultipeerBundleUninstallRoles: only a member who may write
// uninstalls. A reader and a removed writer, whose store the SDK leaves
// writable, are refused before the registry gate. A reader's metadata
// write is refused too.
func TestE2E_MultipeerBundleUninstallRoles(t *testing.T) {
	if _, err := os.Stat(stagingFixture); err != nil {
		t.Skipf("staging fixture not present at %s: %v", stagingFixture, err)
	}
	if testing.Short() {
		t.Skip("multipeer uninstall test takes ~60s; rerun without -short")
	}

	bin := buildBinary(t)
	owner := startPeer(t, bin, "owner")
	defer owner.stop(t)
	joiner := startPeer(t, bin, "joiner")
	defer joiner.stop(t)

	var sp api.SpaceInfo
	mustJSON(t, http.MethodPost, owner.base+"/v1/spaces", `{"name":"uninstall-roles"}`, http.StatusCreated, &sp)
	mustStatus(t, http.MethodPost, owner.base+"/v1/spaces/"+sp.Id+"/bundles",
		`{"id":"x/v1","name":"X","rootType":"page"}`, http.StatusOK)
	joinSpace(t, owner, joiner, sp.Id, api.SpacePermissionReader)

	var ml api.MembersListResponse
	mustJSON(t, http.MethodGet, owner.base+"/v1/spaces/"+sp.Id+"/members", "", http.StatusOK, &ml)
	var joinerId string
	for _, m := range ml.Members {
		if m.Permission != api.SpacePermissionOwner {
			joinerId = m.Identity
		}
	}
	if joinerId == "" {
		t.Fatalf("no joiner in the members list: %+v", ml.Members)
	}

	uninstall := func() (int, string) {
		resp, raw := doRequest(t, http.MethodDelete, joiner.base+"/v1/spaces/"+sp.Id+"/bundles/x%2Fv1", "")
		var env api.ErrorEnvelope
		_ = json.Unmarshal(raw, &env)
		return resp.StatusCode, env.Error.Code
	}
	// Refused on the first call, registry or not.
	if status, code := uninstall(); status != http.StatusForbidden || code != "space.read_only" {
		t.Fatalf("reader: %d %s, want 403 space.read_only", status, code)
	}
	// The mirrored name shows that the metadata object is on this device.
	require.True(t, pollUntil(60*time.Second, func() bool {
		si, ok := listedSpace(t, joiner, sp.Id)
		return ok && si.Name == "uninstall-roles"
	}), "the space's name never reached the joiner")
	wantError(t, joiner, http.MethodPatch, "/v1/spaces/"+sp.Id, `{"name":"renamed"}`,
		http.StatusForbidden, "space.read_only")

	// meIs reports whether the joiner's own ACL reads permission.
	meIs := func(permission string) bool {
		resp, raw := doRequest(t, http.MethodGet, joiner.base+"/v1/spaces/"+sp.Id+"/members/me", "")
		var me api.Member
		return resp.StatusCode == http.StatusOK && json.Unmarshal(raw, &me) == nil && me.Permission == permission
	}
	promote, _ := json.Marshal(api.ACLChangePermissionsRequest{
		Changes: []api.ACLPermissionChange{{Identity: joinerId, Permission: api.SpacePermissionWriter}},
	})
	mustStatus(t, http.MethodPost, owner.base+"/v1/spaces/"+sp.Id+"/acl/permissions", string(promote), http.StatusNoContent)
	if !pollUntil(60*time.Second, func() bool {
		var info api.SpaceInfo
		return tryJSON(t, http.MethodGet, joiner.base+"/v1/spaces/"+sp.Id, "", &info) == http.StatusOK &&
			info.OwnRole == api.SpacePermissionWriter
	}) {
		t.Fatal("the joiner's mirrored role never read writer")
	}
	// A writer uninstalls once the registry and the trees are here, and
	// the SDK's write gate, cleared right after the mirrored role, opens.
	var status int
	var code string
	pollUntil(90*time.Second, func() bool {
		status, code = uninstall()
		return status != http.StatusConflict && status != http.StatusForbidden
	})
	if status != http.StatusNoContent {
		t.Fatalf("writer: %d %s, want 204", status, code)
	}

	remove, _ := json.Marshal(api.ACLRemoveRequest{Identities: []string{joinerId}})
	mustStatus(t, http.MethodPost, owner.base+"/v1/spaces/"+sp.Id+"/acl/remove", string(remove), http.StatusNoContent)
	if !pollUntil(60*time.Second, func() bool { return meIs(api.SpacePermissionNone) }) {
		t.Fatal("the removal never reached the joiner's ACL")
	}
	// 403, not the 204 an uninstalled bundle gets past the gate.
	if status, code := uninstall(); status != http.StatusForbidden || code != "space.read_only" {
		t.Fatalf("removed writer: %d %s, want 403 space.read_only", status, code)
	}
}
