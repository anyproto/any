package indexer

import (
	"context"
	"fmt"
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

// keyedChunker yields one note per object and fails with a missing read
// key for the objects in locked.
type keyedChunker struct {
	locked map[string]bool
	reads  map[string]int
}

func (c *keyedChunker) Dataset() string { return "notes" }
func (c *keyedChunker) TypeId() string  { return "" }

func (c *keyedChunker) ChunksSince(_ context.Context, _ space.Space, objectId string, since uint64, yield func(index.IndexEntry) error) error {
	c.reads[objectId]++
	if c.locked[objectId] {
		return fmt.Errorf("load %s: %w", objectId, space.ErrNoReadKey)
	}
	return yield(entry("basic", objectId, "notes", "r1", "note of "+objectId, since+1))
}

// An object whose read key is missing does not hold the advance back:
// the rest of its page is indexed, the cursor passes it, and it is
// indexed once the feed names it again and it can be read.
func TestAdvance_PassesOverAnObjectWithoutItsReadKey(t *testing.T) {
	ctx := context.Background()
	st := mustStore(t, 0)
	chunker := &keyedChunker{locked: map[string]bool{"locked": true}, reads: map[string]int{}}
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
		ids := make([]string, 0, len(docs))
		for id := range docs {
			ids = append(ids, id)
		}
		return ids
	}

	require.NoError(t, w.advance(ctx))
	cursor, _, err := st.Cursor(ctx, "sp1")
	require.NoError(t, err)
	assert.Equal(t, uint64(3), cursor)
	assert.ElementsMatch(t, []string{docId("a", "notes", "r1"), docId("b", "notes", "r1")}, indexed())

	require.NoError(t, w.advance(ctx))
	assert.Equal(t, 1, chunker.reads["locked"], "nothing reads the object again before the feed names it")

	chunker.locked["locked"] = false
	feed.changes = append(feed.changes, space.ObjectChange{ObjectId: "locked", ApplySeq: 4})
	require.NoError(t, w.advance(ctx))
	assert.Len(t, indexed(), 3)
	assert.Empty(t, w.noKey)
}
