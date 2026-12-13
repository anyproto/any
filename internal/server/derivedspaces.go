package server

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"go.uber.org/zap"

	anysyncsdk "github.com/anyproto/any-sync-sdk"
	"github.com/anyproto/any-sync-sdk/space"
)

// The embedded derived-space registry: the well-known per-account
// spaces whose id `any` computes from the account keys. The server
// creates no derived space. It writes an entry's use on the row of a
// space the account already has (watchDerivedSpaces) and keeps such a
// space undeletable and unshared. Space derivation is not exposed over
// HTTP.
//
// Seeds follow the `any/space/<name>/v1` convention and are forever:
// never change or reuse one.

// derivedSpaceDef is one registry entry.
type derivedSpaceDef struct {
	// Name names the entry in logs.
	Name string
	// Seed feeds space.DeriveRequest.Seed. Deterministic per account:
	// same account + same seed = same spaceId on every device.
	Seed string
	// AnySpaceType is the use the server writes on the space's row
	// (SpaceInfo.AnySpaceType).
	AnySpaceType string
}

var derivedSpaceDefs = []derivedSpaceDef{
	// bao — the agent space of an account that set it up as a derived
	// space.
	{Name: "bao", Seed: "any/space/bao/v1", AnySpaceType: "bao"},
}

// resolvedDerivedSpace is a registry entry resolved against the booted
// account. The (account, seed) → spaceId mapping is immutable for the
// engine's lifetime, so it is computed once at boot: handlers — the
// DELETE pre-check included — work from an infallible lookup instead
// of re-running the derive crypto per request.
type resolvedDerivedSpace struct {
	derivedSpaceDef
	SpaceId string
}

// resolveDerivedSpaces computes the registry's spaceIds for the booted
// account (pure computation over the account keys — nothing is created
// or loaded).
func resolveDerivedSpaces(ctx context.Context, sdk *anysyncsdk.SDK) ([]resolvedDerivedSpace, error) {
	out := make([]resolvedDerivedSpace, 0, len(derivedSpaceDefs))
	for _, def := range derivedSpaceDefs {
		id, err := sdk.Spaces().DeriveId(ctx, space.DeriveRequest{Seed: []byte(def.Seed)})
		if err != nil {
			return nil, fmt.Errorf("resolve derived space %q: %w", def.Name, err)
		}
		out = append(out, resolvedDerivedSpace{derivedSpaceDef: def, SpaceId: id})
	}
	return out, nil
}

// isDerivedSpaceId reports whether spaceId belongs to the registry —
// the DELETE pre-check for derived spaces with no tech-space row yet
// (the SDK's flag-based refusal can't see those; a delete would write
// a sticky tombstone wedging the well-known id). Infallible: the ids
// were resolved at engine boot.
func (d *deps) isDerivedSpaceId(spaceId string) bool {
	return slices.ContainsFunc(d.derived, func(r resolvedDerivedSpace) bool { return r.SpaceId == spaceId })
}

// derivedSpaceForUse returns the registry entry whose space serves
// anySpaceType.
func (d *deps) derivedSpaceForUse(anySpaceType string) (resolvedDerivedSpace, bool) {
	for _, r := range d.derived {
		if r.AnySpaceType != "" && r.AnySpaceType == anySpaceType {
			return r, true
		}
	}
	return resolvedDerivedSpace{}, false
}

// markDerivedSpace writes the entry's use on the row of a derived
// space this device holds, and reports whether the row carries that
// use afterwards. A row with another use keeps it; no row, or a
// tombstoned one, is left as it is. Every device writes the same value
// on the same row, and a row that carries it takes no write. The SDK
// answers a failed read of the row as a missing row, so a caller that
// must tell the two apart uses claimDerivedSpace.
func markDerivedSpace(ctx context.Context, spaces space.Service, r resolvedDerivedSpace) (bool, error) {
	err := spaces.SetAnySpaceType(ctx, r.SpaceId, r.AnySpaceType)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, space.ErrSpaceUnknown),
		errors.Is(err, space.ErrSpaceDeleted),
		errors.Is(err, space.ErrAnySpaceTypeSet):
		return false, nil
	}
	return false, err
}

// claimDerivedSpace is markDerivedSpace for the create of a space with
// the entry's use: it finds the row in the space list, where a failed
// read is an error, so a read that fails never passes for an account
// without the derived space.
func claimDerivedSpace(ctx context.Context, spaces space.Service, r resolvedDerivedSpace) (bool, error) {
	rows, err := spaces.List(ctx)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.Id != r.SpaceId {
			continue
		}
		if row.Status == space.StatusDeleted || (row.AnySpaceType != "" && row.AnySpaceType != r.AnySpaceType) {
			return false, nil
		}
		err := spaces.SetAnySpaceType(ctx, r.SpaceId, r.AnySpaceType)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, space.ErrAnySpaceTypeSet), errors.Is(err, space.ErrSpaceDeleted):
			return false, nil
		case errors.Is(err, space.ErrSpaceUnknown):
			return false, fmt.Errorf("derived space %q: row listed but not readable", r.Name)
		}
		return false, err
	}
	return false, nil
}

// watchDerivedSpaces marks the registry's spaces when the account's
// work starts, and again when the space list changes one of their
// rows: a row another device wrote arrives after the start. It reads
// and writes the tech-space index alone, which is open by then, so it
// does not wait for the SDK's boot pass over the account's spaces.
func watchDerivedSpaces(ctx context.Context, sdk *anysyncsdk.SDK, derived []resolvedDerivedSpace) {
	marked := make(map[string]resolvedDerivedSpace, len(derived))
	for _, r := range derived {
		if r.AnySpaceType != "" {
			marked[r.SpaceId] = r
		}
	}
	if len(marked) == 0 {
		return
	}
	kick := make(chan struct{}, 1)
	cancel := sdk.Spaces().Subscribe(func(ev space.SpaceListEvent) {
		for _, rows := range [][]space.SpaceInfo{ev.Added, ev.Updated} {
			for _, row := range rows {
				if _, ok := marked[row.Id]; !ok {
					continue
				}
				select {
				case kick <- struct{}{}:
				default:
				}
				return
			}
		}
	})
	defer cancel()
	for {
		if ctx.Err() != nil {
			return
		}
		for _, r := range marked {
			if _, err := markDerivedSpace(ctx, sdk.Spaces(), r); err != nil && ctx.Err() == nil {
				engineLog.Warn("mark derived space", zap.String("name", r.Name), zap.Error(err))
			}
		}
		select {
		case <-kick:
		case <-ctx.Done():
			return
		}
	}
}
