package server

import (
	"strings"

	"github.com/labstack/echo/v4"
)

// appBundlePrefix starts the ids of the bundles by which apps mark their
// spaces, app:<slug>/<use>.
const appBundlePrefix = "app:"

// appBundles is what the ids of one app's bundles start with.
func appBundles(app string) string { return appBundlePrefix + app + "/" }

// ownsBundle reports whether the key may install, change and remove the
// bundle: of those under "app:", its own app's. A nil key limits nothing.
func (k *apiKey) ownsBundle(id string) bool {
	return k == nil || !strings.HasPrefix(id, appBundlePrefix) || k.App != "" && strings.HasPrefix(id, appBundles(k.App))
}

func appBundleForbidden(c echo.Context) error {
	return tokenForbidden(c, `the bundle belongs to another app: under "app:" a key has only its own app's`)
}
