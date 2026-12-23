package indexer

import (
	"context"
	"sync"
	"testing"
	"time"

	anystore "github.com/anyproto/any-store/v2"
	"github.com/anyproto/any-sync-sdk/space"
	"github.com/anyproto/any-sync/app/ocache2"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/index"
)

// indexGateDB parks the first caller that ensured the named index of
// sp1, after its transaction committed, until release.
type indexGateDB struct {
	anystore.DB
	index    string
	once     sync.Once
	ensured  chan struct{}
	released chan struct{}
	release  func()
}

func (g *indexGateDB) Collection(ctx context.Context, name string, opts ...anystore.CollectionOptions) (anystore.Collection, error) {
	coll, err := g.DB.Collection(ctx, name, opts...)
	if err != nil || name != "sp1" {
		return coll, err
	}
	return indexGateColl{Collection: coll, gate: g}, nil
}

type indexGateColl struct {
	anystore.Collection
	gate *indexGateDB
}

func (c indexGateColl) EnsureIndex(ctx context.Context, infos ...anystore.IndexInfo) error {
	err := c.Collection.EnsureIndex(ctx, infos...)
	if infos[0].Name == c.gate.index {
		c.gate.once.Do(func() {
			close(c.gate.ensured)
			<-c.gate.released
		})
	}
	return err
}

func gateIndex(t *testing.T, st *Store, name string) *indexGateDB {
	g := &indexGateDB{DB: st.db, index: name, ensured: make(chan struct{}), released: make(chan struct{})}
	g.release = sync.OnceFunc(func() { close(g.released) })
	t.Cleanup(g.release)
	st.db = g
	return g
}

func newDropTestIndexer(t *testing.T, sp space.Space, opts Options) (*Indexer, *fakeSpaces) {
	t.Helper()
	dim := 0
	if opts.Embedder != nil {
		dim = 4
	}
	st, err := OpenStoreInMemory(context.Background(), dim, dim > 0)
	require.NoError(t, err)
	spaces := &fakeSpaces{
		list: func(context.Context) ([]space.SpaceInfo, error) {
			return []space.SpaceInfo{{Id: sp.Id(), Status: space.StatusActive}}, nil
		},
		get: func(context.Context, string) (space.Space, error) { return sp, nil },
	}
	ix := New(nil, index.NewRegistry(), st, opts)
	ix.spacesAPI = spaces
	t.Cleanup(func() { require.NoError(t, ix.Close()) })
	return ix, spaces
}

// requireIndexable lands an embedded doc in the dropped space the way a
// later worker does, and finds it on both legs.
func requireIndexable(t *testing.T, st *Store) {
	t.Helper()
	ctx := context.Background()
	up := DocUpsert{Entry: entry("chat", "obj1", "chat_messages", "m1", "hello again", 1)}
	if st.Dim() > 0 {
		up.Vector = []float32{1, 0, 0, 0}
	}
	require.NoError(t, st.Apply(ctx, "sp1", []DocUpsert{up}, nil, nil), "the dropped space takes no docs")
	hits, err := st.SearchFTS(ctx, "sp1", "hello", nil, 10)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	if st.Dim() == 0 {
		return
	}
	_, err = st.EnsureVectorIndex(ctx, "sp1")
	require.NoError(t, err)
	hits, err = st.SearchVector(ctx, "sp1", up.Vector, nil, 10, 0)
	require.NoError(t, err)
	require.Len(t, hits, 1, "the vector index was not built again")
}

func awaitLoops(t *testing.T, ix *Indexer) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		ix.wg.Wait()
		close(done)
	}()
	awaitStartupSignal(t, done, "the dropped space's loops did not end")
}

// A removal does not wait for the loops of the worker it stops, and what
// a loop still held when the index was dropped stays out of the store's
// caches.
func TestDropOvertakesLoopThatEnsuredAnIndex(t *testing.T) {
	for _, tc := range []struct {
		index string
		opts  Options
	}{
		{index: objectIdIndex},
		{index: "vec", opts: Options{Embedder: unitEmbedder{dim: 4}}},
	} {
		t.Run(tc.index, func(t *testing.T) {
			ix, spaces := newDropTestIndexer(t, &stubSpace{id: "sp1"}, tc.opts)
			gate := gateIndex(t, ix.store, tc.index)
			if tc.opts.Embedder != nil {
				require.NoError(t, ix.store.Apply(context.Background(), "sp1",
					[]DocUpsert{{Entry: entry("chat", "obj1", "chat_messages", "m1", "hello", 1)}}, nil, nil))
			}
			ix.Start(context.Background())
			awaitStartupSignal(t, gate.ensured, "no loop ensured the index")
			awaitStartupSignal(t, spaces.emit(space.SpaceListEvent{Removed: []string{"sp1"}}),
				"the removal waited for the loop")
			gate.release()
			awaitLoops(t, ix)
			requireIndexable(t, ix.store)
		})
	}
}

// startGateSpace parks the worker's start in its subscription until
// subscribed closes, and its stop until the loop has ensured the index.
type startGateSpace struct {
	stubSpace
	starting   chan struct{}
	subscribed chan struct{}
	gate       *indexGateDB
}

func (s *startGateSpace) Changes() space.ChangeIndexAPI { return startGateChanges{s: s} }

type startGateChanges struct {
	stubChanges
	s *startGateSpace
}

func (c startGateChanges) Subscribe(func(space.ObjectChange)) func() {
	close(c.s.starting)
	<-c.s.subscribed
	return func() {
		select {
		case <-c.s.gate.ensured:
		case <-c.s.gate.released:
		}
	}
}

// A removal that lands once the open is past its last ctx check stops
// the worker the open started, and its loops leave nothing in the
// store's caches.
func TestDropOvertakesOpenThatStartedItsWorker(t *testing.T) {
	sp := &startGateSpace{stubSpace: stubSpace{id: "sp1"}, starting: make(chan struct{}), subscribed: make(chan struct{})}
	ix, spaces := newDropTestIndexer(t, sp, Options{})
	sp.gate = gateIndex(t, ix.store, objectIdIndex)
	ix.Start(context.Background())
	awaitStartupSignal(t, sp.starting, "the open did not start its worker")
	dropped := spaces.emit(space.SpaceListEvent{Removed: []string{"sp1"}})
	require.Eventually(t, func() bool {
		_, state := ix.workers.Peek("sp1", false)
		return state == ocache2.Held
	}, time.Second, time.Millisecond, "the removal did not overtake the open")
	close(sp.subscribed)
	awaitStartupSignal(t, dropped, "the removal waited for the loop")
	sp.gate.release()
	awaitLoops(t, ix)
	require.Empty(t, workerIds(ix))
	requireIndexable(t, ix.store)
}
