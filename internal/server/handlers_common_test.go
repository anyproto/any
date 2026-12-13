package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any-sync-sdk/space"

	"github.com/anyproto/any/internal/api"
)

// Read-state marks racing a space delete return ErrSpaceNotTracked —
// pin the 404 mapping so it never regresses to 500.
func TestSdkOpError_SpaceNotTracked(t *testing.T) {
	e := echo.New()
	rec := httptest.NewRecorder()
	c := e.NewContext(httptest.NewRequest(http.MethodPost, "/", nil), rec)
	if err := sdkOpError(c, fmt.Errorf("mark read: %w", space.ErrSpaceNotTracked), nil); err != nil {
		t.Fatalf("sdkOpError returned %v", err)
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
	if got := errEnvCode(t, rec.Body.Bytes()); got != "space.not_found" {
		t.Errorf("code = %q, want space.not_found", got)
	}
}

// The CRDT version refusal maps to one conflict code on both the
// write path and the boot path, distinguishing account-scoped from
// space-scoped refusals in message and details.
func TestSdkOpError_CRDTVersionNewer(t *testing.T) {
	e := echo.New()
	newer := &space.CRDTVersionNewerError{Stored: 3, Supported: 2}
	for name, fn := range map[string]func(c echo.Context) error{
		"write": func(c echo.Context) error {
			return sdkOpError(c, fmt.Errorf("modify: %w", newer), map[string]any{"spaceId": "s"})
		},
		"space": func(c echo.Context) error {
			return spaceError(c, fmt.Errorf("create: %w", newer), "s")
		},
		"boot": func(c echo.Context) error { return (&deps{}).authBootError(c, fmt.Errorf("open sdk: %w", newer)) },
	} {
		rec := httptest.NewRecorder()
		c := e.NewContext(httptest.NewRequest(http.MethodPost, "/", nil), rec)
		require.NoError(t, fn(c), name)
		require.Equal(t, http.StatusConflict, rec.Code, name)
		var env api.ErrorEnvelope
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env), name)
		assert.Equal(t, "sdk.crdt_version_newer", env.Error.Code, name)
		assert.Contains(t, env.Error.Message, "the account's data", name)
		assert.Equal(t, float64(3), env.Error.Details["stored"], name)
		assert.Equal(t, float64(2), env.Error.Details["supported"], name)
	}

	spaceNewer := &space.CRDTVersionNewerError{SpaceId: "sp-shared", Supported: 2}
	for name, fn := range map[string]func(c echo.Context) error{
		"sdkOpError": func(c echo.Context) error {
			return sdkOpError(c, fmt.Errorf("modify: %w", spaceNewer), nil)
		},
		"spaceError": func(c echo.Context) error {
			return spaceError(c, fmt.Errorf("metadata: %w", spaceNewer), "sp-shared")
		},
	} {
		rec := httptest.NewRecorder()
		c := e.NewContext(httptest.NewRequest(http.MethodPost, "/", nil), rec)
		require.NoError(t, fn(c), name)
		require.Equal(t, http.StatusConflict, rec.Code, name)
		var env api.ErrorEnvelope
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env), name)
		assert.Equal(t, "sdk.crdt_version_newer", env.Error.Code, name)
		assert.NotContains(t, env.Error.Message, "account", name)
		assert.Contains(t, env.Error.Message, "this space", name)
		assert.Equal(t, "sp-shared", env.Error.Details["spaceId"], name)
		assert.Equal(t, "space", env.Error.Details["scope"], name)
		assert.Equal(t, float64(2), env.Error.Details["supported"], name)
	}

	mapped := spaceInfoToAPI(space.SpaceInfo{Id: "sp-shared", Status: space.StatusActive, UpgradeRequired: true})
	assert.True(t, mapped.UpgradeRequired)
}

// The coordinator's plan refusal is a typed conflict on every route: the
// generic mapper and the ACL mapper that falls through to it.
func TestOpError_CoordinatorLimitReached(t *testing.T) {
	e := echo.New()
	refusal := fmt.Errorf("make shareable: %w", space.ErrCoordinatorLimitReached)
	for name, mapper := range map[string]func(echo.Context, error, map[string]any) error{
		"sdkOpError": sdkOpError,
		"aclOpError": aclOpError,
	} {
		rec := httptest.NewRecorder()
		c := e.NewContext(httptest.NewRequest(http.MethodPost, "/", nil), rec)
		if err := mapper(c, refusal, map[string]any{"spaceId": "s"}); err != nil {
			t.Fatalf("%s returned %v", name, err)
		}
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s: status = %d, want 409; body=%s", name, rec.Code, rec.Body.String())
		}
		var env api.ErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Error.Code != "acl.limit_reached" {
			t.Errorf("%s: code = %q, want acl.limit_reached", name, env.Error.Code)
		}
		if env.Error.Details["spaceId"] != "s" {
			t.Errorf("%s: details = %v, want the spaceId kept", name, env.Error.Details)
		}
	}
}

// Declining an identity with no pending join request names a record the
// ACL does not hold: a 404, not a server fault.
func TestAclOpError_RecordNotFound(t *testing.T) {
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/", nil), rec)
	err := fmt.Errorf("decline: %w", space.ErrAclRecordNotFound)
	if werr := aclIdentityOpError(c, err, "identity", map[string]any{"spaceId": "s"}); werr != nil {
		t.Fatalf("aclIdentityOpError returned %v", werr)
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
	if got := errEnvCode(t, rec.Body.Bytes()); got != "acl.record_not_found" {
		t.Errorf("code = %q, want acl.record_not_found", got)
	}
}

// any-sync's ACL refuses a write by a member removed from the space:
// space.read_only on a content route, acl.forbidden on an ACL route.
func TestOpError_InsufficientPermissions(t *testing.T) {
	e := echo.New()
	refusal := fmt.Errorf("modify: %w", space.ErrInsufficientPermissions)
	for name, tc := range map[string]struct {
		mapper func(echo.Context, error, map[string]any) error
		want   string
	}{
		"sdkOpError": {sdkOpError, "space.read_only"},
		"aclOpError": {aclOpError, "acl.forbidden"},
	} {
		rec := httptest.NewRecorder()
		c := e.NewContext(httptest.NewRequest(http.MethodPost, "/", nil), rec)
		if err := tc.mapper(c, refusal, map[string]any{"spaceId": "s"}); err != nil {
			t.Fatalf("%s returned %v", name, err)
		}
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403; body=%s", name, rec.Code, rec.Body.String())
		}
		if got := errEnvCode(t, rec.Body.Bytes()); got != tc.want {
			t.Errorf("%s: code = %q, want %s", name, got, tc.want)
		}
	}
}
