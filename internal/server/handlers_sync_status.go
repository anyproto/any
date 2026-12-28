package server

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/anyproto/any-sync-sdk/space"

	"github.com/anyproto/any/internal/api"
)

// statusForwardBuffer is the per-stream channel depth between the
// SDK's dispatcher callback and the SSE writer. State-flip events
// are sparse (one per object on a real transition), so a small
// buffer is plenty. On overflow the forwarder drops the event and
// bumps a counter; the next successful frame is preceded by a
// `lagged` frame so clients know to re-GET.
const statusForwardBuffer = 16

// syncStatusSpaceGet handles GET /v1/spaces/:spaceId/sync-status.
//
//	@Summary	Get space sync status
//	@Tags		sync
//	@Produce	json
//	@Param		spaceId	path		string	true	"Space ID"
//	@Success	200		{object}	api.SpaceSyncStatusResponse
//	@Failure	500		{object}	api.ErrorEnvelope
//	@Router		/spaces/{spaceId}/sync-status [get]
func (d *deps) syncStatusSpaceGet(c echo.Context) error {
	sp, errResp, done := d.resolveSpace(c)
	if done {
		return errResp
	}
	return c.JSON(http.StatusOK, spaceSyncStatusToAPI(sp.SyncStatus().Space()))
}

// syncStatusObjectGet handles GET /v1/spaces/:spaceId/sync-status/objects/:objectId.
//
//	@Summary	Get object sync status
//	@Tags		sync
//	@Produce	json
//	@Param		spaceId		path		string	true	"Space ID"
//	@Param		objectId	path		string	true	"Object ID"
//	@Success	200			{object}	api.ObjectSyncStatusResponse
//	@Failure	400			{object}	api.ErrorEnvelope
//	@Failure	500			{object}	api.ErrorEnvelope
//	@Router		/spaces/{spaceId}/sync-status/objects/{objectId} [get]
func (d *deps) syncStatusObjectGet(c echo.Context) error {
	sp, objectId, errResp, done := d.resolveSpaceObject(c)
	if done {
		return errResp
	}
	return c.JSON(http.StatusOK, objectSyncStatusToAPI(sp.SyncStatus().Object(objectId)))
}

// syncStatusSubscribe handles GET /v1/sync-status/subscribe.
//
//	@Summary	Subscribe to account-wide sync status (SSE)
//	@Tags		sync
//	@Produce	text/event-stream
//	@Success	200
//	@Router		/sync-status/subscribe [get]
func (d *deps) syncStatusSubscribe(c echo.Context) error {
	return forwardSSE(d, c, "status", d.sdk.Spaces().SubscribeStatus,
		func(s space.SpaceSyncStatus) any { return spaceSyncStatusToAPI(s) })
}

// syncStatusObjectSubscribe handles GET /v1/spaces/:spaceId/sync-status/objects/:objectId/subscribe.
//
//	@Summary	Subscribe to object sync status (SSE)
//	@Tags		sync
//	@Produce	text/event-stream
//	@Param		spaceId		path	string	true	"Space ID"
//	@Param		objectId	path	string	true	"Object ID"
//	@Success	200
//	@Failure	400	{object}	api.ErrorEnvelope
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Router		/spaces/{spaceId}/sync-status/objects/{objectId}/subscribe [get]
func (d *deps) syncStatusObjectSubscribe(c echo.Context) error {
	sp, objectId, errResp, done := d.resolveSpaceObject(c)
	if done {
		return errResp
	}

	return forwardSSE(d, c, "status",
		func(cb func(space.ObjectSyncStatus)) func() { return sp.SyncStatus().SubscribeObject(objectId, cb) },
		func(s space.ObjectSyncStatus) any { return objectSyncStatusToAPI(s) })
}

// streamStatusSSE is the shared SSE driver for sync-status streams.
// Differs from the dataset-backed subscribe primitive in two ways:
//
//   - source is a typed Go channel fed from an SDK callback (not a
//     mailbox.MB), so there is no per-stream batching;
//   - terminal frame uses the same reason set as /subscribe so
//     clients can share the reconnection switch.
//
// pump is called once with the merged wait-context and an emit()
// closure. pump is responsible for selecting on ctx.Done and
// returning when it fires.
func (d *deps) streamStatusSSE(c echo.Context, dropped *atomic.Uint64, pump func(ctx context.Context, emit func(string, any) error) error) error {
	w := c.Response()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if err := writeSSEEvent(w, "ready", "", api.SyncStatusReady{}); err != nil {
		return nil
	}
	w.Flush()

	waitCtx, cancelWait := mergeCtx(c.Request().Context(), d.streamSession(c))
	defer cancelWait()

	// writeMu serializes frame writes: emit runs on the pump goroutine
	// while keepalives come from their own ticker goroutine, and the
	// ResponseWriter is not safe for concurrent writes. done, set under
	// the lock before the handler returns, fences the keepalive off a
	// writer net/http has torn down: a tick that won its select while
	// the handler was returning would otherwise flush the pooled
	// response (nil bufio.Writer), and a panic on that goroutine is
	// outside echo's recover — it aborts the process (SYN-158). Taking
	// the lock in the defer also holds the return until an in-flight
	// keepalive write has finished.
	var writeMu sync.Mutex
	done := false
	defer func() {
		writeMu.Lock()
		done = true
		writeMu.Unlock()
	}()

	var lastDropped uint64
	emit := func(event string, payload any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if dropped != nil {
			if cur := dropped.Load(); cur > lastDropped {
				lastDropped = cur
				if err := writeSSEEvent(w, "lagged", "", api.SyncStatusLagged{Total: cur}); err != nil {
					return err
				}
			}
		}
		if err := writeSSEEvent(w, event, "", payload); err != nil {
			return err
		}
		w.Flush()
		return nil
	}

	// Keepalive: state events are sparse, so an idle stream would
	// otherwise sit silent indefinitely. Exits with the merged context
	// (cancelWait runs on return) or on the done fence.
	go func() {
		t := time.NewTicker(keepaliveInterval)
		defer t.Stop()
		for {
			select {
			case <-waitCtx.Done():
				return
			case <-t.C:
				writeMu.Lock()
				if done {
					writeMu.Unlock()
					return
				}
				_, err := w.Write([]byte(": keepalive\n\n"))
				if err == nil {
					flush(w)
				}
				writeMu.Unlock()
				if err != nil {
					return
				}
			}
		}
	}()

	_ = pump(waitCtx, emit)

	// Terminal frame mirrors /subscribe — share the same reason set
	// so clients can switch on it identically (server_shutdown on
	// process exit, deauthorized on logout / account switch and when the
	// caller's key ends).
	// Client-disconnect case writes nothing (peer is gone).
	if reason := d.sessionCloseReason(c); reason != "" {
		writeMu.Lock()
		_ = writeSSEEvent(w, "closed", "", api.SubscribeClosed{Reason: reason})
		flush(w)
		writeMu.Unlock()
	}
	return nil
}

// forwardSSE bridges one SDK callback subscription onto streamStatusSSE:
// a buffered channel (statusForwardBuffer) fed by a non-blocking send
// with a dropped counter (surfaced as `lagged` frames), then one `event`
// frame per delivered value via toAPI. Per-site setup — resolveSpace,
// param checks, ensureMembersWatcher — stays at the caller.
func forwardSSE[T any](d *deps, c echo.Context, event string, subscribe func(cb func(T)) (cancel func()), toAPI func(T) any) error {
	events := make(chan T, statusForwardBuffer)
	var dropped atomic.Uint64
	cancelSub := subscribe(func(v T) {
		select {
		case events <- v:
		default:
			dropped.Add(1)
		}
	})
	defer cancelSub()

	return d.streamStatusSSE(c, &dropped, func(ctx context.Context, emit func(string, any) error) error {
		for {
			select {
			case v := <-events:
				if err := emit(event, toAPI(v)); err != nil {
					return err
				}
			case <-ctx.Done():
				return nil
			}
		}
	})
}

func spaceSyncStatusToAPI(s space.SpaceSyncStatus) api.SpaceSyncStatusResponse {
	return api.SpaceSyncStatusResponse{
		SpaceId:      s.SpaceId,
		State:        s.State.String(),
		Synced:       s.Synced,
		Total:        s.Total,
		NetworkPeers: s.NetworkPeers,
		LocalPeers:   s.LocalPeers,
		GlobalPeers:  s.GlobalPeers,
		P2P:          s.P2P.String(),
		LastSyncedAt: s.LastSyncedAt,
	}
}

func objectSyncStatusToAPI(s space.ObjectSyncStatus) api.ObjectSyncStatusResponse {
	return api.ObjectSyncStatusResponse{
		ObjectId:   s.ObjectId,
		State:      s.State.String(),
		LastSyncAt: s.LastSyncAt,
	}
}
