package server

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anyproto/any-sync-sdk/space"
	"github.com/labstack/echo/v4"
	"go.uber.org/zap"

	"github.com/anyproto/any/internal/api"
)

// marksTimeout bounds each half of the search for marked spaces: the list of
// spaces, then the look into them. Only a space that is not on this device yet
// takes that long; the caller asks again. checkKeyAccess lists with it too.
const marksTimeout = time.Second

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

// isMark reports whether the id is app:<slug>/<use>. Others under "app:" are
// no marks: any member of a space can install one, with any text in its id.
func isMark(id string) bool {
	rest, under := strings.CutPrefix(id, appBundlePrefix)
	app, use, _ := strings.Cut(rest, "/")
	return under && appSlugRe.MatchString(app) && appSlugRe.MatchString(use)
}

// findMarks looks into the active spaces of the account. The owner's list and
// the tool's answer both go by it. complete reports whether it saw all there is
// to see; until then a missing mark proves nothing. One-to-one spaces and those
// of Any's own apps do not count for that: tools have their marks elsewhere.
func (d *deps) findMarks(ctx context.Context) (spaces []api.SpaceMarks, complete bool) {
	// The list waits for a space that is loading. The look into the others
	// has its own time, or they would all read as unmarked and not shared.
	listCtx, cancel := context.WithTimeout(ctx, marksTimeout)
	defer cancel()
	devices, err := d.sdk.Spaces().ListDevices(listCtx)
	onlyDevice := err == nil && !slices.ContainsFunc(devices, func(dev space.Device) bool { return dev.PeerId != d.sdk.PeerId() })
	// Before the list is read: what arrives in between is no proof for it.
	tech, err := d.sdk.Spaces().Get(listCtx, d.sdk.TechSpaceId())
	complete = err == nil && indexSynced(listCtx, tech, onlyDevice)
	infos, err := d.sdk.Spaces().List(listCtx)
	if err != nil {
		authLog.Warn("spaces not listed", zap.Error(err))
		return []api.SpaceMarks{}, false
	}
	infos = slices.DeleteFunc(infos, func(info space.SpaceInfo) bool { return info.Status != space.StatusActive })

	ctx, cancel = context.WithTimeout(ctx, marksTimeout)
	defer cancel()
	spaces = make([]api.SpaceMarks, len(infos))
	var unseen atomic.Bool
	var wg sync.WaitGroup
	for i, info := range infos {
		pair := info.Type == space.SpaceTypeOneToOne
		_, ours := d.derivedSpaceForUse(info.AnySpaceType)
		optional := pair || ours || d.isDerivedSpaceId(info.Id)
		spaces[i] = api.SpaceMarks{SpaceId: info.Id, Name: info.Name, Shared: pair, Bundles: []string{}}
		wg.Go(func() {
			if !d.readMarks(ctx, &spaces[i], onlyDevice) && !optional {
				unseen.Store(true)
			}
		})
	}
	wg.Wait()
	return spaces, complete && !unseen.Load()
}

// readMarks fills in what the space has on this device and reports whether
// that is all.
func (d *deps) readMarks(ctx context.Context, out *api.SpaceMarks, onlyDevice bool) bool {
	sp, err := d.sdk.Spaces().Get(ctx, out.SpaceId)
	if err != nil {
		return false
	}
	synced := indexSynced(ctx, sp, onlyDevice)
	rows, rowsErr := d.bundleResolver().List(ctx, sp)
	members, membersErr := sp.Members().List(ctx)
	if rowsErr != nil || membersErr != nil {
		return false
	}
	for _, row := range rows {
		if isMark(row.Id) {
			out.Bundles = append(out.Bundles, row.Id)
		}
	}
	out.Shared = hasOthers(members, d.account)
	return synced
}

// indexSynced reports whether the index of a space, which holds its bundles
// and in the tech space the list of spaces, is here as the account knows it.
// On the account's only device that is once it has arrived, with a network or
// without. Another device may have written since, and an owner's device may
// have made an empty index itself (any-sync-sdk docs/bundles.md § Known
// edges), so then a peer must have confirmed it in this run.
func indexSynced(ctx context.Context, sp space.Space, onlyDevice bool) bool {
	return sp.IndexSeeded(ctx) && (onlyDevice || !sp.SyncStatus().Object(sp.SpaceIndexObjectId()).LastSyncAt.IsZero())
}

// hasOthers reports whether somebody but the account is in a space.
func hasOthers(members []space.Member, account string) bool {
	return slices.ContainsFunc(members, func(m space.Member) bool {
		return m.Identity != account && (m.Status == space.MemberStatusActive || m.Status == space.MemberStatusRemoving)
	})
}
