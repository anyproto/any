package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any-sync-sdk/space"
	"github.com/anyproto/any-sync/commonspace/object/acl/list"
	"github.com/anyproto/any-sync/coordinator/coordinatorproto"
	anynet "github.com/anyproto/any-sync/net"
	"github.com/anyproto/any-sync/util/crypto"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
	"github.com/anyproto/any/internal/config"
)

// childSpaceErrors is every parent and child space sentinel of the SDK,
// and the one of a space type with no guest role, with the status and
// code it answers.
var childSpaceErrors = []struct {
	err      error
	wantHTTP int
	wantCode string
}{
	{space.ErrOffline, http.StatusServiceUnavailable, "network.unreachable"},
	{space.ErrParentSpaceNotAvailable, http.StatusConflict, "space.parent_not_available"},
	{space.ErrParentSpaceDeleted, http.StatusConflict, "space.parent_deleted"},
	{space.ErrParentSpaceInvalid, http.StatusConflict, "space.parent_invalid"},
	{space.ErrParentPermissionDenied, http.StatusForbidden, "space.parent_permission_denied"},
	{space.ErrChildSpacesLimitReached, http.StatusConflict, "space.child_limit_reached"},
	{space.ErrNotParentMember, http.StatusConflict, "acl.not_parent_member"},
	{space.ErrNoGuestRole, http.StatusConflict, "acl.no_guest_role"},
	{space.ErrSpaceHasChildren, http.StatusConflict, "space.has_children"},
	{space.ErrNotChildSpace, http.StatusConflict, "space.not_child"},
	{space.ErrSpaceNotStored, http.StatusConflict, "space.not_stored"},
}

// childSpaceMappers is every error mapper a child-space sentinel can
// reach, each called with the space id s1.
var childSpaceMappers = map[string]func(echo.Context, error) error{
	"spaceError": func(c echo.Context, err error) error { return spaceError(c, err, "s1") },
	"sdkOpError": func(c echo.Context, err error) error { return sdkOpError(c, err, map[string]any{"spaceId": "s1"}) },
	"aclOpError": func(c echo.Context, err error) error { return aclOpError(c, err, map[string]any{"spaceId": "s1"}) },
	"aclIdentityOpError": func(c echo.Context, err error) error {
		return aclIdentityOpError(c, err, "identities", map[string]any{"spaceId": "s1"})
	},
	"childOpError": func(c echo.Context, err error) error { return childOpError(c, err, "s1", "identities") },
}

// mapError runs one error mapper and returns the status and the
// envelope it wrote.
func mapError(t *testing.T, mapper func(echo.Context) error) (int, api.ErrorEnvelope) {
	t.Helper()
	rec, env := mapErrorReply(t, mapper)
	return rec.Code, env
}

// mapErrorReply is mapError with the whole reply, its headers included.
func mapErrorReply(t *testing.T, mapper func(echo.Context) error) (*httptest.ResponseRecorder, api.ErrorEnvelope) {
	t.Helper()
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/", nil), rec)
	if err := mapper(c); err != nil {
		t.Fatalf("mapper returned %v", err)
	}
	var env api.ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode envelope: %v: %s", err, rec.Body.String())
	}
	return rec, env
}

// Every mapper answers a child-space sentinel with the same code: the
// space mapper (create, delete, retry-push, children), the generic one,
// the ACL ones (members, invites, join) and the one of the parent-side
// routes. The ACL mappers must match the typed error before their
// "permission denied" text match.
func TestChildSpaceError_Mapping(t *testing.T) {
	for _, tc := range childSpaceErrors {
		for name, mapper := range childSpaceMappers {
			wrapped := fmt.Errorf("spaceimpl: Op: space %q: %w", "s1", tc.err)
			code, env := mapError(t, func(c echo.Context) error { return mapper(c, wrapped) })
			if code != tc.wantHTTP || env.Error.Code != tc.wantCode {
				t.Errorf("%s(%v): %d %s, want %d %s", name, tc.err, code, env.Error.Code, tc.wantHTTP, tc.wantCode)
			}
			if got := env.Error.Details["spaceId"]; got != "s1" {
				t.Errorf("%s(%v): details %v, want the spaceId kept", name, tc.err, env.Error.Details)
			}
		}
	}
}

// An identity the ACL holds no account of is the 404 of the members
// routes, on the ACL mappers.
func TestAclOpError_AccountNotFound(t *testing.T) {
	err := fmt.Errorf("spaceimpl: RemoveAccounts: %w", space.ErrAccountNotFound)
	for name, mapper := range map[string]func(echo.Context) error{
		"aclOpError": func(c echo.Context) error { return aclOpError(c, err, map[string]any{"spaceId": "s1"}) },
		"aclIdentityOpError": func(c echo.Context) error {
			return aclIdentityOpError(c, err, "identities", map[string]any{"spaceId": "s1"})
		},
	} {
		code, env := mapError(t, mapper)
		if code != http.StatusNotFound || env.Error.Code != "members.not_found" {
			t.Errorf("%s: %d %s, want 404 members.not_found", name, code, env.Error.Code)
		}
	}
}

// newOfflineServer boots a fresh account on a network whose every node
// refuses the connection: the SDK runs and reaches no coordinator and
// no node, whatever the machine's DNS answers.
func newOfflineServer(t *testing.T) (*deps, *echo.Echo) {
	t.Helper()
	return newServerOnNodes(t, "127.0.0.1:1")
}

// newServerOnNodes boots a fresh account on a network whose every node
// has the address addr.
func newServerOnNodes(t *testing.T, addr string) (*deps, *echo.Echo) {
	t.Helper()
	d := newUnauthorizedDeps(t)
	d.cfg.Network = config.Network{Nodeconf: editNodeconf(t, config.NodeconfPlaceholder(), func(conf map[string]any) {
		nodes, _ := conf["nodes"].([]any)
		for _, n := range nodes {
			n.(map[string]any)["addresses"] = []any{addr}
		}
	})}
	e := buildEcho(d)
	if rec := doJSON(t, e, http.MethodPost, "/v1/auth", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/auth: %d %s", rec.Code, rec.Body.String())
	}
	return d, e
}

// newSilentServer boots a fresh account on a network whose every node
// takes the connection and never answers: a call that needs the network
// lasts until its context ends.
func newSilentServer(t *testing.T) (*deps, *echo.Echo) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var conns []net.Conn
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conns = append(conns, conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-accepted
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	return newServerOnNodes(t, ln.Addr().String())
}

// createOrganization creates an organization, the space children are
// created under, and returns its id.
func createOrganization(t *testing.T, e http.Handler, name string) string {
	t.Helper()
	rec := doJSON(t, e, http.MethodPost, "/v1/spaces", fmt.Sprintf(`{"name":%q,"spaceType":%q}`, name, space.SpaceTypeOrganization))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create organization %s: %d %s", name, rec.Code, rec.Body.String())
	}
	var sp api.SpaceInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &sp); err != nil {
		t.Fatal(err)
	}
	if sp.Type != space.SpaceTypeOrganization || sp.SpaceType != space.SpaceTypeOrganization || sp.ParentSpaceId != "" {
		t.Fatalf("organization %s = %+v, want a top-level space of type %s", name, sp, space.SpaceTypeOrganization)
	}
	return sp.Id
}

// createChild creates a child of parentId and returns its SpaceInfo.
func createChild(t *testing.T, e http.Handler, parentId, name string) api.SpaceInfo {
	t.Helper()
	rec := doJSON(t, e, http.MethodPost, "/v1/spaces", fmt.Sprintf(`{"name":%q,"parentSpaceId":%q}`, name, parentId))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create child %s: %d %s", name, rec.Code, rec.Body.String())
	}
	var sp api.SpaceInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &sp); err != nil {
		t.Fatal(err)
	}
	return sp
}

// expectError asserts the status and the error code of a reply.
func expectError(t *testing.T, what string, rec *httptest.ResponseRecorder, wantHTTP int, wantCode string) {
	t.Helper()
	if rec.Code != wantHTTP || errEnvCode(t, rec.Body.Bytes()) != wantCode {
		t.Errorf("%s: %d %s, want %d %s", what, rec.Code, rec.Body.String(), wantHTTP, wantCode)
	}
}

// POST /v1/spaces with a parentSpaceId creates a child of an
// organization with no network, of the one type a child has, and
// refuses a parent the account's own space list rules out.
func TestServer_ChildSpace_Create(t *testing.T) {
	d, e := newOfflineServer(t)
	parent := createOrganization(t, e, "parent")

	child := createChild(t, e, parent, "child")
	if child.ParentSpaceId != parent || child.Status != api.SpaceStatusActive ||
		child.Type != space.SpaceTypeOrganizationSpace || child.SpaceType != space.SpaceTypeOrganizationSpace {
		t.Fatalf("child = %+v, want an active %s under %s", child, space.SpaceTypeOrganizationSpace, parent)
	}
	if child.Refusal != "" {
		t.Errorf("a child no coordinator was asked about reads refusal %q", child.Refusal)
	}
	rec := doJSON(t, e, http.MethodPost, "/v1/spaces", fmt.Sprintf(`{"parentSpaceId":%q,"spaceType":%q}`, parent, space.SpaceTypeOrganizationSpace))
	if rec.Code != http.StatusCreated {
		t.Errorf("a child with its own spaceType: %d %s", rec.Code, rec.Body.String())
	}
	plain := createSpace(t, e, "plain")

	derived := api.SpaceInfo{Id: deriveBao(t, d)}
	// A deleted row is refused before its type is read.
	gone := createSpace(t, e, "gone")
	if rec := doJSON(t, e, http.MethodDelete, "/v1/spaces/"+gone, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete %s: %d %s", gone, rec.Code, rec.Body.String())
	}

	// A refusal for the parent names it as the request did.
	for _, tc := range []struct {
		name     string
		parentId string
		wantHTTP int
		wantCode string
	}{
		{"a space of type any.space as the parent", plain, http.StatusConflict, "space.parent_invalid"},
		{"a child as the parent", child.Id, http.StatusConflict, "space.parent_invalid"},
		{"a derived space as the parent", derived.Id, http.StatusConflict, "space.parent_invalid"},
		{"the tech space as the parent", d.sdk.TechSpaceId(), http.StatusConflict, "space.parent_invalid"},
		{"a parent the account does not hold", unknownSpaceId(parent), http.StatusNotFound, "space.not_found"},
		{"a deleted parent", gone, http.StatusConflict, "space.deleted"},
	} {
		rec := doJSON(t, e, http.MethodPost, "/v1/spaces", fmt.Sprintf(`{"parentSpaceId":%q}`, tc.parentId))
		expectError(t, tc.name, rec, tc.wantHTTP, tc.wantCode)
		var env api.ErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if got := env.Error.Details["parentSpaceId"]; got != tc.parentId || env.Error.Details["spaceId"] != nil {
			t.Errorf("%s: details %v, want the id as parentSpaceId alone", tc.name, env.Error.Details)
		}
	}

	// A child takes no other type, the parent's and any.space included.
	for _, spaceType := range []string{space.SpaceTypeAny, space.SpaceTypeOrganization, space.SpaceTypeOneToOne} {
		rec = doJSON(t, e, http.MethodPost, "/v1/spaces", fmt.Sprintf(`{"parentSpaceId":%q,"spaceType":%q}`, parent, spaceType))
		expectError(t, "a child with spaceType "+spaceType, rec, http.StatusBadRequest, "request.invalid_field")
	}
}

// The create route's mapper answers the SDK's refusal of a child for the
// role in its parent with 403, the parent named as the request did. It
// checks the mapping alone, with the error shaped as the SDK returns
// it: the refusal itself needs a parent another account owns.
func TestSpaceErrorDetails_ParentPermissionDenied(t *testing.T) {
	err := fmt.Errorf("spaceimpl: CreateChild: role %s in parent %q: %w", space.PermissionReader, "p1", space.ErrParentPermissionDenied)
	code, env := mapError(t, func(c echo.Context) error {
		return spaceErrorDetails(c, err, map[string]any{"parentSpaceId": "p1"})
	})
	if code != http.StatusForbidden || env.Error.Code != "space.parent_permission_denied" {
		t.Errorf("%d %s, want 403 space.parent_permission_denied", code, env.Error.Code)
	}
	if d := env.Error.Details; d["parentSpaceId"] != "p1" || d["spaceId"] != nil {
		t.Errorf("details %v, want the id as parentSpaceId alone", d)
	}
}

// A child takes the use the account's derived space serves no more
// than a top-level space does: while the device holds that space the
// create is 409 space.derived_exists, names it and makes no child. A
// spaceType a child cannot have is 400 before that check, which writes
// nothing on the derived space's row. A child with another use is
// created.
func TestServer_ChildSpace_Create_DerivedUse(t *testing.T) {
	d, e := offlineDeps(t)
	postAuth(t, e, `{}`)
	// With the engine's context cancelled only a create marks the row.
	d.cancelEngine()
	baoId := deriveBao(t, d)

	ctx := context.Background()
	rec := createDirect(t, d, e, ctx, fmt.Sprintf(`{"name":"org","spaceType":%q}`, space.SpaceTypeOrganization))
	var org api.SpaceInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &org); err != nil || rec.Code != http.StatusCreated {
		t.Fatalf("create the organization: %d %v %s", rec.Code, err, rec.Body.String())
	}
	noChild := func(after string) {
		t.Helper()
		rows, err := d.sdk.Spaces().List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.ParentSpaceId != "" {
				t.Errorf("%s left the child %+v", after, row)
			}
		}
	}

	body := fmt.Sprintf(`{"name":"child","parentSpaceId":%q,"spaceType":%q,"anySpaceType":"bao"}`, org.Id, space.SpaceTypeAny)
	rec = createDirect(t, d, e, ctx, body)
	expectError(t, body, rec, http.StatusBadRequest, "request.invalid_field")
	if row := sdkRowOf(t, d, baoId); row.AnySpaceType != "" {
		t.Errorf("the derived space after the malformed request: %+v, want no use written", row)
	}
	noChild("the malformed request")

	rec = createDirect(t, d, e, ctx, fmt.Sprintf(`{"name":"child","parentSpaceId":%q,"anySpaceType":"bao"}`, org.Id))
	var env api.ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("%v: %s", err, rec.Body.String())
	}
	if rec.Code != http.StatusConflict || env.Error.Code != "space.derived_exists" || env.Error.Details["spaceId"] != baoId {
		t.Fatalf("a child with the derived space's use: %d %s, want 409 space.derived_exists naming %s", rec.Code, rec.Body.String(), baoId)
	}
	if row := sdkRowOf(t, d, baoId); row.AnySpaceType != "bao" {
		t.Errorf("the derived space after the refused create: %+v, want the use written", row)
	}
	noChild("the refused create")

	rec = createDirect(t, d, e, ctx, fmt.Sprintf(`{"name":"child","parentSpaceId":%q,"anySpaceType":"notes"}`, org.Id))
	var child api.SpaceInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &child); err != nil || rec.Code != http.StatusCreated ||
		child.ParentSpaceId != org.Id || child.AnySpaceType != "notes" {
		t.Fatalf("a child with another use: %d %v %s", rec.Code, err, rec.Body.String())
	}
}

// POST /v1/spaces takes anySpaceType with parentSpaceId: the child
// carries the tag the request gives, on the create reply and on later
// reads, and none of its organization's. A value that is not a slug is
// 400 beside a parent as without one, and creates no space.
func TestServer_ChildSpace_Create_AnySpaceType(t *testing.T) {
	_, e := newOfflineServer(t)

	rec := doJSON(t, e, http.MethodPost, "/v1/spaces", fmt.Sprintf(`{"name":"org","spaceType":%q,"anySpaceType":"team"}`, space.SpaceTypeOrganization))
	var org api.SpaceInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &org); err != nil || rec.Code != http.StatusCreated {
		t.Fatalf("an organization with an anySpaceType: %d %v %s", rec.Code, err, rec.Body.String())
	}
	if org.Type != space.SpaceTypeOrganization || org.AnySpaceType != "team" {
		t.Fatalf("organization = %+v, want an %s with anySpaceType team", org, space.SpaceTypeOrganization)
	}

	for _, body := range []string{
		fmt.Sprintf(`{"name":"tagged","parentSpaceId":%q,"anySpaceType":"bao"}`, org.Id),
		fmt.Sprintf(`{"name":"tagged","parentSpaceId":%q,"spaceType":%q,"anySpaceType":"bao"}`, org.Id, space.SpaceTypeOrganizationSpace),
	} {
		rec := doJSON(t, e, http.MethodPost, "/v1/spaces", body)
		var child api.SpaceInfo
		if err := json.Unmarshal(rec.Body.Bytes(), &child); err != nil || rec.Code != http.StatusCreated {
			t.Fatalf("%s: %d %v %s", body, rec.Code, err, rec.Body.String())
		}
		if child.ParentSpaceId != org.Id || child.Type != space.SpaceTypeOrganizationSpace || child.AnySpaceType != "bao" {
			t.Errorf("%s: child = %+v, want a child of %s with anySpaceType bao", body, child, org.Id)
		}
		var got api.SpaceInfo
		rec = doJSON(t, e, http.MethodGet, "/v1/spaces/"+child.Id, "")
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.AnySpaceType != "bao" {
			t.Errorf("GET of the child: %v %s, want anySpaceType bao", err, rec.Body.String())
		}
	}

	listed := func() int {
		t.Helper()
		rec := doJSON(t, e, http.MethodGet, "/v1/spaces", "")
		var list api.SpaceListResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("list: %d %v %s", rec.Code, err, rec.Body.String())
		}
		return len(list.Spaces)
	}
	before := listed()
	body := fmt.Sprintf(`{"name":"child","parentSpaceId":%q,"anySpaceType":"Not A Slug"}`, org.Id)
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces", body)
	expectError(t, body, rec, http.StatusBadRequest, "request.invalid_field")
	var env api.ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if got := env.Error.Details["field"]; got != "anySpaceType" {
		t.Errorf("%s: details %v, want field anySpaceType", body, env.Error.Details)
	}
	if after := listed(); after != before {
		t.Errorf("the refused request left %d spaces, want %d", after, before)
	}

	// Nothing of the organization's row is inherited.
	child := createChild(t, e, org.Id, "child")
	if child.ParentSpaceId != org.Id || child.AnySpaceType != "" {
		t.Errorf("child = %+v, want a child of %s with no anySpaceType", child, org.Id)
	}
}

// unknownSpaceId returns a well-formed space id no account holds: the
// content id of spaceId under another replication key.
func unknownSpaceId(spaceId string) string {
	return spaceId[:strings.LastIndexByte(spaceId, '.')] + ".1"
}

// A parentSpaceId that is not a space id is the request's fault on
// create, 400 with the field named, for exactly the ids the children
// list refuses the same way; a well-formed id the account does not hold
// is 404.
func TestServer_ChildSpace_Create_MalformedParent(t *testing.T) {
	_, e := newOfflineServer(t)
	parent := createOrganization(t, e, "parent")
	contentId := parent[:strings.LastIndexByte(parent, '.')]

	for id, malformed := range map[string]bool{
		"not-a-space-id":        true,
		"bafyunknown.space":     true,
		contentId:               true,
		contentId + ".":         true,
		".1apx":                 true,
		contentId + ".not base": true,
		unknownSpaceId(parent):  false,
		parent:                  false,
	} {
		create := doJSON(t, e, http.MethodPost, "/v1/spaces", fmt.Sprintf(`{"parentSpaceId":%q}`, id))
		children := doJSON(t, e, http.MethodGet, "/v1/spaces/"+url.PathEscape(id)+"/children", "")
		if !malformed {
			if create.Code == http.StatusBadRequest || children.Code == http.StatusBadRequest {
				t.Errorf("%q: create %d, children %d, want neither refused as malformed", id, create.Code, children.Code)
			}
			continue
		}
		expectError(t, fmt.Sprintf("children of %q", id), children, http.StatusBadRequest, "request.invalid_field")
		expectError(t, fmt.Sprintf("create under %q", id), create, http.StatusBadRequest, "request.invalid_field")
		var env api.ErrorEnvelope
		if err := json.Unmarshal(create.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if got := env.Error.Details["field"]; got != "parentSpaceId" {
			t.Errorf("create under %q: details %v, want field parentSpaceId", id, env.Error.Details)
		}
	}
}

// The parent id of a child survives every way the server serialises a
// space: the create reply, the single read, the list, the raw
// space-list rows and their stream.
func TestServer_ChildSpace_ParentOnEveryRead(t *testing.T) {
	d, e := newOfflineServer(t)
	parent := createOrganization(t, e, "parent")
	child := createChild(t, e, parent, "child")

	var got api.SpaceInfo
	rec := doJSON(t, e, http.MethodGet, "/v1/spaces/"+child.Id, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.ParentSpaceId != parent {
		t.Errorf("GET /v1/spaces/:id: %v %s, want parentSpaceId %s", err, rec.Body.String(), parent)
	}

	var list api.SpaceListResponse
	rec = doJSON(t, e, http.MethodGet, "/v1/spaces", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("GET /v1/spaces: %v %s", err, rec.Body.String())
	}
	parents := map[string]string{}
	for _, sp := range list.Spaces {
		parents[sp.Id] = sp.ParentSpaceId
	}
	if p, ok := parents[child.Id]; !ok || p != parent {
		t.Errorf("GET /v1/spaces: child row parentSpaceId %q (listed %v), want %s", p, ok, parent)
	}
	if p := parents[parent]; p != "" {
		t.Errorf("GET /v1/spaces: the parent reads parentSpaceId %q", p)
	}

	// rowParent reads parentSpaceId off the raw row of the child.
	rowParent := func(what string, records []json.RawMessage) {
		t.Helper()
		for _, raw := range records {
			var row struct{ Id, ParentSpaceId string }
			if err := json.Unmarshal(raw, &row); err != nil {
				t.Fatalf("%s: %v: %s", what, err, raw)
			}
			if row.Id == child.Id {
				if row.ParentSpaceId != parent {
					t.Errorf("%s: child row %s, want parentSpaceId %s", what, raw, parent)
				}
				return
			}
		}
		t.Errorf("%s: no row for the child in %s", what, records)
	}
	query := fmt.Sprintf(`{"filter":{"parentSpaceId":%q}}`, parent)
	var snap api.QueryResponse
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/query", query)
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("POST /v1/spaces/query: %v %s", err, rec.Body.String())
	}
	if len(snap.Records) != 1 {
		t.Errorf("POST /v1/spaces/query filtered on the parent: %d rows, want the one child: %s", len(snap.Records), rec.Body.String())
	}
	rowParent("POST /v1/spaces/query", snap.Records)

	// The same rows through the tech space's own query route.
	techQuery := fmt.Sprintf(`{"objectId":%q,"dataset":"spaces","filter":{"parentSpaceId":%q}}`,
		d.sdk.Spaces().SpaceIndexObjectId(), parent)
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/"+d.sdk.TechSpaceId()+"/query", techQuery)
	snap = api.QueryResponse{}
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("tech space query: %v %s", err, rec.Body.String())
	}
	rowParent("tech space query", snap.Records)

	// The refusal is a readable row field: a filter on it is taken, and
	// no space of this account was refused.
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/query", `{"filter":{"refusal":{"$in":["parent_not_available","parent_deleted","parent_invalid","parent_permission_denied","child_limit_reached","space_limit_reached","has_children"]}}}`)
	snap = api.QueryResponse{}
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil || rec.Code != http.StatusOK || len(snap.Records) != 0 {
		t.Errorf("POST /v1/spaces/query filtered on refusal: %d %v %s, want 200 and no rows", rec.Code, err, rec.Body.String())
	}

	srv := httptest.NewServer(e)
	defer srv.Close()
	cl := client.New(strings.TrimPrefix(srv.URL, "http://"), 0)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	frames, done := openStream(ctx, func(ctx context.Context, _ string, body []byte, fn func(client.SSEFrame) error) error {
		return cl.StreamSpaceListQuerySubscribe(ctx, body, fn)
	}, "", query)
	rowParent("POST /v1/spaces/query/subscribe snapshot", readSnapshot(t, frames).Records)

	// A child created while the stream is open arrives with its parent.
	second := createChild(t, e, parent, "second")
	evs := collectChanges(t, frames, func(evs []api.QuerySubscribeEvent) bool {
		for _, ev := range evs {
			if len(ev.Added) > 0 {
				return true
			}
		}
		return false
	})
	var added bool
	for _, ev := range evs {
		for _, a := range ev.Added {
			var row struct{ Id, ParentSpaceId string }
			if err := json.Unmarshal(a.Doc, &row); err != nil {
				t.Fatalf("decode added row: %v: %s", err, a.Doc)
			}
			if row.Id == second.Id {
				added = true
				if row.ParentSpaceId != parent {
					t.Errorf("stream: added row %s, want parentSpaceId %s", a.Doc, parent)
				}
			}
		}
	}
	if !added {
		t.Errorf("stream: the new child was not added: %+v", evs)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("the stream did not end with its context")
	}
}

// An organization with a child in the account's own list is not
// deleted, with no network. A child is deleted like any space. The
// delete of the organization the account owns then needs the
// coordinator: with none in reach it is 503 and changes nothing.
func TestServer_ChildSpace_DeleteParent(t *testing.T) {
	_, e := newOfflineServer(t)
	parent := createOrganization(t, e, "parent")
	child := createChild(t, e, parent, "child")

	rec := doJSON(t, e, http.MethodDelete, "/v1/spaces/"+parent, "")
	expectError(t, "delete a parent with a child", rec, http.StatusConflict, "space.has_children")
	// The refusal names the child that stands in the way.
	var env api.ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if d := env.Error.Details; d["spaceId"] != parent || d["childSpaceId"] != child.Id {
		t.Errorf("delete a parent with a child: details %v, want spaceId %s and childSpaceId %s", d, parent, child.Id)
	}
	var got api.SpaceInfo
	rec = doJSON(t, e, http.MethodGet, "/v1/spaces/"+parent, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Status != api.SpaceStatusActive {
		t.Fatalf("the refused parent: %v %s, want it active", err, rec.Body.String())
	}

	if rec := doJSON(t, e, http.MethodDelete, "/v1/spaces/"+child.Id, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete the child: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, e, http.MethodDelete, "/v1/spaces/"+parent, "")
	expectError(t, "delete the parent with no coordinator in reach", rec, http.StatusServiceUnavailable, "network.unreachable")
	rec = doJSON(t, e, http.MethodGet, "/v1/spaces/"+parent, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Status != api.SpaceStatusActive {
		t.Errorf("the parent after its unsettled delete: %v %s, want it active", err, rec.Body.String())
	}
}

// The delete of an organization that the coordinator did not settle is
// 503 network.unreachable, whatever kept its answer away: no connection,
// or the SDK's own wait for it, which ends with a context error. The
// coordinator may have taken a delete whose answer was lost, so the
// message promises only that nothing is written on this device. The
// errors are shaped as the SDK returns them.
func TestSpaceDeleteError_Unsettled(t *testing.T) {
	d, _ := newOfflineServer(t)
	for name, cause := range map[string]error{
		"no connection":        errors.New("unable to connect"),
		"the wait for it over": context.DeadlineExceeded,
		"the request gone":     context.Canceled,
		"a coordinator error":  errors.New("internal error"),
	} {
		err := fmt.Errorf("spaceimpl: Delete: space %q: %w: %w", "s1", space.ErrOffline, cause)
		code, env := mapError(t, func(c echo.Context) error { return d.spaceDeleteError(c, err, "s1") })
		assert.Equal(t, http.StatusServiceUnavailable, code, name)
		assert.Equal(t, "network.unreachable", env.Error.Code, name)
		assert.Equal(t, "s1", env.Error.Details["spaceId"], name)
		assert.Contains(t, env.Error.Message, "nothing is written on this device", name)
		assert.Contains(t, env.Error.Message, "can be pending on the network", name)
		assert.NotContains(t, env.Error.Message, "nothing was changed", name)
	}
	// Any other delete cut short keeps the answer of a cancelled request.
	code, env := mapError(t, func(c echo.Context) error {
		return d.spaceDeleteError(c, fmt.Errorf("spaceimpl: mark deleted: %w", context.Canceled), "s1")
	})
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.Equal(t, "server.unavailable", env.Error.Code)
}

// 409 space.has_children names as childSpaceId a child that the
// account's own list holds as a row not deleted. With none there, the
// coordinator's refusal for a child the account is no member of or one
// in deletion, the details are the space alone.
func TestHasChildrenDetails(t *testing.T) {
	d, e := newOfflineServer(t)
	parent := createOrganization(t, e, "parent")
	createChild(t, e, createOrganization(t, e, "other"), "of another parent")
	gone := createChild(t, e, parent, "gone")
	if rec := doJSON(t, e, http.MethodDelete, "/v1/spaces/"+gone.Id, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete %s: %d %s", gone.Id, rec.Code, rec.Body.String())
	}
	refused := fmt.Errorf("spaceimpl: Delete: space %q: %w", parent, space.ErrSpaceHasChildren)
	answer := func() map[string]any {
		t.Helper()
		code, env := mapError(t, func(c echo.Context) error { return d.spaceDeleteError(c, refused, parent) })
		if code != http.StatusConflict || env.Error.Code != "space.has_children" {
			t.Fatalf("%d %s, want 409 space.has_children", code, env.Error.Code)
		}
		return env.Error.Details
	}

	if got := answer(); len(got) != 1 || got["spaceId"] != parent {
		t.Errorf("no child in the list: details %v, want the spaceId alone", got)
	}
	child := createChild(t, e, parent, "child")
	if got := answer(); len(got) != 2 || got["spaceId"] != parent || got["childSpaceId"] != child.Id {
		t.Errorf("a child in the list: details %v, want spaceId %s and childSpaceId %s", got, parent, child.Id)
	}
}

// POST …/retry-push answers from the account's own list before any
// coordinator is asked: an unknown, a deleted and a top-level space and
// the tech space. A child of the account's own parent is 503 when no
// node answers about that parent.
func TestServer_ChildSpace_RetryPush(t *testing.T) {
	d, e := newOfflineServer(t)
	parent := createOrganization(t, e, "parent")
	plain := createSpace(t, e, "plain")
	child := createChild(t, e, parent, "child")
	gone := createChild(t, e, parent, "gone")
	if rec := doJSON(t, e, http.MethodDelete, "/v1/spaces/"+gone.Id, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete %s: %d %s", gone.Id, rec.Code, rec.Body.String())
	}

	for _, tc := range []struct {
		name     string
		spaceId  string
		wantHTTP int
		wantCode string
	}{
		{"a space the account does not hold", unknownSpaceId(parent), http.StatusNotFound, "space.not_found"},
		{"not a space id", "bafyunknown.space", http.StatusBadRequest, "request.invalid_field"},
		{"an organization", parent, http.StatusConflict, "space.not_child"},
		{"a space of type any.space", plain, http.StatusConflict, "space.not_child"},
		{"a deleted child", gone.Id, http.StatusConflict, "space.deleted"},
		{"the tech space", d.sdk.TechSpaceId(), http.StatusMethodNotAllowed, "space.unsupported"},
		{"a child of an own parent, with no node in reach", child.Id, http.StatusServiceUnavailable, "network.unreachable"},
	} {
		expectError(t, tc.name, doJSON(t, e, http.MethodPost, "/v1/spaces/"+tc.spaceId+"/retry-push", ""), tc.wantHTTP, tc.wantCode)
	}

	// The coordinator was not asked, so nothing is recorded as refused.
	var got api.SpaceInfo
	rec := doJSON(t, e, http.MethodGet, "/v1/spaces/"+child.Id, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Refusal != "" {
		t.Errorf("the child after a retry with no coordinator: %v %s, want no refusal", err, rec.Body.String())
	}
}

// POST …/retry-push of a child of the account's own parent, on nodes
// that take the connection and never complete the handshake: a request
// that ends while they are asked answers 503 server.unavailable, and no
// refusal is recorded.
func TestServer_ChildSpace_RetryPush_RequestEnds(t *testing.T) {
	_, e := newSilentServer(t)
	parent := createOrganization(t, e, "parent")
	child := createChild(t, e, parent, "child")

	r := httptest.NewRequest(http.MethodPost, "/v1/spaces/"+child.Id+"/retry-push", nil)
	ctx, cancel := context.WithTimeout(r.Context(), 200*time.Millisecond)
	defer cancel()
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, r.WithContext(ctx))
	expectError(t, "a request that ends while the nodes are asked", rec, http.StatusServiceUnavailable, "server.unavailable")

	var got api.SpaceInfo
	require.NoError(t, json.Unmarshal(doJSON(t, e, http.MethodGet, "/v1/spaces/"+child.Id, "").Body.Bytes(), &got))
	assert.Empty(t, got.Refusal)
}

// GET …/children is the coordinator's answer and nothing else: with no
// coordinator in reach it is 503, also for the account's own parent.
// The type of the space is not checked: a space of type any.space and a
// child are asked about like an organization.
func TestServer_ChildSpace_Children(t *testing.T) {
	d, e := newOfflineServer(t)
	parent := createOrganization(t, e, "parent")
	child := createChild(t, e, parent, "child")
	plain := createSpace(t, e, "plain")

	for _, tc := range []struct {
		name     string
		spaceId  string
		wantHTTP int
		wantCode string
	}{
		{"no coordinator in reach", parent, http.StatusServiceUnavailable, "network.unreachable"},
		{"a space of type any.space", plain, http.StatusServiceUnavailable, "network.unreachable"},
		{"a child", child.Id, http.StatusServiceUnavailable, "network.unreachable"},
		{"not a space id", "not-a-space-id", http.StatusBadRequest, "request.invalid_field"},
		{"the tech space", d.sdk.TechSpaceId(), http.StatusMethodNotAllowed, "space.unsupported"},
	} {
		expectError(t, tc.name, doJSON(t, e, http.MethodGet, "/v1/spaces/"+tc.spaceId+"/children", ""), tc.wantHTTP, tc.wantCode)
	}
}

// The coordinator's states of a child keep their wire labels.
func TestChildStatusString(t *testing.T) {
	for status, want := range map[space.ChildStatus]string{
		space.ChildStatusUnknown:         api.ChildStatusUnknown,
		space.ChildStatusActive:          api.ChildStatusActive,
		space.ChildStatusDeletionPending: api.ChildStatusDeletionPending,
		space.ChildStatusDeleted:         api.ChildStatusDeleted,
	} {
		if got := childStatusString(status); got != want || got != status.String() {
			t.Errorf("status %d: %q, want %q, the SDK's label %q", status, got, want, status.String())
		}
	}
}

// The parent-side routes answer what the child's ACL and the request
// itself refuse, beside the child-space sentinels.
func TestChildOpError_Mapping(t *testing.T) {
	for _, tc := range []struct {
		err       error
		wantHTTP  int
		wantCode  string
		wantField string
	}{
		{space.ErrInsufficientPermissions, http.StatusForbidden, "acl.forbidden", ""},
		{space.ErrAccountNotFound, http.StatusNotFound, "members.not_found", ""},
		{space.ErrSpaceUnknown, http.StatusNotFound, "space.not_found", ""},
		{space.ErrSpaceDeleted, http.StatusConflict, "space.deleted", ""},
		{space.ErrBadSpaceId, http.StatusBadRequest, "request.invalid_field", "childId"},
		{space.ErrBadIdentity, http.StatusBadRequest, "request.invalid_field", "newOwner"},
	} {
		wrapped := fmt.Errorf("spaceimpl: ChangeChildOwner: %w", tc.err)
		code, env := mapError(t, func(c echo.Context) error { return childOpError(c, wrapped, "s1", "newOwner") })
		if code != tc.wantHTTP || env.Error.Code != tc.wantCode {
			t.Errorf("childOpError(%v): %d %s, want %d %s", tc.err, code, env.Error.Code, tc.wantHTTP, tc.wantCode)
		}
		if got, _ := env.Error.Details["field"].(string); got != tc.wantField {
			t.Errorf("childOpError(%v): details %v, want field %q", tc.err, env.Error.Details, tc.wantField)
		}
	}
}

// A space the coordinator does not know, or holds as deleted or in
// deletion, answers on the children list and on the parent-side routes
// the codes of a space the account's own list lacks or holds deleted.
// The SDK wraps the coordinator's own error in its sentinel.
func TestChildSpace_CoordinatorUnknownOrDeleted(t *testing.T) {
	d, _ := newOfflineServer(t)
	mappers := map[string]func(echo.Context, error) error{
		"children list": func(c echo.Context, err error) error { return d.childrenError(c, err, "s1") },
		"parent side":   func(c echo.Context, err error) error { return childOpError(c, err, "s1", "identities") },
	}
	for _, tc := range []struct {
		sentinel, cause error
		wantHTTP        int
		wantCode        string
	}{
		{space.ErrSpaceUnknown, coordinatorproto.ErrSpaceNotExists, http.StatusNotFound, "space.not_found"},
		{space.ErrSpaceDeleted, coordinatorproto.ErrSpaceIsDeleted, http.StatusConflict, "space.deleted"},
		{space.ErrSpaceDeleted, coordinatorproto.ErrSpaceDeletionPending, http.StatusConflict, "space.deleted"},
	} {
		for name, mapper := range mappers {
			err := fmt.Errorf("spaceimpl: Op: %w: %w", tc.sentinel, tc.cause)
			code, env := mapError(t, func(c echo.Context) error { return mapper(c, err) })
			if code != tc.wantHTTP || env.Error.Code != tc.wantCode {
				t.Errorf("%s (%v): %d %s, want %d %s", name, tc.cause, code, env.Error.Code, tc.wantHTTP, tc.wantCode)
			}
			if got := env.Error.Details["spaceId"]; got != "s1" {
				t.Errorf("%s (%v): details %v, want the spaceId", name, tc.cause, env.Error.Details)
			}
		}
	}
}

// The parent-side members read carries identity, role and status and no
// profile, and always says whether a key rotation is pending.
func TestChildMembersToAPI(t *testing.T) {
	members := []space.ChildMember{
		{Identity: "A1", Permission: space.PermissionOwner, Status: space.MemberStatusActive},
		{Identity: "A2", Permission: space.PermissionNone, Status: space.MemberStatusRemoved},
	}
	for pending, want := range map[bool]string{
		true: `{"members":[{"identity":"A1","permission":"owner","status":"active"},` +
			`{"identity":"A2","permission":"none","status":"removed"}],"rotationPending":true}`,
		false: `{"members":[{"identity":"A1","permission":"owner","status":"active"},` +
			`{"identity":"A2","permission":"none","status":"removed"}],"rotationPending":false}`,
	} {
		body, err := json.Marshal(childMembersToAPI(members, pending))
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != want {
			t.Errorf("pending %v: %s, want %s", pending, body, want)
		}
	}
	if body, _ := json.Marshal(childMembersToAPI(nil, false)); string(body) != `{"members":[],"rotationPending":false}` {
		t.Errorf("no members: %s", body)
	}
}

// newIdentity returns the account identity of a fresh key.
func newIdentity(t *testing.T) string {
	t.Helper()
	_, pub, err := crypto.GenerateRandomEd25519KeyPair()
	if err != nil {
		t.Fatal(err)
	}
	return pub.Account()
}

// The parent-side routes take the child's id alone. Each refuses what
// the request and the account's own list rule out, and with no network
// in reach answers 503 and changes nothing.
func TestServer_ChildSpace_ParentSide(t *testing.T) {
	d, e := newOfflineServer(t)
	parent := createOrganization(t, e, "parent")
	plain := createSpace(t, e, "plain")
	child := createChild(t, e, parent, "child")
	member := newIdentity(t)
	remove := fmt.Sprintf(`{"identities":[%q]}`, member)
	handOver := fmt.Sprintf(`{"newOwner":%q,"oldOwnerPerm":"writer"}`, member)

	routes := []struct {
		name, method, suffix, body string
	}{
		{"members", http.MethodGet, "/members", ""},
		{"remove", http.MethodPost, "/acl/remove", remove},
		{"ownership", http.MethodPost, "/acl/ownership", handOver},
		{"delete", http.MethodDelete, "", ""},
	}
	for _, r := range routes {
		for _, tc := range []struct {
			name     string
			childId  string
			wantHTTP int
			wantCode string
		}{
			{"no network in reach", child.Id, http.StatusServiceUnavailable, "network.unreachable"},
			{"an organization", parent, http.StatusConflict, "space.not_child"},
			{"a space of type any.space", plain, http.StatusConflict, "space.not_child"},
			{"the tech space", d.sdk.TechSpaceId(), http.StatusConflict, "space.not_child"},
			{"not a space id", "not-a-space-id", http.StatusBadRequest, "request.invalid_field"},
		} {
			rec := doJSON(t, e, r.method, "/v1/children/"+tc.childId+r.suffix, r.body)
			expectError(t, r.name+": "+tc.name, rec, tc.wantHTTP, tc.wantCode)
		}
	}

	for _, tc := range []struct {
		name, suffix, body string
		wantHTTP           int
		wantCode           string
	}{
		{"remove nobody", "/acl/remove", `{"identities":[]}`, http.StatusBadRequest, "request.missing_field"},
		{"remove a malformed identity", "/acl/remove", `{"identities":["nope"]}`, http.StatusBadRequest, "request.invalid_field"},
		{"remove with an unknown key", "/acl/remove", `{"identity":"x"}`, http.StatusBadRequest, "request.unknown_field"},
		{"ownership without a new owner", "/acl/ownership", `{"oldOwnerPerm":"writer"}`, http.StatusBadRequest, "request.missing_field"},
		{"ownership to a malformed identity", "/acl/ownership", `{"newOwner":"nope","oldOwnerPerm":"writer"}`, http.StatusBadRequest, "request.invalid_field"},
	} {
		rec := doJSON(t, e, http.MethodPost, "/v1/children/"+child.Id+tc.suffix, tc.body)
		expectError(t, tc.name, rec, tc.wantHTTP, tc.wantCode)
	}

	// Nothing above reached the network, so the child is as it was.
	var got api.SpaceInfo
	rec := doJSON(t, e, http.MethodGet, "/v1/spaces/"+child.Id, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Status != api.SpaceStatusActive {
		t.Errorf("the child after the refused calls: %v %s, want it active", err, rec.Body.String())
	}
}

// The role the previous owner keeps is reader, writer or admin, on the
// ownership route of a space and on the parent-side one of a child. The
// server refuses any other value with a 400 before the ACL is asked.
func TestServer_Ownership_OldOwnerPerm(t *testing.T) {
	_, e := newOfflineServer(t)
	parent := createOrganization(t, e, "parent")
	child := createChild(t, e, parent, "child")
	member := newIdentity(t)

	for route, path := range map[string]string{
		"a space":              "/v1/spaces/" + parent + "/acl/ownership",
		"a child, parent side": "/v1/children/" + child.Id + "/acl/ownership",
	} {
		for _, tc := range []struct {
			name, oldOwnerPerm string
			wantCode           string
		}{
			{"omitted", "", "request.missing_field"},
			{"none", `"none"`, "request.invalid_field"},
			{"guest", `"guest"`, "request.invalid_field"},
			{"owner", `"owner"`, "request.invalid_field"},
			{"unknown", `"boss"`, "request.schema"},
		} {
			body := fmt.Sprintf(`{"newOwner":%q}`, member)
			if tc.oldOwnerPerm != "" {
				body = fmt.Sprintf(`{"newOwner":%q,"oldOwnerPerm":%s}`, member, tc.oldOwnerPerm)
			}
			rec := doJSON(t, e, http.MethodPost, path, body)
			expectError(t, route+": oldOwnerPerm "+tc.name, rec, http.StatusBadRequest, tc.wantCode)
		}
		// The three roles pass the check: what answers next is the ACL
		// or the network, never the request validation.
		for _, role := range []string{"reader", "writer", "admin"} {
			rec := doJSON(t, e, http.MethodPost, path, fmt.Sprintf(`{"newOwner":%q,"oldOwnerPerm":%q}`, member, role))
			if rec.Code == http.StatusBadRequest {
				t.Errorf("%s: oldOwnerPerm %s: %d %s, want it past the request validation", route, role, rec.Code, rec.Body.String())
			}
		}
	}
}

// A removal that names an identity twice is the request's fault on both
// removal routes: 400 with the list named, before the ACL is asked.
func TestServer_ACLRemove_DuplicateIdentities(t *testing.T) {
	_, e := newOfflineServer(t)
	parent := createOrganization(t, e, "parent")
	child := createChild(t, e, parent, "child")
	twice := newIdentity(t)
	body := fmt.Sprintf(`{"identities":[%q,%q,%q]}`, twice, newIdentity(t), twice)

	for route, path := range map[string]string{
		"a space":              "/v1/spaces/" + parent + "/acl/remove",
		"a child, parent side": "/v1/children/" + child.Id + "/acl/remove",
	} {
		rec := doJSON(t, e, http.MethodPost, path, body)
		expectError(t, route, rec, http.StatusBadRequest, "request.invalid_field")
		var env api.ErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if got := env.Error.Details["field"]; got != "identities" {
			t.Errorf("%s: details %v, want field identities", route, env.Error.Details)
		}
	}
}

// The routes that share a space (invite create, guest key, direct add)
// answer 409 space.not_pushed for a space whose first push has not
// landed. On a child, invite create and direct add answer the code of
// its recorded refusal, as retry-push does; the guest key and a direct
// add at the guest role answer 409 acl.no_guest_role. The errors are
// shaped as the SDK returns them.
func TestShareOpError_Mapping(t *testing.T) {
	refused := func(cause error, label string) error {
		return fmt.Errorf("acl: space %q is on no node, the coordinator refused it (%s): %w", "s1", label, cause)
	}
	for _, tc := range []struct {
		err      error
		wantHTTP int
		wantCode string
	}{
		{refused(space.ErrParentSpaceNotAvailable, "parent_not_available"), http.StatusConflict, "space.parent_not_available"},
		{refused(space.ErrParentSpaceDeleted, "parent_deleted"), http.StatusConflict, "space.parent_deleted"},
		{refused(space.ErrParentSpaceInvalid, "parent_invalid"), http.StatusConflict, "space.parent_invalid"},
		{refused(space.ErrParentPermissionDenied, "parent_permission_denied"), http.StatusForbidden, "space.parent_permission_denied"},
		{refused(space.ErrChildSpacesLimitReached, "child_limit_reached"), http.StatusConflict, "space.child_limit_reached"},
		{fmt.Errorf("acl: make shareable (after %d attempts): %w: %w", 35, space.ErrSpaceUnknown, coordinatorproto.ErrSpaceNotExists),
			http.StatusConflict, "space.not_pushed"},
		{fmt.Errorf("acl: %s: space %q of type %s: %w", "CreateGuestKey", "s1", space.SpaceTypeOrganizationSpace, space.ErrNoGuestRole),
			http.StatusConflict, "acl.no_guest_role"},
	} {
		// "" is a call that takes no identities; accounts is the direct add.
		for _, field := range []string{"", "accounts"} {
			rec, env := mapErrorReply(t, func(c echo.Context) error {
				return shareOpError(c, tc.err, field, map[string]any{"spaceId": "s1"})
			})
			if rec.Code != tc.wantHTTP || env.Error.Code != tc.wantCode {
				t.Errorf("shareOpError(%v, %q): %d %s, want %d %s", tc.err, field, rec.Code, env.Error.Code, tc.wantHTTP, tc.wantCode)
			}
			if got := env.Error.Details["spaceId"]; got != "s1" {
				t.Errorf("shareOpError(%v, %q): details %v, want the spaceId", tc.err, field, env.Error.Details)
			}
			// Only space.not_pushed says when to call again.
			wantRetry := ""
			if tc.wantCode == "space.not_pushed" {
				wantRetry = "30"
			}
			if got := rec.Header().Get("Retry-After"); got != wantRetry {
				t.Errorf("shareOpError(%v, %q): Retry-After %q, want %q", tc.err, field, got, wantRetry)
			}
		}
	}
}

// A share call whose own time ends its wait for the first push answers
// as the SDK's own wait does: the SDK returns ErrSpaceUnknown with the
// context error in the chain. Past the wait the call's time cuts
// nothing: the SDK gives the call one minute, a request that publishes
// 30 seconds of it, and one that is not answered is 503 with no
// Retry-After. A network that cannot be reached is 503
// network.unreachable, in the wait and past it. The errors are shaped
// as the SDK returns them.
func TestShareOpError_WaitAndNetwork(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		wantHTTP  int
		wantCode  string
		wantRetry string
	}{
		{"the wait for the first push", fmt.Errorf("acl: make shareable: %w: %w", space.ErrSpaceUnknown, context.DeadlineExceeded),
			http.StatusConflict, "space.not_pushed", "30"},
		{"an invite record not answered", fmt.Errorf("acl: publish invite: %w", context.DeadlineExceeded),
			http.StatusServiceUnavailable, "server.unavailable", ""},
		{"a guest account record not answered", fmt.Errorf("acl: add guest account: %w", context.DeadlineExceeded),
			http.StatusServiceUnavailable, "server.unavailable", ""},
		{"no coordinator in reach", fmt.Errorf("acl: make shareable: %w", anynet.ErrUnableToConnect),
			http.StatusServiceUnavailable, "network.unreachable", ""},
		{"no node in reach for the record", fmt.Errorf("acl: publish invite: %w", anynet.ErrUnableToConnect),
			http.StatusServiceUnavailable, "network.unreachable", ""},
	} {
		for _, field := range []string{"", "accounts"} {
			rec, env := mapErrorReply(t, func(c echo.Context) error {
				return shareOpError(c, tc.err, field, map[string]any{"spaceId": "s1"})
			})
			if rec.Code != tc.wantHTTP || env.Error.Code != tc.wantCode {
				t.Errorf("%s (%q): %d %s, want %d %s", tc.name, field, rec.Code, env.Error.Code, tc.wantHTTP, tc.wantCode)
			}
			if got := rec.Header().Get("Retry-After"); got != tc.wantRetry {
				t.Errorf("%s (%q): Retry-After %q, want %q", tc.name, field, got, tc.wantRetry)
			}
		}
	}
}

// A direct add that names a member is 409 acl.already_member, with no
// Retry-After: the SDK refuses the whole batch, from this device's copy
// of the ACL or on the network's refusal of a record that arrived
// meanwhile. The errors are shaped as the SDK returns them.
func TestShareOpError_AlreadyMember(t *testing.T) {
	for name, err := range map[string]error{
		"a member in this device's ACL":   fmt.Errorf("acl: AddAccounts: %w: %w", space.ErrAlreadyMember, list.ErrDuplicateAccounts),
		"a member the network knows of":   fmt.Errorf("acl: AddAccounts: %w: %w", space.ErrAlreadyMember, fmt.Errorf("add accounts: %w", list.ErrDuplicateAccounts)),
		"the sentinel with no cause":      fmt.Errorf("acl: AddAccounts: %w", space.ErrAlreadyMember),
		"the sentinel under a publish op": fmt.Errorf("acl: publish: %w", fmt.Errorf("acl: AddAccounts: %w", space.ErrAlreadyMember)),
	} {
		rec, env := mapErrorReply(t, func(c echo.Context) error {
			return shareOpError(c, err, "accounts", map[string]any{"spaceId": "s1"})
		})
		assert.Equal(t, http.StatusConflict, rec.Code, name)
		assert.Equal(t, "acl.already_member", env.Error.Code, name)
		assert.Equal(t, "s1", env.Error.Details["spaceId"], name)
		assert.Contains(t, env.Error.Message, "nobody of the batch is added", name)
		assert.Empty(t, rec.Header().Get("Retry-After"), name)
	}
}

// POST …/acl/add of a batch that names a member answers 409
// acl.already_member with no network in reach: the check reads this
// device's copy of the ACL before any request, and nobody of the batch
// is added.
func TestServer_ACLAdd_AlreadyMember(t *testing.T) {
	_, e := newOfflineServer(t)
	id := createSpace(t, e, "plain")
	var acc api.AccountResponse
	decodeGet(t, e, "/v1/account", &acc)
	require.NotEmpty(t, acc.Id)

	other := newIdentity(t)
	for name, accounts := range map[string][]api.ACLAddAccount{
		"the member alone":              {{Identity: acc.Id, Permission: api.SpacePermissionWriter}},
		"the member after another":      {{Identity: other, Permission: api.SpacePermissionReader}, {Identity: acc.Id, Permission: api.SpacePermissionReader}},
		"the member before another one": {{Identity: acc.Id, Permission: api.SpacePermissionReader}, {Identity: other, Permission: api.SpacePermissionReader}},
	} {
		body, err := json.Marshal(api.ACLAddRequest{Accounts: accounts})
		require.NoError(t, err)
		rec := doJSON(t, e, http.MethodPost, "/v1/spaces/"+id+"/acl/add", string(body))
		expectError(t, name, rec, http.StatusConflict, "acl.already_member")
		assert.Empty(t, rec.Header().Get("Retry-After"), name)
	}

	// An add that names no member reaches the network, which is out of
	// reach.
	body, err := json.Marshal(api.ACLAddRequest{Accounts: []api.ACLAddAccount{{Identity: other, Permission: api.SpacePermissionReader}}})
	require.NoError(t, err)
	expectUnreachable(t, "an add of an account that is no member", id, doJSON(t, e, http.MethodPost, "/v1/spaces/"+id+"/acl/add", string(body)))
}

// A direct add that names one account twice is the request's fault:
// 400 with the list named. The error is shaped as the SDK returns it.
func TestShareOpError_AccountNamedTwice(t *testing.T) {
	err := fmt.Errorf("acl: AddAccounts: an account is named twice: %w", space.ErrDuplicateAccounts)
	code, env := mapError(t, func(c echo.Context) error {
		return shareOpError(c, err, "accounts", map[string]any{"spaceId": "s1"})
	})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "request.invalid_field", env.Error.Code)
	assert.Equal(t, "accounts", env.Error.Details["field"])
	assert.Equal(t, "an identity is listed more than once", env.Error.Message)
}

// POST …/acl/add of a batch that names one account twice answers 400
// request.invalid_field with no network in reach, and 409
// acl.already_member when that account is a member. Nobody is added.
func TestServer_ACLAdd_AccountNamedTwice(t *testing.T) {
	_, e := newOfflineServer(t)
	id := createSpace(t, e, "plain")
	var acc api.AccountResponse
	decodeGet(t, e, "/v1/account", &acc)
	require.NotEmpty(t, acc.Id)
	add := func(identities ...string) *httptest.ResponseRecorder {
		accounts := make([]api.ACLAddAccount, 0, len(identities))
		for _, identity := range identities {
			accounts = append(accounts, api.ACLAddAccount{Identity: identity, Permission: api.SpacePermissionReader})
		}
		body, err := json.Marshal(api.ACLAddRequest{Accounts: accounts})
		require.NoError(t, err)
		return doJSON(t, e, http.MethodPost, "/v1/spaces/"+id+"/acl/add", string(body))
	}

	twice := newIdentity(t)
	rec := add(twice, newIdentity(t), twice)
	expectError(t, "an account named twice", rec, http.StatusBadRequest, "request.invalid_field")
	var env api.ErrorEnvelope
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
	assert.Equal(t, "accounts", env.Error.Details["field"])

	expectError(t, "a member named twice", add(acc.Id, acc.Id), http.StatusConflict, "acl.already_member")

	var members api.MembersListResponse
	decodeGet(t, e, "/v1/spaces/"+id+"/members", &members)
	assert.Len(t, members.Members, 1, "nobody of a refused batch is added")
}

// shareRoutes is the three routes that share the space id, with a body
// that passes their own checks.
func shareRoutes(t *testing.T, id string) []struct{ name, path, body string } {
	t.Helper()
	return []struct{ name, path, body string }{
		{"invite create", "/v1/spaces/" + id + "/invites", ""},
		{"guest key", "/v1/spaces/" + id + "/guest-key", ""},
		{"direct add", "/v1/spaces/" + id + "/acl/add", fmt.Sprintf(`{"accounts":[{"identity":%q,"permission":"reader"}]}`, newIdentity(t))},
	}
}

// expectUnreachable asserts 503 network.unreachable with the space
// named and no Retry-After.
func expectUnreachable(t *testing.T, what, id string, rec *httptest.ResponseRecorder) {
	t.Helper()
	var env api.ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("%s: %v: %s", what, err, rec.Body.String())
	}
	if rec.Code != http.StatusServiceUnavailable || env.Error.Code != "network.unreachable" || env.Error.Details["spaceId"] != id {
		t.Errorf("%s: %d %s, want 503 network.unreachable naming the space", what, rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Retry-After"); got != "" {
		t.Errorf("%s: Retry-After %q, want none", what, got)
	}
}

// With no coordinator in reach the routes that share a space answer 503
// network.unreachable at once.
func TestServer_ShareRoutes_NoNetwork(t *testing.T) {
	_, e := newOfflineServer(t)
	id := createSpace(t, e, "plain")
	for _, r := range shareRoutes(t, id) {
		expectUnreachable(t, r.name, id, doJSON(t, e, http.MethodPost, r.path, r.body))
	}
}

// The routes that share a space give the SDK's wait shareTimeout: on a
// network that takes the connection and never answers, each replies
// once that time is over, with 503 network.unreachable and not with
// 409 space.not_pushed, which no coordinator has said.
func TestServer_ShareRoutes_Timeout(t *testing.T) {
	prev := shareTimeout
	shareTimeout = 50 * time.Millisecond
	defer func() { shareTimeout = prev }()

	_, e := newSilentServer(t)
	id := createSpace(t, e, "plain")
	for _, r := range shareRoutes(t, id) {
		start := time.Now()
		rec := doJSON(t, e, http.MethodPost, r.path, r.body)
		// Left to the network's own timeouts the call takes far longer.
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%s: answered after %v, want it within the %v of the call", r.name, took, shareTimeout)
		}
		expectUnreachable(t, r.name, id, rec)
	}
}

// The mapper of POST /v1/account/deletion answers the coordinator's
// refusal for a child space of another account with 409
// space.has_children and what the caller does first. It checks the
// mapping alone, with the error shaped as the SDK returns it: the
// refusal itself is the coordinator's.
func TestAccountDeletionError_HasChildren(t *testing.T) {
	rec, env := mapErrorReply(t, func(c echo.Context) error {
		return accountDeletionError(c, fmt.Errorf("anysyncsdk: RequestDeletion: %w", space.ErrSpaceHasChildren))
	})
	if rec.Code != http.StatusConflict || env.Error.Code != "space.has_children" {
		t.Fatalf("%d %s, want 409 space.has_children", rec.Code, rec.Body.String())
	}
	for _, want := range []string{"child space of another account", "delete those children", "another owner", "nothing was changed"} {
		if !strings.Contains(env.Error.Message, want) {
			t.Errorf("message %q does not say %q", env.Error.Message, want)
		}
	}
	// The generic mapper words the refusal for the delete of one space.
	_, generic := mapErrorReply(t, func(c echo.Context) error {
		return sdkOpError(c, space.ErrSpaceHasChildren, nil)
	})
	if generic.Error.Code != "space.has_children" || generic.Error.Message == env.Error.Message {
		t.Errorf("generic mapper: %+v, want the same code with the message of a space's delete", generic.Error)
	}
	if len(env.Error.Details) != 0 {
		t.Errorf("details = %v, want none: the coordinator names no space", env.Error.Details)
	}
}

// An organization and its child spaces have no guest role: the routes
// that would let an account in as a guest answer 409 acl.no_guest_role,
// with no network and for the whole batch. A request that names no
// guest role is past that check.
func TestServer_NoGuestRole(t *testing.T) {
	_, e := newOfflineServer(t)
	org := createOrganization(t, e, "org")
	child := createChild(t, e, org, "child").Id
	member, other := newIdentity(t), newIdentity(t)

	add := func(perms ...string) string {
		var req api.ACLAddRequest
		for i, perm := range perms {
			req.Accounts = append(req.Accounts, api.ACLAddAccount{Identity: []string{member, other}[i], Permission: perm})
		}
		body, _ := json.Marshal(req)
		return string(body)
	}
	change := func(perms ...string) string {
		var req api.ACLChangePermissionsRequest
		for i, perm := range perms {
			req.Changes = append(req.Changes, api.ACLPermissionChange{Identity: []string{member, other}[i], Permission: perm})
		}
		body, _ := json.Marshal(req)
		return string(body)
	}
	accept := func(perm string) string {
		return fmt.Sprintf(`{"requestRecordId":"bafyreirequest","permission":%q}`, perm)
	}

	for what, id := range map[string]string{"an organization": org, "a child space": child} {
		for _, r := range []struct{ name, method, suffix, body string }{
			{"guest key", http.MethodPost, "/guest-key", ""},
			{"guest key revoke", http.MethodDelete, "/guest-key", ""},
			{"direct add of a guest", http.MethodPost, "/acl/add", add("guest")},
			{"direct add of a writer and a guest", http.MethodPost, "/acl/add", add("writer", "guest")},
			{"permission change to guest", http.MethodPost, "/acl/permissions", change("guest")},
			{"permission change to reader and to guest", http.MethodPost, "/acl/permissions", change("reader", "guest")},
			{"accept as a guest", http.MethodPost, "/acl/accept", accept("guest")},
		} {
			rec := doJSON(t, e, r.method, "/v1/spaces/"+id+r.suffix, r.body)
			expectError(t, what+": "+r.name, rec, http.StatusConflict, "acl.no_guest_role")
			var env api.ErrorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatal(err)
			}
			if got := env.Error.Details["spaceId"]; got != id {
				t.Errorf("%s: %s: details %v, want the spaceId", what, r.name, env.Error.Details)
			}
		}
		// Past the check, the ACL answers for the identity it does not hold.
		rec := doJSON(t, e, http.MethodPost, "/v1/spaces/"+id+"/acl/permissions", change("reader"))
		expectError(t, what+": permission change to reader", rec, http.StatusNotFound, "members.not_found")
	}

	// A space of type any.space has the guest role.
	plain := createSpace(t, e, "plain")
	rec := doJSON(t, e, http.MethodPost, "/v1/spaces/"+plain+"/acl/permissions", change("guest"))
	expectError(t, "any.space: permission change to guest", rec, http.StatusNotFound, "members.not_found")
}

// rowSpace is a space of which a mapper reads the id and the row.
type rowSpace struct {
	space.Space
	info space.SpaceInfo
}

func (s rowSpace) Id() string            { return s.info.Id }
func (s rowSpace) Info() space.SpaceInfo { return s.info }

// A child the coordinator does not accept for its creator's limit of
// spaces answers 409 acl.limit_reached in the words of that limit:
// retry-push, and invite create and direct add on a child whose row
// holds space_limit_reached. The same sentinel on a space with another
// row is the plan limit of the owner. The errors are shaped as the SDK
// returns them.
func TestSpacesLimit_Mapping(t *testing.T) {
	const spaces, plan = "limit of spaces for one account", "the space owner's plan"
	refusedChild := fmt.Errorf("acl: space %q is on no node, the coordinator refused it (%s): %w",
		"s1", space.RefusalSpaceLimitReached, space.ErrCoordinatorLimitReached)
	planLimit := fmt.Errorf("acl: make shareable: %w", space.ErrCoordinatorLimitReached)
	row := func(r space.Refusal) rowSpace {
		return rowSpace{info: space.SpaceInfo{Id: "s1", Status: space.StatusActive, Refusal: r}}
	}
	for _, tc := range []struct {
		name   string
		mapper func(echo.Context) error
		want   string
	}{
		{"retry-push refused again", func(c echo.Context) error {
			return retryPushError(c, fmt.Errorf("spaceimpl: RetryPush: %w", coordinatorproto.ErrSpaceLimitReached), "s1", nil)
		}, spaces},
		{"the children list of the refused child", func(c echo.Context) error {
			return unpushedSpaceError(c, row(space.RefusalSpaceLimitReached).info)
		}, spaces},
		{"invite create on the refused child", func(c echo.Context) error {
			return shareError(c, row(space.RefusalSpaceLimitReached), refusedChild, "")
		}, spaces},
		{"direct add on the refused child", func(c echo.Context) error {
			return shareError(c, row(space.RefusalSpaceLimitReached), refusedChild, "accounts")
		}, spaces},
		{"the first share of a space past the owner's plan", func(c echo.Context) error {
			return shareError(c, row(space.RefusalNone), planLimit, "")
		}, plan},
		{"a direct add past the owner's plan on a child refused for another check", func(c echo.Context) error {
			return shareError(c, row(space.RefusalChildLimitReached), planLimit, "accounts")
		}, plan},
	} {
		rec, env := mapErrorReply(t, tc.mapper)
		assert.Equal(t, http.StatusConflict, rec.Code, tc.name)
		assert.Equal(t, "acl.limit_reached", env.Error.Code, tc.name)
		assert.Contains(t, env.Error.Message, tc.want, tc.name)
		assert.Equal(t, "s1", env.Error.Details["spaceId"], tc.name)
		assert.Empty(t, rec.Header().Get("Retry-After"), tc.name)
	}

	// Any other error of a sharing call reads the same with the row.
	rec, env := mapErrorReply(t, func(c echo.Context) error {
		return shareError(c, row(space.RefusalSpaceLimitReached),
			fmt.Errorf("acl: make shareable: %w: %w", space.ErrSpaceUnknown, context.DeadlineExceeded), "")
	})
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Equal(t, "space.not_pushed", env.Error.Code)
	assert.Equal(t, "30", rec.Header().Get("Retry-After"))
}

// Retry-push answers by the request first: one that has itself ended
// is 503 server.unavailable, whatever the SDK returned. For a request
// that lives, every outcome the SDK reads as offline is 503
// network.unreachable, also with a context error in the chain, which a
// node that did not answer in its time leaves there. Only the nodes'
// answer that they miss the parent is 409 space.parent_not_available.
// The errors are shaped as the SDK returns them.
func TestRetryPushError_NoAnswer(t *testing.T) {
	offline := func(cause error) error {
		return fmt.Errorf("spaceimpl: RetryPush: %w: %w", space.ErrOffline,
			fmt.Errorf("no answer of the nodes for its parent %s: %w", "p1", cause))
	}
	missing := fmt.Errorf("spaceimpl: RetryPush: %w",
		fmt.Errorf("the network does not hold its parent %s yet: %w", "p1", coordinatorproto.ErrParentSpaceNotAvailable))
	for _, tc := range []struct {
		name     string
		err      error
		ended    bool
		wantHTTP int
		wantCode string
	}{
		{"no node in reach", offline(anynet.ErrUnableToConnect), false,
			http.StatusServiceUnavailable, "network.unreachable"},
		{"a node that did not answer in its time", offline(fmt.Errorf("%w: %w", anynet.ErrUnableToConnect, context.DeadlineExceeded)), false,
			http.StatusServiceUnavailable, "network.unreachable"},
		{"a node whose turn was cancelled", offline(fmt.Errorf("%w: %w", anynet.ErrUnableToConnect, context.Canceled)), false,
			http.StatusServiceUnavailable, "network.unreachable"},
		{"a node that failed", offline(fmt.Errorf("%w: %w", anynet.ErrUnableToConnect, errors.New("drpc: stream closed"))), false,
			http.StatusServiceUnavailable, "network.unreachable"},
		{"no coordinator in reach", fmt.Errorf("spaceimpl: RetryPush: %w: %w", space.ErrOffline, anynet.ErrUnableToConnect), false,
			http.StatusServiceUnavailable, "network.unreachable"},
		{"the nodes answered that they miss the parent", missing, false,
			http.StatusConflict, "space.parent_not_available"},
		{"a context error with no offline sentinel", fmt.Errorf("spaceimpl: RetryPush: %w", context.Canceled), false,
			http.StatusServiceUnavailable, "server.unavailable"},
		{"a request that ended with no node in reach", offline(anynet.ErrUnableToConnect), true,
			http.StatusServiceUnavailable, "server.unavailable"},
		{"a request that ended while a node was asked", offline(fmt.Errorf("%w: %w", anynet.ErrUnableToConnect, context.Canceled)), true,
			http.StatusServiceUnavailable, "server.unavailable"},
		{"a request that ended while the coordinator was asked", fmt.Errorf("spaceimpl: RetryPush: %w", context.Canceled), true,
			http.StatusServiceUnavailable, "server.unavailable"},
		{"a request that ended on the nodes' answer", missing, true,
			http.StatusServiceUnavailable, "server.unavailable"},
	} {
		code, env := mapError(t, func(c echo.Context) error {
			if tc.ended {
				ctx, cancel := context.WithCancel(c.Request().Context())
				cancel()
				c.SetRequest(c.Request().WithContext(ctx))
			}
			return retryPushError(c, tc.err, "s1", nil)
		})
		assert.Equal(t, tc.wantHTTP, code, tc.name)
		assert.Equal(t, tc.wantCode, env.Error.Code, tc.name)
		if tc.wantCode == "network.unreachable" {
			assert.Contains(t, env.Error.Message, "nothing was changed", tc.name)
			assert.Equal(t, "s1", env.Error.Details["spaceId"], tc.name)
		}
	}
}

// Retry-push for an account the coordinator accepts no space of is 409
// account.deletion_pending when the deletion state this device keeps
// reads pending, and 409 account.deleted otherwise: a deleted account,
// and a state that is none or reads active, which has not read the
// deletion yet. The error is shaped as the SDK returns it.
func TestRetryPushError_AccountDeleted(t *testing.T) {
	err := fmt.Errorf("spaceimpl: RetryPush: %w: %w", space.ErrAccountDeleted, coordinatorproto.ErrAccountIsDeleted)
	state := func(s space.AccountDeletionState) *space.AccountDeletion {
		return &space.AccountDeletion{State: s}
	}
	for _, tc := range []struct {
		name     string
		deletion *space.AccountDeletion
		wantCode string
		wantText string
	}{
		{"a pending deletion", state(space.AccountDeletionPending), api.ErrAccountDeletionPending, "reverts the deletion"},
		{"a deleted account", state(space.AccountDeleted), api.ErrAccountDeleted, "deleted on the network"},
		{"a state that reads active", state(space.AccountActive), api.ErrAccountDeleted, "has not read that yet"},
		{"no state", nil, api.ErrAccountDeleted, "has not read that yet"},
	} {
		code, env := mapError(t, func(c echo.Context) error { return retryPushError(c, err, "s1", tc.deletion) })
		assert.Equal(t, http.StatusConflict, code, tc.name)
		assert.Equal(t, tc.wantCode, env.Error.Code, tc.name)
		assert.Contains(t, env.Error.Message, tc.wantText, tc.name)
		assert.Contains(t, env.Error.Message, "refusal is unchanged", tc.name)
		assert.Equal(t, "s1", env.Error.Details["spaceId"], tc.name)
	}

	// An id that is not a space id stays the caller's 400.
	code, env := mapError(t, func(c echo.Context) error {
		return retryPushError(c, fmt.Errorf("spaceimpl: %w", space.ErrBadSpaceId), "s1", nil)
	})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "request.invalid_field", env.Error.Code)
	assert.Equal(t, "spaceId", env.Error.Details["field"])
}

// An active space of the account that is on no node answers the code of
// the refusal its row holds, and space.not_pushed with none.
func TestUnpushedSpaceError(t *testing.T) {
	for _, tc := range []struct {
		refusal  space.Refusal
		wantHTTP int
		wantCode string
	}{
		{space.RefusalNone, http.StatusConflict, "space.not_pushed"},
		{space.RefusalParentNotAvailable, http.StatusConflict, "space.parent_not_available"},
		{space.RefusalParentDeleted, http.StatusConflict, "space.parent_deleted"},
		{space.RefusalParentInvalid, http.StatusConflict, "space.parent_invalid"},
		{space.RefusalParentPermissionDenied, http.StatusForbidden, "space.parent_permission_denied"},
		{space.RefusalChildLimitReached, http.StatusConflict, "space.child_limit_reached"},
		{space.RefusalSpaceLimitReached, http.StatusConflict, "acl.limit_reached"},
	} {
		code, env := mapError(t, func(c echo.Context) error {
			return unpushedSpaceError(c, space.SpaceInfo{Id: "s1", Status: space.StatusActive, Refusal: tc.refusal})
		})
		if code != tc.wantHTTP || env.Error.Code != tc.wantCode {
			t.Errorf("refusal %q: %d %s, want %d %s", tc.refusal, code, env.Error.Code, tc.wantHTTP, tc.wantCode)
		}
		if got := env.Error.Details["spaceId"]; got != "s1" {
			t.Errorf("refusal %q: details %v, want the spaceId", tc.refusal, env.Error.Details)
		}
	}
}

// Invite create, direct add and the guest key routes on a space this
// device cannot open: a refused child, which no node holds, answers the
// code of the refusal on its row. A row with no refusal, a row that is
// not active and any other error of the open answer as the space mapper
// does. The errors are shaped as the SDK returns them.
func TestUnopenedSpaceError(t *testing.T) {
	unavailable := fmt.Errorf("%w: %w", space.ErrSpaceNotAvailable,
		fmt.Errorf("spaceimpl: load space %q: %w", "s1", errors.New("space is missing")))
	row := func(st space.Status, r space.Refusal) space.SpaceInfo {
		return space.SpaceInfo{Id: "s1", Status: st, Refusal: r}
	}
	for _, tc := range []struct {
		refusal  space.Refusal
		wantHTTP int
		wantCode string
	}{
		{space.RefusalParentNotAvailable, http.StatusConflict, "space.parent_not_available"},
		{space.RefusalParentDeleted, http.StatusConflict, "space.parent_deleted"},
		{space.RefusalParentInvalid, http.StatusConflict, "space.parent_invalid"},
		{space.RefusalParentPermissionDenied, http.StatusForbidden, "space.parent_permission_denied"},
		{space.RefusalChildLimitReached, http.StatusConflict, "space.child_limit_reached"},
		{space.RefusalSpaceLimitReached, http.StatusConflict, "acl.limit_reached"},
	} {
		code, env := mapError(t, func(c echo.Context) error {
			return unopenedSpaceError(c, unavailable, "s1", row(space.StatusActive, tc.refusal))
		})
		assert.Equal(t, tc.wantHTTP, code, tc.refusal.String())
		assert.Equal(t, tc.wantCode, env.Error.Code, tc.refusal.String())
		assert.Equal(t, "s1", env.Error.Details["spaceId"], tc.refusal.String())
	}

	refused := row(space.StatusActive, space.RefusalParentDeleted)
	for _, tc := range []struct {
		name string
		err  error
		row  space.SpaceInfo
	}{
		{"a row with no refusal", unavailable, row(space.StatusActive, space.RefusalNone)},
		{"no row", unavailable, space.SpaceInfo{}},
		{"a refused row that is not active", unavailable, row(space.StatusDeleted, space.RefusalParentDeleted)},
		{"a request that ended during the open", fmt.Errorf("spaceimpl: load space %q: %w", "s1", context.Canceled), refused},
		{"a deleted space", fmt.Errorf("spaceimpl: space %q: %w", "s1", space.ErrSpaceDeleted), refused},
		{"a space the account does not hold", fmt.Errorf("spaceimpl: %w %q", space.ErrSpaceUnknown, "s1"), refused},
	} {
		wantHTTP, want := mapError(t, func(c echo.Context) error { return spaceError(c, tc.err, "s1") })
		code, env := mapError(t, func(c echo.Context) error { return unopenedSpaceError(c, tc.err, "s1", tc.row) })
		assert.Equal(t, wantHTTP, code, tc.name)
		assert.Equal(t, want.Error.Code, env.Error.Code, tc.name)
		assert.NotEqual(t, "space.parent_deleted", env.Error.Code, tc.name)
	}
}

// A refusal for the account's permissions answers 403 acl.forbidden
// from the SDK's sentinel, with the mapper's own message, and from the
// text of the network's refusal, which arrives untyped.
func TestAclOpError_InsufficientPermissions(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		typed bool
	}{
		{"the SDK's sentinel", fmt.Errorf("spaceimpl: RemoveAccounts: %w", space.ErrInsufficientPermissions), true},
		{"the network's refusal as text", errors.New("spaceimpl: RemoveChildMembers: insufficient permissions"), false},
	} {
		code, env := mapError(t, func(c echo.Context) error {
			return aclOpError(c, tc.err, map[string]any{"spaceId": "s1"})
		})
		if code != http.StatusForbidden || env.Error.Code != "acl.forbidden" {
			t.Errorf("%s: %d %s, want 403 acl.forbidden", tc.name, code, env.Error.Code)
		}
		if raw := env.Error.Message == tc.err.Error(); raw == tc.typed {
			t.Errorf("%s: message %q, want the mapper's own message only for the sentinel", tc.name, env.Error.Message)
		}
	}
}

// The children list of a space the coordinator does not know: a space
// the account holds as active has not reached the network yet; one it
// deleted or does not hold is no space of the account.
func TestSpaceChildren_UnknownToTheCoordinator(t *testing.T) {
	d, e := newOfflineServer(t)
	parent := createOrganization(t, e, "parent")
	deleted := createSpace(t, e, "deleted")
	if rec := doJSON(t, e, http.MethodDelete, "/v1/spaces/"+deleted, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete a space: %d %s", rec.Code, rec.Body.String())
	}
	unknown := fmt.Errorf("spaceimpl: Children: %w: %w", space.ErrSpaceUnknown, coordinatorproto.ErrSpaceNotExists)
	for _, tc := range []struct {
		name, id string
		wantHTTP int
		wantCode string
	}{
		{"a space the account holds as active", parent, http.StatusConflict, "space.not_pushed"},
		{"a space the account deleted", deleted, http.StatusNotFound, "space.not_found"},
		{"a space the account does not hold", unknownSpaceId(parent), http.StatusNotFound, "space.not_found"},
	} {
		code, env := mapError(t, func(c echo.Context) error { return d.childrenError(c, unknown, tc.id) })
		if code != tc.wantHTTP || env.Error.Code != tc.wantCode {
			t.Errorf("%s: %d %s, want %d %s", tc.name, code, env.Error.Code, tc.wantHTTP, tc.wantCode)
		}
		if got := env.Error.Details["spaceId"]; got != tc.id {
			t.Errorf("%s: details %v, want the spaceId", tc.name, env.Error.Details)
		}
	}
}

// What the coordinator answers for a space it knows maps to a code: the
// children list of a parent whose ACL is not on the network yet, and
// the delete of an active top-level space of another account.
// On such a space the two ACL routes answer for its ACL. The errors are
// shaped as the SDK returns them; the network's refusal of a record
// arrives as text only.
func TestChildSpace_CoordinatorKnowsTheSpace(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mapper   func(echo.Context) error
		wantHTTP int
		wantCode string
	}{
		{"children of a parent whose ACL is not on the network", func(c echo.Context) error {
			return spaceError(c, fmt.Errorf("spaceimpl: Children: %w", space.ErrParentSpaceNotAvailable), "s1")
		}, http.StatusConflict, "space.parent_not_available"},
		{"delete of another account's top-level space", func(c echo.Context) error {
			err := fmt.Errorf("spaceimpl: DeleteChild: space %q: %w: %w", "s1", space.ErrNotChildSpace, coordinatorproto.ErrSpaceIsCreated)
			return childOpError(c, err, "s1", "")
		}, http.StatusConflict, "space.not_child"},
		{"removal of a member of another account's top-level space, refused by the network", func(c echo.Context) error {
			return childOpError(c, errors.New("spaceimpl: RemoveChildMembers: insufficient permissions"), "s1", "identities")
		}, http.StatusForbidden, "acl.forbidden"},
		{"owner change to an identity that is no account of the space", func(c echo.Context) error {
			return childOpError(c, fmt.Errorf("spaceimpl: ChangeChildOwner: %w", space.ErrAccountNotFound), "s1", "newOwner")
		}, http.StatusNotFound, "members.not_found"},
	} {
		code, env := mapError(t, tc.mapper)
		if code != tc.wantHTTP || env.Error.Code != tc.wantCode {
			t.Errorf("%s: %d %s, want %d %s", tc.name, code, env.Error.Code, tc.wantHTTP, tc.wantCode)
		}
		if got := env.Error.Details["spaceId"]; got != "s1" {
			t.Errorf("%s: details %v, want the spaceId", tc.name, env.Error.Details)
		}
	}
}
