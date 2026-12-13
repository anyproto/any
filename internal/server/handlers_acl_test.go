package server

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/anyproto/any-sync/util/crypto"
)

// TestServer_AclRequestNotFound: accepting or declining a join request
// the space's ACL does not hold is 404 acl.record_not_found. Needs no
// network.
func TestServer_AclRequestNotFound(t *testing.T) {
	d := newUnauthorizedDeps(t)
	d.cfg.Network, _ = placeholderNetwork(t)
	e := buildEcho(d)
	if rec := doJSON(t, e, http.MethodPost, "/v1/auth", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/auth: %d %s", rec.Code, rec.Body.String())
	}
	id := createSpaceInfo(t, e, "AclRequests").Id
	_, stranger, err := crypto.GenerateRandomEd25519KeyPair()
	if err != nil {
		t.Fatal(err)
	}
	for route, body := range map[string]string{
		"/acl/accept":  `{"requestRecordId":"no-such-request","permission":"reader"}`,
		"/acl/decline": fmt.Sprintf(`{"identity":%q}`, stranger.Account()),
	} {
		rec := doJSON(t, e, http.MethodPost, "/v1/spaces/"+id+route, body)
		if rec.Code != http.StatusNotFound || errEnvCode(t, rec.Body.Bytes()) != "acl.record_not_found" {
			t.Errorf("POST %s with no such request: %d %s, want 404 acl.record_not_found", route, rec.Code, rec.Body.String())
		}
	}
}
