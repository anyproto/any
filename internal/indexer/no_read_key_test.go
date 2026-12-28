package indexer

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/anyproto/any-store/v2/anyenc"
	"github.com/anyproto/any-sync/app/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any-sync-sdk/space"

	"github.com/anyproto/any/internal/index"
)

// rowlessQuery is a query over the objects rows of a space that has
// none.
type rowlessQuery struct{ space.Query }

func (q rowlessQuery) Projection(space.ProjectionOpts) space.Query { return q }
func (q rowlessQuery) Filter(any) space.Query                      { return q }
func (q rowlessQuery) One(context.Context) (*anyenc.Value, error) {
	return nil, space.ErrNotFound
}

// keyedSpace serves a change feed over objects that have no objects
// row.
type keyedSpace struct {
	space.Space
	ch *fakeChanges
}

func (s keyedSpace) Id() string                    { return "sp1" }
func (s keyedSpace) Changes() space.ChangeIndexAPI { return s.ch }
func (s keyedSpace) QueryObjects() space.Query     { return rowlessQuery{} }

// keyedChunker yields one note per object, stamped with the apply seq
// in stamps, and fails with a missing read key for the objects in
// locked.
type keyedChunker struct {
	locked map[string]bool
	stamps map[string]uint64
	reads  map[string]int
}

func (c *keyedChunker) Dataset() string { return "notes" }
func (c *keyedChunker) TypeId() string  { return "" }

func (c *keyedChunker) ChunksSince(_ context.Context, _ space.Space, objectId string, since uint64, yield func(index.IndexEntry) error) error {
	c.reads[objectId]++
	if c.locked[objectId] {
		return fmt.Errorf("load %s: %w", objectId, space.ErrNoReadKey)
	}
	if c.stamps[objectId] <= since {
		return nil
	}
	return yield(entry("basic", objectId, "notes", "r1", "note of "+objectId, c.stamps[objectId]))
}

// An object whose read key is missing does not hold the advance back:
// the rest of its page is indexed and the cursor passes it. Once the
// feed names it again and it can be read, the records the cursor passed
// are indexed too, also after a restart.
func TestAdvance_PassesOverAnObjectWithoutItsReadKey(t *testing.T) {
	ctx := context.Background()
	st := mustStore(t, 0)
	chunker := &keyedChunker{
		locked: map[string]bool{"locked": true},
		stamps: map[string]uint64{"a": 1, "locked": 2, "b": 3},
		reads:  map[string]int{},
	}
	feed := &fakeChanges{changes: []space.ObjectChange{
		{ObjectId: "a", ApplySeq: 1},
		{ObjectId: "locked", ApplySeq: 2},
		{ObjectId: "b", ApplySeq: 3},
	}}
	ix := &Indexer{store: st, reg: index.NewRegistry(chunker), lg: logger.NewNamed("indexer"), opts: Options{}.withDefaults()}
	w := &spaceWorker{ix: ix, sp: keyedSpace{ch: feed}}
	indexed := func() []string {
		docs, err := st.DocHashesByRecords(ctx, "sp1", []string{
			docId("a", "notes", "r1"), docId("locked", "notes", "r1"), docId("b", "notes", "r1"),
		})
		require.NoError(t, err)
		return slices.Collect(maps.Keys(docs))
	}

	require.NoError(t, w.advance(ctx))
	cursor, _, err := st.Cursor(ctx, "sp1")
	require.NoError(t, err)
	assert.Equal(t, uint64(3), cursor)
	assert.ElementsMatch(t, []string{docId("a", "notes", "r1"), docId("b", "notes", "r1")}, indexed())

	require.NoError(t, w.advance(ctx))
	assert.Equal(t, 1, chunker.reads["locked"], "nothing reads the object again before the feed names it")

	// The feed names the object with a seq none of its records carries.
	w = &spaceWorker{ix: ix, sp: keyedSpace{ch: feed}}
	chunker.locked["locked"] = false
	feed.changes = append(feed.changes, space.ObjectChange{ObjectId: "locked", ApplySeq: 4})
	require.NoError(t, w.advance(ctx))
	assert.Len(t, indexed(), 3)
	passed, err := st.PassedOver(ctx, "sp1")
	require.NoError(t, err)
	assert.Empty(t, passed)
}
