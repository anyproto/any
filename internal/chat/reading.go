package chat

import (
	"context"
	"errors"
	"slices"

	"github.com/anyproto/any-store/v2/anyenc"
	"github.com/anyproto/any-store/v2/query"
	"github.com/anyproto/any-sync-sdk/handler"
	"github.com/anyproto/any-sync-sdk/space"
)

// Read tracking. The SDK maintains the unread set per chat object
// (see the sdk's docs/read-tracking-proposal.md); chat declares WHAT
// counts as unread via classifyRead below, and where it materializes:
//
//   - per-message local flags: unread / unreadMention /
//     unreadReactions — filterable, ride the normal query/subscribe
//     flow ({"unread": true} finds unread messages anywhere in
//     history, including mid-history arrivals);
//   - per-chat local counters on the object's row: unreadCount /
//     unreadMentions / unreadReactionsCount — the chat-list badges.
//
// Read state is private to the account: synced across its devices
// through the tech space, never visible to other members. Marking is
// forward-only (no mark-unread).

// Read-tracking tags (SDK unread-entry labels).
const (
	TagMessage  = "message"
	TagMention  = "mention"
	TagReaction = "reaction"
)

// Per-message local flag fields (declared ScopeLocal in the schema).
const (
	FieldUnread          = "unread"
	FieldUnreadMention   = "unreadMention"
	FieldUnreadReactions = "unreadReactions"
)

// Per-chat counter properties on the object's row (declared
// ScopeLocal in NewType().Properties).
const (
	PropUnreadCount          = "unreadCount"
	PropUnreadMentions       = "unreadMentions"
	PropUnreadReactionsCount = "unreadReactionsCount"
)

// PropNotifyMode is the per-chat push-notification preference —
// an ACCOUNT-scoped string property on the chat object (declared
// ScopeAccount in NewType().Properties): synced across the account's
// own devices through the tech space, invisible to other members,
// and mirrored inline onto the chat object's row, so it reads with
// the same addressing as the unread counters (`chat.notifyMode` next
// to `chat.unreadCount` — the docs/16-chat.md row-property
// convention; badges and prefs ride the same objects /query row).
//
// Values: "all" | "mentions" | "none". Deliberately NOT enum-enforced
// server-side — writes go through the generic properties surface
// (POST /v1/spaces/:s/properties/:chatObjectId/set/chat), which
// validates kind, not vocabulary. Consumers (internal/push's
// desired-topic computation, UIs) treat an absent, non-string, or
// out-of-vocabulary value as "inherit the space-level mode"
// (settings.notifyMode on the tech-space row, default "all").
const PropNotifyMode = "notifyMode"

// classifyRead is the ReadTracking classifier: one verdict per applied
// record change.
//
//   - New messages track as "message", plus "mention" when the derived
//     `mentions` array (stamped by the handler in the same apply, read
//     back post-apply via mentionsSelf) contains this replica's
//     account. The create entry is deliberately KEYLESS: a keyed entry
//     is clearable by a later same-key verdict, and no edit must ever
//     be able to clear the create's "message" unread.
//   - Text edits track as "mention" (only) when the re-derived
//     mentions include self — an edit that pings you re-notifies; one
//     that stops pinging you clears the edit-tracked entry via the
//     supersede key. Because the key collapses repeats, N re-edits of
//     a mentioning message hold ONE live mention entry. The `unread` /
//     "message" semantics of edits are unchanged (never re-flagged).
//   - Reaction toggles track as "reaction" with a supersede key, so a
//     reaction removed before anyone saw it leaves nothing behind —
//     and an un-react clears the pending unread reaction. The verdict
//     is audience-restricted to the reacted-to message's AUTHOR: a
//     reaction is a signal to the person who wrote the message, so it
//     badges only them — someone reacting to a third party's message
//     never lights your counter (audienceAuthor below).
//   - Deletes are untracked: the SDK clears a deleted record's unread
//     entries itself.
//   - An agent's terminal message (`agent.done == true` on a create)
//     sets TrackSelfAuthored: the agent writes under the owner's key,
//     so without it the reply is born read on every owner device and
//     can never badge. Intermediate (`done: false`) bubbles stay born
//     read — one unread per completed run, not per streamed chunk.
//     `agent` is create-only and immutable, so the verdict replays
//     deterministically.
//
// Self-mentions and self-replies never badge — self-authored changes
// are born read account-wide regardless of the verdict, agent
// terminal messages excepted.
func classifyRead(ctx *handler.ChangeCtx, rec *handler.RecordChange) handler.ReadClassification {
	// One verdict per record change, so a crafted multi-op change must
	// not let one op SHADOW another's verdict: scan every op first,
	// then pick by priority — delete > mention-tracking text edit >
	// reaction > mention-clearing text edit. The mention edit outranks
	// the reaction deliberately: a valid text edit is author-only, so
	// any reaction bundled into the same change targets the author's
	// OWN message — its audience is the author, who is born read, so
	// the reaction verdict was a no-op anyway; preferring it would let
	// an author bundle a reaction with a mention-adding edit and ship
	// the mention without the badge.
	var reaction *handler.ReadClassification
	textEdit := false
	// An upsert is a create only when THIS change stamped the record's
	// creation version; an upsert on an existing record is an edit and
	// must classify as one (never re-flag `unread`, never re-read
	// `agent`).
	var post *anyenc.Value
	creating := false
	if rec.Upsert {
		post = postApplyRecord(ctx)
		creating = createdBy(post, ctx)
	}
	for i := range rec.Ops {
		op := &rec.Ops[i]
		switch op.Type {
		case handler.OpDelete:
			return handler.ReadClassification{}
		case handler.OpSet, handler.OpUnset:
			// reactions.<emoji>.<accountId> — a reaction toggle. The
			// record id is always explicit here (toggles target an
			// existing message), so it's safe in the supersede key.
			if reaction == nil && len(op.Path) == 3 && op.Path[0] == FieldReactions {
				key := "reaction:" + op.Path[1] + ":" + op.Path[2] + ":" + rec.Id
				if op.Type == handler.OpSet {
					reaction = &handler.ReadClassification{
						Track:    true,
						Tags:     []string{TagReaction},
						Key:      key,
						Audience: audienceAuthor(ctx.SelfIdentity),
					}
				} else {
					reaction = &handler.ReadClassification{Key: key}
				}
			}
			// text — an edit. Real creates carry a multi-field $set
			// (empty path); the creating guard keeps any create shape
			// on the create branch below. The record id is explicit on
			// edits, so it's safe in the supersede key.
			if !creating && op.Type == handler.OpSet && len(op.Path) == 1 && op.Path[0] == FieldText {
				textEdit = true
			}
		}
	}
	if textEdit {
		if post == nil {
			post = postApplyRecord(ctx)
		}
		if mentionsSelf(post, ctx) {
			return handler.ReadClassification{Track: true, Tags: []string{TagMention}, Key: "mention:" + rec.Id}
		}
	}
	if reaction != nil {
		return *reaction
	}
	if textEdit {
		// Mention-less edit: clears a previously edit-tracked mention.
		return handler.ReadClassification{Key: "mention:" + rec.Id}
	}
	if creating {
		tags := []string{TagMessage}
		if mentionsSelf(post, ctx) {
			tags = append(tags, TagMention)
		}
		return handler.ReadClassification{
			Track:             true,
			Tags:              tags,
			TrackSelfAuthored: post.GetBool(FieldAgent, FieldAgentDone),
		}
	}
	return handler.ReadClassification{}
}

// createdBy reports whether ctx's change created the record: the
// creation version marker `_ver.id` is stamped once, by the creating
// change, and equals that change's version on every replica (each
// compares its own local ids). Without a resolvable record or change
// an Upsert is taken at face value.
func createdBy(post *anyenc.Value, ctx *handler.ChangeCtx) bool {
	if post == nil || ctx == nil || ctx.Change == nil {
		return true
	}
	return string(post.GetStringBytes("_ver", "id")) == string(ctx.Change.VersionId)
}

// postApplyRecord point-reads the just-applied record. Classification
// runs after the record loop in the same tx, so ctx.Get sees the
// fields the handler stamped for this very change. nil when the
// context cannot resolve it; anyenc accessors are nil-safe.
func postApplyRecord(ctx *handler.ChangeCtx) *anyenc.Value {
	if ctx == nil || ctx.Get == nil || ctx.RecordId == "" {
		return nil
	}
	return ctx.Get(Dataset, ctx.RecordId)
}

// mentionsSelf reports whether the post-apply record's derived
// `mentions` array contains this replica's account — one read covers
// text mentions AND the reply fold-in, with no duplicate parsing. An
// Audience filter can't express this: it gates the WHOLE verdict, and
// on creates the mention tag rides next to the unconditional
// "message" tag. Verdicts are device-local, so keying off
// SelfIdentity here is sound.
func mentionsSelf(rec *anyenc.Value, ctx *handler.ChangeCtx) bool {
	if rec == nil || ctx.SelfIdentity == "" {
		return false
	}
	return slices.ContainsFunc(rec.GetArray(FieldMentions), func(v *anyenc.Value) bool {
		return string(v.GetStringBytes()) == ctx.SelfIdentity
	})
}

// audienceAuthor is the audience filter "this replica's account wrote
// the target message" — the SDK matches it against the reacted-to
// record, so the entry tracks only on the author's own replicas.
// `creator` is a derived create-stamp (immutable), which is what makes
// the verdict replay-deterministic. Self identity is per-process, not
// per-package, so the filter is built per verdict — reaction toggles
// are rare enough that this never shows up.
func audienceAuthor(self string) query.Filter {
	return query.Key{Path: []string{FieldCreator},
		Filter: query.NewComp(query.CompOpEq, self)}
}

// readTracking is the registration attached to the chat_messages
// dataset in NewType.
func readTracking() *handler.ReadTracking {
	return &handler.ReadTracking{
		Classify: classifyRead,
		Seed:     handler.ReadSeedAtFirstSight,
		CounterFields: map[string]string{
			TagMessage:  PropUnreadCount,
			TagMention:  PropUnreadMentions,
			TagReaction: PropUnreadReactionsCount,
		},
		RecordFlags: map[string]string{
			TagMessage:  FieldUnread,
			TagMention:  FieldUnreadMention,
			TagReaction: FieldUnreadReactions,
		},
	}
}

// inSpace refuses a chat of another space. The read state of all spaces is one
// collection keyed by object id, so it would take such an id.
func inSpace(ctx context.Context, sp space.Space, objectId string) error {
	_, err := sp.Objects().Get(ctx, objectId)
	if errors.Is(err, space.ErrNotFound) {
		return space.ErrObjectNotFound
	}
	return err
}

// ReadAll marks every unread change in the chat read (messages,
// mentions, reactions) and publishes the account's read position to
// its other devices.
func ReadAll(ctx context.Context, sp space.Space, objectId string) error {
	if err := inSpace(ctx, sp, objectId); err != nil {
		return err
	}
	return sp.ReadState().MarkReadUpTo(ctx, objectId, "")
}

// Read marks msgId's message and everything ordered before it read —
// "read up to here" in the chat's display order (`_ver.id`). A later
// unread change targeting an older message (a fresh reaction on a
// message above the line) stays unread: the user hasn't seen it.
func Read(ctx context.Context, sp space.Space, objectId, msgId string) error {
	rec, err := getRaw(ctx, sp, objectId, msgId)
	if err != nil {
		return err
	}
	verId := string(rec.GetStringBytes("_ver", "id"))
	if verId == "" {
		return ErrNotFound
	}
	return sp.ReadState().MarkReadUpTo(ctx, objectId, space.VersionId(verId))
}

// ReadReactions marks the unread REACTION changes on msgId read. A
// reaction is a separate change written after its target message, so
// Read(msgId) — which cuts at the message's own _ver.id — never covers
// it; a client that has shown the reaction to the user clears it here
// via MarkRead on the reaction change ids.
//
// SCOPE (important): MarkRead covers the given changes AND their causal
// ancestry, so this also marks read any unread MESSAGE the reactor had
// already seen when they reacted — everything causally before the
// reaction, not just the reaction itself. Messages that arrived AFTER
// the reaction stay unread (they aren't ancestors), which is what still
// separates this from ReadAll. In the target case — a reaction on an
// already-read message — the ancestry holds no unread rows, so only the
// reaction clears; when unread messages coexist, the client is expected
// to have marked the visible ones read (viewport /read) first. The SDK
// exposes no "mark exactly these rows, no ancestry walk" primitive
// (MarkRead is ancestry-covering, MarkReadUpTo is range-covering).
// Idempotent: a message with no unread reactions is a no-op (204, not 404).
func ReadReactions(ctx context.Context, sp space.Space, objectId, msgId string) error {
	if err := inSpace(ctx, sp, objectId); err != nil {
		return err
	}
	snapshot, _, err := sp.ReadState().UnreadSnapshot(ctx, objectId)
	if err != nil {
		return err
	}
	var changeIds []string
	for _, ch := range snapshot {
		if slices.Contains(ch.Tags, TagReaction) && slices.Contains(ch.RecordIds, msgId) {
			changeIds = append(changeIds, ch.ChangeId)
		}
	}
	if len(changeIds) == 0 {
		return nil
	}
	return sp.ReadState().MarkRead(ctx, objectId, changeIds)
}
