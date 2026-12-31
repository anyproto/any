package api

import "encoding/json"

// SubscribeEventOp is one $set or $unset op the SDK emits to
// subscribers (windowed Query.Subscribe or — historically — the raw
// apply stream). $inc / $addToSet / $pull / $incGated are projected
// to the post-apply value as $set / $unset before delivery, so a thin
// client without a CRDT engine can apply Ops naively.
//
// Path is the dotted-segment field path, always a JSON array on the
// wire (never `null` — an empty array `[]` means the record root). On
// $set, an empty Path activates the multi-field form: Payload is an
// object whose top-level keys are themselves dot-separated paths to
// assign at. Payload is the JSON-shaped post-apply value for $set,
// omitted for $unset.
type SubscribeEventOp struct {
	Type    string          `json:"type"`
	Path    []string        `json:"path"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// SubscribeReady is the data payload of the initial `event: ready`
// SSE frame on every subscribe-shaped endpoint (query/subscribe,
// members/subscribe, sync-status/subscribe). Empty in v1; reserved so
// the wire shape doesn't change when we add fields.
type SubscribeReady struct{}

// SubscribeClosed is the data payload of the terminal `event: closed`
// frame. Reason is one of the SubscribeClosed* constants. Status, Code
// and Message are set with SubscribeClosedOpenFailed only.
type SubscribeClosed struct {
	Reason  string `json:"reason"`
	Status  int    `json:"status,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// Reason values for SubscribeClosed. Stable strings; clients should
// switch on these rather than message text. Shared across every SSE
// family — query/subscribe, sync-status/subscribe, members/subscribe.
const (
	// SubscribeClosedServerShutdown — the server is exiting (signal or
	// POST /v1/shutdown). Reconnect when the server is back up.
	SubscribeClosedServerShutdown = "server_shutdown"

	// SubscribeClosedDeauthorized — the account behind the stream was
	// torn down in place (DELETE /v1/auth, or a POST /v1/auth switch to
	// another account) while the server stays up. Re-read GET /v1/auth
	// before resubscribing: the server is unauthorized or serving a
	// different account. Or the key of the stream was revoked or changed:
	// GET /v1/keys/me tells a tool what its key still opens.
	SubscribeClosedDeauthorized = "deauthorized"

	// SubscribeClosedSDKClosed — the SDK released the underlying
	// subscription channel (typically because the space or SDK closed).
	// Reconnect after re-resolving the space.
	SubscribeClosedSDKClosed = "sdk_closed"

	// SubscribeClosedOverflow — only on query/subscribe streams. The
	// per-sub mailbox filled before the consumer could drain it; the
	// SDK closes the subscription rather than dropping events. Recovery
	// is resubscribe (which re-Snapshots).
	SubscribeClosedOverflow = "overflow"

	// SubscribeClosedDrifted — only on query/subscribe streams. The SDK
	// could not keep the window equal to storage: drift budget spent, an
	// unreadable row, or a failed re-read after a rebuild. Resubscribe.
	SubscribeClosedDrifted = "drifted"

	// SubscribeClosedObjectDeleted — only on per-object query/subscribe
	// streams (one object's dataset, one object's files). The object
	// was deleted; nothing will reach the stream again, and a new POST
	// for it is refused. Drop the view.
	SubscribeClosedObjectDeleted = "object_deleted"

	// SubscribeClosedOpenFailed — only on query/subscribe streams. The
	// open failed after the 200 stream was committed. Status, Code and
	// Message carry the error envelope: act on them as on the envelope.
	SubscribeClosedOpenFailed = "open_failed"

	// SubscribeClosedSessionEnded — only on pairing subscribe streams.
	// The pairing session reached a terminal state (completed or failed)
	// and its final snapshot has been delivered.
	SubscribeClosedSessionEnded = "session_ended"
)

// QuerySubscribeSnapshot is the data payload of the `event: snapshot`
// frame on a query/subscribe stream. It mirrors QueryResponse — the
// same point-in-time materialised window the bare Snapshot endpoint
// returns. Carried as its own type so future extensions (e.g. cursor)
// can land here without entangling Snapshot's HTTP shape.
type QuerySubscribeSnapshot struct {
	Records    []json.RawMessage `json:"records"`
	Total      *int              `json:"total,omitempty"`
	HasNext    *bool             `json:"hasNext,omitempty"`
	StoreEpoch string            `json:"storeEpoch,omitempty"`
}

// QuerySubscribeEvent is one batch of windowed transitions delivered
// in an `event: changes` SSE frame. It groups the record-level
// changes of one CRDT apply, or of one re-read of the window:
//
//   - Added — records that entered the visible window.
//   - Updated — records already in the window whose state changed.
//   - Removed — records that left the visible window, each tagged with
//     a Reason. Branch on reason=="deleted" to drop the object for
//     good (it's tombstoned); "filtered-out" and "displaced" mean the
//     record left your result set but still exists, so a fresh
//     Snapshot would return it.
//
// VersionId is the per-change DAG order of the underlying CRDT apply
// (peer-local; empty on storage window refills and object deletions).
// Do not drop whole events by VersionId <= lastSeen: concurrent peers
// and out-of-order replays legitimately land older VersionIds after
// newer ones; reconcile optimistic writes per field via `_ver`, and
// reset any cached mirror if StoreEpoch changes across a store wipe.
//
// Total is intentionally absent — the windowed engine does not
// maintain a live counter. Callers who need a refreshed count call
// Snapshot again.
type QuerySubscribeEvent struct {
	VersionId  string                 `json:"versionId"`
	ApplySeq   uint64                 `json:"applySeq,omitempty"`
	StoreEpoch string                 `json:"storeEpoch,omitempty"`
	Added      []QuerySubscribeRecord `json:"added,omitempty"`
	Updated    []QuerySubscribeRecord `json:"updated,omitempty"`
	Removed    []RemovedRecord        `json:"removed,omitempty"`
}

// RemovedRecord is one id that left the visible window, tagged with the
// cause. Reason is one of:
//
//   - "deleted" — the record was tombstoned; it no longer exists. Drop
//     it from local state for good.
//   - "filtered-out" — an update changed a field so the query's filter
//     no longer matches. The record still exists.
//   - "displaced" — a higher-priority arrival (or the record's own
//     sort-key change) pushed it past the Limit boundary. Still matches
//     the filter; just outside the window.
//
// Only "deleted" means the object is gone; for the other two a fresh
// Snapshot would still return it.
type RemovedRecord struct {
	Id     string `json:"id"`
	Reason string `json:"reason"`
}

// QuerySubscribeRecord is one record's worth of state inside a
// QuerySubscribeEvent's Added / Updated slices. Doc is the full
// post-apply JSON value (safe to retain past the event). Ops carries
// the per-field $set / $unset ops from the triggering change — same
// shape as SubscribeEventOp on the raw stream, so callers can apply
// atomic updates against a local mirror without re-materialising the
// whole record.
//
// Ops can be empty (a re-read or unreadable record, a row that slid
// into the window, ops outside the `projection` or on withheld
// fields). Doc is authoritative: with no Ops, take it whole.
type QuerySubscribeRecord struct {
	Id  string             `json:"id"`
	Doc json.RawMessage    `json:"doc"`
	Ops []SubscribeEventOp `json:"ops,omitempty"`
}
