package indexer

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	anystore "github.com/anyproto/any-store/v2"
	"github.com/anyproto/any-sync-sdk/space"

	"github.com/anyproto/any/internal/index"
)

// fakeSpaces is the indexer tests' space.Service seam. Get fails failN
// times, then returns a stub space, unless get overrides it; list and
// the subscription are optional. Embeds the interface so unimplemented
// methods panic if reached.
type fakeSpaces struct {
	space.Service
	mu    sync.Mutex
	failN int
	gets  int
	list  func(context.Context) ([]space.SpaceInfo, error)
	get   func(context.Context, string) (space.Space, error)
	cb    func(space.SpaceListEvent)
}

func (f *fakeSpaces) List(ctx context.Context) ([]space.SpaceInfo, error) {
	if f.list == nil {
		return nil, nil
	}
	return f.list(ctx)
}

// Get releases the lock before calling a get hook: hooks block.
func (f *fakeSpaces) Get(ctx context.Context, id string) (space.Space, error) {
	f.mu.Lock()
	f.gets++
	n := f.gets
	f.mu.Unlock()
	if f.get != nil {
		return f.get(ctx, id)
	}
	if n <= f.failN {
		return nil, errors.New("space not materialized yet")
	}
	return &stubSpace{id: id}, nil
}

func (f *fakeSpaces) Subscribe(cb func(space.SpaceListEvent)) func() {
	f.mu.Lock()
	f.cb = cb
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		f.cb = nil
		f.mu.Unlock()
	}
}

// emit delivers one delta the way the SDK does, on a goroutine of its
// own; the returned channel closes when the callback returned.
func (f *fakeSpaces) emit(ev space.SpaceListEvent) <-chan struct{} {
	f.mu.Lock()
	cb := f.cb
	f.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if cb != nil {
			cb(ev)
		}
	}()
	return done
}

func (f *fakeSpaces) subscribed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cb != nil
}

func (f *fakeSpaces) getCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets
}

type stubSpace struct {
	space.Space
	id string
}

func (s *stubSpace) Id() string                    { return s.id }
func (s *stubSpace) Changes() space.ChangeIndexAPI { return stubChanges{} }
func (s *stubSpace) Types() space.TypesAPI         { return stubTypes{} }

type stubTypes struct{ space.TypesAPI }

func (stubTypes) SubscribeIndexBuilds(func(space.IndexBuild)) func() { return func() {} }

type stubChanges struct{ space.ChangeIndexAPI }

func (stubChanges) Subscribe(func(space.ObjectChange)) func() { return func() {} }
func (stubChanges) ChangedSince(context.Context, uint64, int) ([]space.ObjectChange, error) {
	return nil, nil
}
func (stubChanges) Generation(context.Context) (string, error) { return "gen-1", nil }

// newTestIndexer builds an indexer on an in-memory store over fs and
// closes it with the test. Call Start (or set ctx) before spawning.
func newTestIndexer(t *testing.T, fs *fakeSpaces) *Indexer {
	t.Helper()
	st, err := OpenStoreInMemory(context.Background(), 0, false)
	require.NoError(t, err)
	ix := New(nil, index.NewRegistry(), st, Options{})
	ix.spacesAPI = fs
	t.Cleanup(func() {
		// A test that closed the indexer itself finds the store closed.
		if err := ix.Close(); err != nil && !errors.Is(err, anystore.ErrDBIsClosed) {
			t.Errorf("close indexer: %v", err)
		}
	})
	return ix
}

func newRetryTestIndexer(t *testing.T, fs *fakeSpaces) *Indexer {
	t.Helper()
	ix := newTestIndexer(t, fs)
	ix.ctx, ix.cancel = context.WithCancel(context.Background())
	return ix
}

func TestSpawnWorkerRetriesUntilGetSucceeds(t *testing.T) {
	fs := &fakeSpaces{failN: 3}
	ix := newRetryTestIndexer(t, fs)

	ix.mu.Lock()
	ix.spawnLocked("sp1", 5*time.Millisecond)
	ix.mu.Unlock()

	require.Eventually(t, func() bool { return workerIds(ix)["sp1"] }, 5*time.Second, 10*time.Millisecond)

	require.Equal(t, fs.failN+1, fs.getCount())
	require.Eventually(t, func() bool {
		ix.mu.Lock()
		defer ix.mu.Unlock()
		return len(ix.spawns) == 0
	}, time.Second, time.Millisecond, "the spawn loop outlived its worker's start")
}

func TestSpawnRetryCancelledOnDrop(t *testing.T) {
	fs := &fakeSpaces{failN: 1 << 30} // never succeeds
	ix := newRetryTestIndexer(t, fs)

	// Long enough that the retry cannot fire between the check below
	// and the drop, short enough that an uncancelled one fires before
	// the final count.
	ix.mu.Lock()
	ix.spawnLocked("sp1", 100*time.Millisecond)
	ix.mu.Unlock()
	require.Eventually(t, func() bool {
		ix.mu.Lock()
		defer ix.mu.Unlock()
		sp := ix.spawns["sp1"]
		return sp != nil && sp.opened == nil
	}, time.Second, time.Millisecond, "the failed open did not wait to retry")

	ix.dropSpace("sp1")

	ix.mu.Lock()
	spawns := len(ix.spawns)
	ix.mu.Unlock()
	require.Zero(t, spawns)

	got := fs.getCount()
	time.Sleep(250 * time.Millisecond)
	require.Equal(t, got, fs.getCount(), "no Get attempts after drop")
	require.False(t, workerIds(ix)["sp1"])
}

// A spawn request that finds the space waiting to retry opens it at
// once, and a Sync that follows the request waits for that open.
func TestSpawnRequestReplacesRetryWait(t *testing.T) {
	fs := &fakeSpaces{failN: 1}
	ix := newRetryTestIndexer(t, fs)

	ix.mu.Lock()
	ix.spawnLocked("sp1", time.Hour)
	ix.mu.Unlock()
	require.Eventually(t, func() bool {
		ix.mu.Lock()
		defer ix.mu.Unlock()
		sp := ix.spawns["sp1"]
		return sp != nil && sp.opened == nil
	}, time.Second, time.Millisecond, "the failed open did not wait to retry")

	ix.spawnWorker("sp1")
	require.NoError(t, ix.Sync(context.Background()))
	require.True(t, workerIds(ix)["sp1"])
	require.Equal(t, 2, fs.getCount())
}

// The loop a spawn request replaced leaves the replacement in place:
// a Sync still waits for the replacement's open.
func TestReplacedSpawnLoopLeavesTheReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		var gets atomic.Int32
		fs := &fakeSpaces{get: func(ctx context.Context, id string) (space.Space, error) {
			if gets.Add(1) == 1 {
				return nil, errors.New("space not materialized yet")
			}
			close(entered)
			select {
			case <-release:
				return &stubSpace{id: id}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		ix := newRetryTestIndexer(t, fs)
		defer close(release)

		ix.mu.Lock()
		ix.spawnLocked("sp1", time.Hour)
		ix.mu.Unlock()
		require.Eventually(t, func() bool {
			ix.mu.Lock()
			defer ix.mu.Unlock()
			sp := ix.spawns["sp1"]
			return sp != nil && sp.opened == nil
		}, time.Second, time.Millisecond, "the failed open did not wait to retry")

		ix.spawnWorker("sp1")
		awaitStartupSignal(t, entered, "the replacement did not open the space")
		// The replaced loop ends; the replacement stays in its open.
		synctest.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		require.ErrorIs(t, ix.Sync(ctx), context.DeadlineExceeded, "Sync did not wait for the replacement's open")
	})
}
