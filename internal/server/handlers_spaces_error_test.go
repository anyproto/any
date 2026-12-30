package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any-sync-sdk/space"
)

// spaceError backs resolveSpace for every /v1/spaces/:id/** handler —
// pin the sentinel mappings so a not-yet-accepted space answers a typed
// 409 instead of degrading to 500 internal.
func TestSpaceError_Mapping(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantHTTP int
		wantCode string
	}{
		{"not accepted", fmt.Errorf("spaceimpl: space %q join is pending owner approval: %w",
			"s1", space.ErrSpaceNotAccepted), http.StatusConflict, "space.not_accepted"},
		{"deleted", fmt.Errorf("spaceimpl: space %q: %w",
			"s1", space.ErrSpaceDeleted), http.StatusConflict, "space.deleted"},
		{"unknown", fmt.Errorf("spaceimpl: %w %q",
			space.ErrSpaceUnknown, "s1"), http.StatusNotFound, "space.not_found"},
		{"unavailable", fmt.Errorf("%w: %w", space.ErrSpaceNotAvailable,
			errors.New(`open "/private/var/s1.db": file is not a database`)), http.StatusConflict, "space.not_available"},
		{"unavailable on a dial timeout", fmt.Errorf("%w: %w", space.ErrSpaceNotAvailable,
			context.DeadlineExceeded), http.StatusConflict, "space.not_available"},
		{"fallback", errors.New("boom"), http.StatusInternalServerError, "internal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := echo.New()
			rec := httptest.NewRecorder()
			c := e.NewContext(httptest.NewRequest(http.MethodGet, "/", nil), rec)
			require.NoError(t, spaceError(c, tc.err, "s1"))
			require.Equal(t, tc.wantHTTP, rec.Code, rec.Body.String())
			env := decodeErrEnvelope(t, rec.Body.Bytes())
			assert.Equal(t, tc.wantCode, env.Code)
			assert.Equal(t, "s1", env.Details["spaceId"])
			assert.NotContains(t, rec.Body.String(), "/private/var", "no path on the wire")
		})
	}
}

// A metadata write is refused like any other synced write; every other
// error keeps its spaceError mapping.
func TestSpaceUpdateError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		wantHTTP int
		wantCode string
	}{
		{"guest or reader", space.ErrReadOnlySpace, http.StatusForbidden, "space.read_only"},
		{"removed member", space.ErrInsufficientPermissions, http.StatusForbidden, "space.read_only"},
		{"deleted space", space.ErrSpaceDeleted, http.StatusConflict, "space.deleted"},
		{"other", errors.New("boom"), http.StatusInternalServerError, "internal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, env := mapError(t, func(c echo.Context) error {
				return spaceUpdateError(c, fmt.Errorf("spaceimpl: SetMetadata: write: %w", tc.err), "s1")
			})
			assert.Equal(t, tc.wantHTTP, code)
			assert.Equal(t, tc.wantCode, env.Error.Code)
			assert.Equal(t, "s1", env.Error.Details["spaceId"])
		})
	}
}

func TestSpaceDeleteError_CoordinatorSpaceDeleted(t *testing.T) {
	var d deps
	e := echo.New()
	rec := httptest.NewRecorder()
	c := e.NewContext(httptest.NewRequest(http.MethodDelete, "/v1/spaces/s1", nil), rec)
	err := fmt.Errorf("cancel join: %w", space.ErrCoordinatorSpaceDeleted)
	require.NoError(t, d.spaceDeleteError(c, err, "s1"))
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Equal(t, "acl.space_deleted", errEnvCode(t, rec.Body.Bytes()))
}
