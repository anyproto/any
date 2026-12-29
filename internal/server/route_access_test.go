package server

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"

	"github.com/anyproto/any/internal/config"
)

func routesWhere(match func(route string, a routeAccess) bool) []string {
	out := []string{}
	for route, a := range routeAccessRules {
		if match(route, a) {
			out = append(out, route)
		}
	}
	slices.Sort(out)
	return out
}

func routesWith(rule accessRule) []string {
	return routesWhere(func(_ string, a routeAccess) bool { return a.rule == rule })
}

func isSpaceRule(a routeAccess) bool {
	return a.rule == accessSpaceRead || a.rule == accessSpaceWrite
}

func hasSpaceId(route string) bool {
	return slices.Contains(strings.Split(route, "/"), ":spaceId")
}

// TestRouteAccess_EveryRouteHasOneRule fails on a route without a rule and on
// a rule without a route.
func TestRouteAccess_EveryRouteHasOneRule(t *testing.T) {
	registered := map[string]bool{}
	for _, r := range buildEcho(&deps{cfg: config.Defaults()}).Routes() {
		if r.Method == echo.RouteNotFound {
			continue // echo's own 404 handler of the /v1 group
		}
		route := r.Method + " " + r.Path
		registered[route] = true
		assert.NotEqualf(t, accessUnset, routeAccessRules[route].rule, "%s has no access rule: add one to routeAccessRules", route)
	}
	for route := range routeAccessRules {
		assert.Truef(t, registered[route], "%s has an access rule and is not registered", route)
	}
}

// TestRouteAccess_SpaceSource checks that a space rule has its space in the
// path.
func TestRouteAccess_SpaceSource(t *testing.T) {
	for route, a := range routeAccessRules {
		assert.True(t, hasSpaceId(route) || !isSpaceRule(a), route)
	}
}

// TestRouteAccess_SensitiveRoutes pins the sets below by name. They are
// exact: a route that joins or leaves one needs an edit here too.
func TestRouteAccess_SensitiveRoutes(t *testing.T) {
	assert.Equal(t, []string{
		"GET /v1/health",
		"POST /v1/key-requests",
		"POST /v1/key-requests/:id/collect",
	}, routesWith(accessPublic))

	assert.Equal(t, []string{
		"DELETE /v1/account/deletion",
		"DELETE /v1/auth",
		"DELETE /v1/auth/login",
		"DELETE /v1/auth/pair/:id",
		"DELETE /v1/devices/pair/:id",
		"DELETE /v1/keys/:id",
		"GET /v1/auth/pair/:id",
		"GET /v1/auth/pair/:id/subscribe",
		"GET /v1/devices/pair/:id",
		"GET /v1/devices/pair/:id/subscribe",
		"GET /v1/key-requests",
		"GET /v1/keys",
		"POST /v1/account/deletion",
		"POST /v1/auth",
		"POST /v1/auth/derive",
		"POST /v1/auth/pair",
		"POST /v1/auth/pair/:id/claim",
		"POST /v1/auth/pair/:id/code",
		"POST /v1/auth/pair/:id/confirm",
		"POST /v1/devices/pair",
		"POST /v1/devices/pair/:id/confirm",
		"POST /v1/keys",
		"POST /v1/shutdown",
		"POST /v1/tokens",
		"PUT /v1/key-requests/:id",
		"PUT /v1/keys/:id",
		"PUT /v1/local-discovery",
	}, routesWith(accessControl))

	assert.Equal(t, []string{
		"GET /v1/account",
		"GET /v1/catalog",
		"GET /v1/catalog/:usecaseId",
		"GET /v1/keys/me",
		"GET /v1/openapi.json",
		"GET /v1/spaces",
		"POST /v1/catalog/:usecaseId/setup",
		"POST /v1/spaces",
		"PUT /v1/devices/me",
	}, routesWith(accessAnyToken))

	// What a key that only reads may call with a method other than GET. The
	// handler of the first refuses it.
	assert.Equal(t, []string{
		"POST /v1/catalog/:usecaseId/setup",
		"POST /v1/spaces",
		"POST /v1/spaces/:spaceId/aggregate",
		"POST /v1/spaces/:spaceId/datasets/aggregate",
		"POST /v1/spaces/:spaceId/datasets/query",
		"POST /v1/spaces/:spaceId/datasets/query/subscribe",
		"POST /v1/spaces/:spaceId/objects/:objectId/files/query",
		"POST /v1/spaces/:spaceId/objects/:objectId/files/query/subscribe",
		"POST /v1/spaces/:spaceId/objects/aggregate",
		"POST /v1/spaces/:spaceId/objects/query",
		"POST /v1/spaces/:spaceId/objects/query/subscribe",
		"POST /v1/spaces/:spaceId/query",
		"POST /v1/spaces/:spaceId/query/subscribe",
		"POST /v1/spaces/:spaceId/search",
		"PUT /v1/devices/me",
	}, routesWhere(func(route string, a routeAccess) bool {
		reads := a.rule == accessSpaceRead || a.rule == accessAnyToken
		return reads && !strings.HasPrefix(route, http.MethodGet+" ")
	}))

	// The routes of one space that no limited key may call.
	assert.Equal(t, []string{
		"DELETE /v1/spaces/:spaceId",
		"DELETE /v1/spaces/:spaceId/guest-key",
		"DELETE /v1/spaces/:spaceId/invites",
		"DELETE /v1/spaces/:spaceId/invites/:recordId",
		"GET /v1/spaces/:spaceId/children",
		"GET /v1/spaces/:spaceId/debug",
		"GET /v1/spaces/:spaceId/debug/objects/:objectId",
		"GET /v1/spaces/:spaceId/invites",
		"GET /v1/spaces/:spaceId/invites/:recordId",
		"GET /v1/spaces/:spaceId/members/requests",
		"GET /v1/spaces/:spaceId/sync-status/peers",
		"PATCH /v1/spaces/:spaceId/settings",
		"POST /v1/spaces/:spaceId/acl/accept",
		"POST /v1/spaces/:spaceId/acl/add",
		"POST /v1/spaces/:spaceId/acl/cancel-join",
		"POST /v1/spaces/:spaceId/acl/decline",
		"POST /v1/spaces/:spaceId/acl/ownership",
		"POST /v1/spaces/:spaceId/acl/permissions",
		"POST /v1/spaces/:spaceId/acl/remove",
		"POST /v1/spaces/:spaceId/acl/self-remove",
		"POST /v1/spaces/:spaceId/acl/stop-sharing",
		"POST /v1/spaces/:spaceId/guest-key",
		"POST /v1/spaces/:spaceId/invite/accept",
		"POST /v1/spaces/:spaceId/invite/decline",
		"POST /v1/spaces/:spaceId/invites",
		"POST /v1/spaces/:spaceId/one-to-one/accept",
		"POST /v1/spaces/:spaceId/one-to-one/decline",
		"POST /v1/spaces/:spaceId/retry-push",
		"POST /v1/spaces/:spaceId/sync",
	}, routesWhere(func(route string, a routeAccess) bool {
		return a.rule == accessFull && hasSpaceId(route)
	}))
}
