package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
)

// TestServer_MembersInvites_Owner exercises the owner-side surface
// against a fresh single-account space:
//
//   - GET /v1/spaces/:id/members → owner only.
//   - GET /v1/spaces/:id/members/me → same.
//   - GET /v1/spaces/:id/members/requests → empty.
//   - GET /v1/spaces/:id/invites → empty initially.
//   - POST /v1/spaces/:id/invites → mints a token + record.
//   - GET /v1/spaces/:id/invites → reflects the new record.
//   - DELETE /v1/spaces/:id/invites/:recordId → revokes.
//   - GET /v1/spaces/:id/invites → empty again.
//
// CreateInvite calls SpaceMakeShareable, which contacts the
// coordinator. With staging this is the only network round-trip in
// the test — the rest are local.
func TestServer_MembersInvites_Owner(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)

	rec := doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"sharing-test"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create space: %d %s", rec.Code, rec.Body.String())
	}
	var sp api.SpaceInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &sp); err != nil {
		t.Fatalf("decode space: %v", err)
	}

	// GET /members → exactly one (the owner).
	rec = doJSON(t, e, http.MethodGet, "/v1/spaces/"+sp.Id+"/members", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list members: %d %s", rec.Code, rec.Body.String())
	}
	var ml api.MembersListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &ml); err != nil {
		t.Fatalf("decode members: %v", err)
	}
	if len(ml.Members) != 1 {
		t.Fatalf("members = %d, want 1: %+v", len(ml.Members), ml.Members)
	}
	if ml.Members[0].Permission != api.SpacePermissionOwner {
		t.Errorf("owner permission = %q, want owner", ml.Members[0].Permission)
	}
	if ml.Members[0].Status != api.MemberStatusActive {
		t.Errorf("owner status = %q, want active", ml.Members[0].Status)
	}

	// GET /members/me → same.
	rec = doJSON(t, e, http.MethodGet, "/v1/spaces/"+sp.Id+"/members/me", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("members/me: %d %s", rec.Code, rec.Body.String())
	}
	var me api.Member
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil {
		t.Fatalf("decode me: %v", err)
	}
	if me.Identity != ml.Members[0].Identity {
		t.Errorf("me.Identity = %q, want %q", me.Identity, ml.Members[0].Identity)
	}

	// GET /members/requests → empty.
	rec = doJSON(t, e, http.MethodGet, "/v1/spaces/"+sp.Id+"/members/requests", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("requests: %d %s", rec.Code, rec.Body.String())
	}
	var jr api.JoinRequestsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &jr); err != nil {
		t.Fatalf("decode requests: %v", err)
	}
	if len(jr.Requests) != 0 {
		t.Errorf("requests = %d, want 0", len(jr.Requests))
	}

	// GET /invites → empty initially.
	rec = doJSON(t, e, http.MethodGet, "/v1/spaces/"+sp.Id+"/invites", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list invites empty: %d %s", rec.Code, rec.Body.String())
	}
	var inv api.InvitesListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &inv); err != nil {
		t.Fatalf("decode invites: %v", err)
	}
	if len(inv.Invites) != 0 {
		t.Fatalf("invites = %+v, want []", inv.Invites)
	}

	// POST /invites → mint.
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+sp.Id+"/invites", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint invite: %d %s", rec.Code, rec.Body.String())
	}
	var minted api.InviteCreateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &minted); err != nil {
		t.Fatalf("decode mint: %v", err)
	}
	if minted.SpaceId != sp.Id {
		t.Errorf("minted.spaceId = %q, want %q", minted.SpaceId, sp.Id)
	}
	if len(minted.InviteToken) < 16 {
		t.Errorf("invite token looks too short: %q", minted.InviteToken)
	}

	// GET /invites → contains one record. Capture the record id for
	// the revoke call.
	rec = doJSON(t, e, http.MethodGet, "/v1/spaces/"+sp.Id+"/invites", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list invites: %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &inv); err != nil {
		t.Fatalf("decode invites: %v", err)
	}
	if len(inv.Invites) != 1 || inv.Invites[0].RecordId == "" {
		t.Fatalf("invites = %+v, want one with recordId", inv.Invites)
	}
	recordId := inv.Invites[0].RecordId

	// The read surfaces recover the minted token from custody — the
	// list row and the single-get both carry it, byte-identical.
	if inv.Invites[0].InviteToken != minted.InviteToken {
		t.Errorf("list inviteToken = %q, want the minted token %q",
			inv.Invites[0].InviteToken, minted.InviteToken)
	}
	rec = doJSON(t, e, http.MethodGet,
		"/v1/spaces/"+sp.Id+"/invites/"+recordId, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get invite: %d %s", rec.Code, rec.Body.String())
	}
	var single api.InviteInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &single); err != nil {
		t.Fatalf("decode invite: %v", err)
	}
	if single.RecordId != recordId {
		t.Errorf("single.recordId = %q, want %q", single.RecordId, recordId)
	}
	if single.InviteToken != minted.InviteToken {
		t.Errorf("single inviteToken = %q, want the minted token", single.InviteToken)
	}

	// GET on an unknown record id → 404 invite.not_found.
	rec = doJSON(t, e, http.MethodGet,
		"/v1/spaces/"+sp.Id+"/invites/no-such-record", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("get unknown invite: %d %s", rec.Code, rec.Body.String())
	}

	// DELETE /invites/:recordId → 204.
	rec = doJSON(t, e, http.MethodDelete,
		"/v1/spaces/"+sp.Id+"/invites/"+recordId, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("revoke invite: %d %s", rec.Code, rec.Body.String())
	}

	// A repeated revoke and one of an unknown id → 404 invite.not_found.
	for _, id := range []string{recordId, "no-such-record"} {
		rec = doJSON(t, e, http.MethodDelete, "/v1/spaces/"+sp.Id+"/invites/"+id, "")
		require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
		assert.Equal(t, "invite.not_found", errEnvCode(t, rec.Body.Bytes()))
	}

	// GET /invites → empty again.
	rec = doJSON(t, e, http.MethodGet, "/v1/spaces/"+sp.Id+"/invites", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &inv); err != nil {
		t.Fatalf("decode invites: %v", err)
	}
	if len(inv.Invites) != 0 {
		t.Errorf("post-revoke invites = %+v, want []", inv.Invites)
	}
}

// TestServer_MembersInvites_BadInputs covers the API-layer guards —
// no SDK round-trip needed, so this test runs without staging.
func TestServer_MembersInvites_BadInputs(t *testing.T) {
	d := &deps{}
	d.ready.Store(true) // skip the unauthorized guard; validation runs pre-SDK
	e := buildEcho(d)

	cases := []struct {
		name, method, path, body, wantCode string
		wantStatus                         int
	}{
		{
			name:       "join missing token",
			method:     http.MethodPost,
			path:       "/v1/spaces/join",
			body:       `{}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "request.missing_field",
		},
		{
			name:       "join bad json",
			method:     http.MethodPost,
			path:       "/v1/spaces/join",
			body:       `{not json`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "request.bad_json",
		},
		{
			name:       "accept missing record",
			method:     http.MethodPost,
			path:       "/v1/spaces/spc/acl/accept",
			body:       `{"permission":"writer"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "request.missing_field",
		},
		{
			name:       "accept bad permission",
			method:     http.MethodPost,
			path:       "/v1/spaces/spc/acl/accept",
			body:       `{"requestRecordId":"rec","permission":"god"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "request.schema",
		},
		{
			name:       "permissions empty",
			method:     http.MethodPost,
			path:       "/v1/spaces/spc/acl/permissions",
			body:       `{"changes":[]}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "request.missing_field",
		},
		{
			name:       "remove empty",
			method:     http.MethodPost,
			path:       "/v1/spaces/spc/acl/remove",
			body:       `{"identities":[]}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "request.missing_field",
		},
		{
			name:       "ownership missing newOwner",
			method:     http.MethodPost,
			path:       "/v1/spaces/spc/acl/ownership",
			body:       `{"oldOwnerPerm":"admin"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "request.missing_field",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doJSON(t, e, tc.method, tc.path, tc.body)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			var env api.ErrorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode envelope: %v", err)
			}
			if !strings.HasPrefix(env.Error.Code, tc.wantCode) {
				t.Errorf("code = %q, want prefix %q", env.Error.Code, tc.wantCode)
			}
		})
	}
}

// TestServer_MemberGet_BadIdentity: a malformed identity in the path
// is the caller's mistake — 400, not a 500 from the SDK's ErrBadIdentity.
func TestServer_MemberGet_BadIdentity(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)

	rec := doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"bad-identity"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create space: %d %s", rec.Code, rec.Body.String())
	}
	var sp api.SpaceInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &sp); err != nil {
		t.Fatalf("decode space: %v", err)
	}

	rec = doJSON(t, e, http.MethodGet, "/v1/spaces/"+sp.Id+"/members/not-an-identity", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	var env api.ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if env.Error.Code != "request.invalid_field" || env.Error.Details["field"] != "identity" {
		t.Errorf("error = %+v, want request.invalid_field on field identity", env.Error)
	}
}

// GET …/members always says whether a key rotation is pending; a space
// nobody was removed from without one reads false.
func TestServer_Members_RotationPending(t *testing.T) {
	_, e := newOfflineServer(t)
	parent := createOrganization(t, e, "parent")
	child := createChild(t, e, parent, "child")

	for _, id := range []string{parent, child.Id} {
		rec := doJSON(t, e, http.MethodGet, "/v1/spaces/"+id+"/members", "")
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("GET members of %s: %d %v %s", id, rec.Code, err, rec.Body.String())
		}
		if pending, ok := body["rotationPending"].(bool); !ok || pending {
			t.Errorf("GET members of %s: rotationPending = %v (present %v), want false: %s", id, body["rotationPending"], ok, rec.Body.String())
		}
		if members, _ := body["members"].([]any); len(members) != 1 {
			t.Errorf("GET members of %s: %s, want the owner alone", id, rec.Body.String())
		}
	}
}
