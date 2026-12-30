package server

import (
	"context"
	"encoding/json"
	"errors"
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

// An object without its read key answers one conflict code on the
// object routes and on the history routes.
func TestNoReadKey_Conflict(t *testing.T) {
	noKey := fmt.Errorf("load object: %w", space.ErrNoReadKey)
	for name, write := range map[string]func(echo.Context) error{
		"sdkOpError":   func(c echo.Context) error { return sdkOpError(c, noKey, map[string]any{"objectId": "o1"}) },
		"historyError": func(c echo.Context) error { return historyError(c, noKey) },
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/", nil), rec)
			require.NoError(t, write(c))
			assert.Equal(t, http.StatusConflict, rec.Code)
			assert.Equal(t, "object.no_read_key", errEnvCode(t, rec.Body.Bytes()))
		})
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

// A revoke of an unknown or already revoked invite is the 404 the read of
// the record answers, not a server fault.
func TestAclOpError_InviteNotFound(t *testing.T) {
	code, env := mapError(t, func(c echo.Context) error {
		return aclOpError(c, fmt.Errorf("acl: revoke: %w", space.ErrInviteNotFound),
			map[string]any{"spaceId": "s", "recordId": "r"})
	})
	require.Equal(t, http.StatusNotFound, code)
	assert.Equal(t, "invite.not_found", env.Error.Code)
	assert.Equal(t, "r", env.Error.Details["recordId"])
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

// An unreachable network is a typed 503 on every mapper, ahead of the
// context case its timeout cause matches, with no transport text. A dead
// request is server.unavailable, whatever its error.
func TestOpError_NetworkUnreachable(t *testing.T) {
	e := echo.New()
	for name, mapper := range map[string]func(echo.Context, error, map[string]any) error{
		"sdkOpError": sdkOpError,
		"aclOpError": aclOpError,
		"spaceError": func(c echo.Context, err error, _ map[string]any) error { return spaceError(c, err, "s") },
	} {
		for cause, err := range map[string]error{
			"unreachable": fmt.Errorf("%w: acl: make shareable: unable to connect to 192.0.2.7:443", space.ErrOffline),
			"timeout":     fmt.Errorf("%w: %w", space.ErrOffline, context.DeadlineExceeded),
		} {
			rec := httptest.NewRecorder()
			c := e.NewContext(httptest.NewRequest(http.MethodPost, "/", nil), rec)
			require.NoError(t, mapper(c, err, map[string]any{"spaceId": "s"}), name)
			require.Equal(t, http.StatusServiceUnavailable, rec.Code, "%s %s", name, cause)
			env := decodeErrEnvelope(t, rec.Body.Bytes())
			assert.Equal(t, "network.unreachable", env.Code, "%s %s", name, cause)
			assert.Equal(t, "s", env.Details["spaceId"], "%s %s", name, cause)
			assert.NotContains(t, env.Message, "192.0.2.7", "%s %s", name, cause)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for _, err := range []error{
			fmt.Errorf("%w: unable to connect", space.ErrOffline),
			errors.New("acl: make shareable: unable to connect"),
		} {
			rec := httptest.NewRecorder()
			c := e.NewContext(httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx), rec)
			require.NoError(t, mapper(c, err, nil), name)
			assert.Equal(t, "server.unavailable", errEnvCode(t, rec.Body.Bytes()), "%s: %v", name, err)
		}
	}
}

// A member the ACL no longer holds (a repeated remove whose first answer
// was lost) is a 404 on the ACL routes, not a server fault.
func TestAclOpError_MemberNotFound(t *testing.T) {
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/", nil), rec)
	err := fmt.Errorf("acl: remove: %w", space.ErrAccountNotFound)
	require.NoError(t, aclIdentityOpError(c, err, "identities", map[string]any{"spaceId": "s"}))
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.Equal(t, "members.not_found", errEnvCode(t, rec.Body.Bytes()))
}
