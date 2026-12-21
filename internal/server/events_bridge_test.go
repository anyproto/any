package server

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	anysyncsdk "github.com/anyproto/any-sync-sdk"
	"github.com/anyproto/any-sync-sdk/space"
)

// fakePubSub records Subscribe/cancel calls per pattern.
type fakePubSub struct {
	mu     sync.Mutex
	active map[string]int // pattern → live subscription count
	cbs    map[string][]func(space.PubSubMessage)
	gen    int      // counts dropAll calls
	log    []string // "subscribe" and "cancel", in call order
	err    error
}

func newFakePubSub() *fakePubSub {
	return &fakePubSub{active: map[string]int{}, cbs: map[string][]func(space.PubSubMessage){}}
}

func (f *fakePubSub) Publish(ctx context.Context, topic string, payload []byte) error { return f.err }

func (f *fakePubSub) Subscribe(pattern string, cb func(space.PubSubMessage)) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	f.active[pattern]++
	f.cbs[pattern] = append(f.cbs[pattern], cb)
	f.log = append(f.log, "subscribe")
	gen := f.gen
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.log = append(f.log, "cancel")
		if gen == f.gen {
			f.active[pattern]--
		}
	}, nil
}

// dropAll ends every subscription, as the SDK does for a deleted space: a
// cancel called later does nothing.
func (f *fakePubSub) dropAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active = map[string]int{}
	f.gen++
}

func (f *fakePubSub) activePatterns() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for p, n := range f.active {
		if n > 0 {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// dispatch fires msg at every live callback whose pattern matches the
// message topic — a stand-in for the SDK's per-subscription dispatch
// (a concrete topic is a wildcard-free pattern, so subsumption is
// exactly the match test).
func (f *fakePubSub) dispatch(msg space.PubSubMessage) {
	f.mu.Lock()
	var cbs []func(space.PubSubMessage)
	for p, list := range f.cbs {
		if f.active[p] > 0 && patternSubsumes(p, msg.Topic) {
			cbs = append(cbs, list...)
		}
	}
	f.mu.Unlock()
	for _, cb := range cbs {
		cb(msg)
	}
}

func testBridge(d *deps, fakes map[string]*fakePubSub) *eventsBridge {
	b := newEventsBridge(d)
	b.resolve = func(_ context.Context, _ *anysyncsdk.SDK, key string) (space.PubSubAPI, error) {
		if ps, ok := fakes[key]; ok {
			return ps, nil
		}
		return nil, space.ErrPubSubInvalidTopic // stand-in "unknown space"
	}
	return b
}

func TestEventsBridgeRefcount(t *testing.T) {
	d := &deps{}
	acc := newFakePubSub()
	b := testBridge(d, map[string]*fakePubSub{"": acc})
	ctx := context.Background()

	// Two subscribers sharing a pattern → one SDK subscription.
	rel1, err := b.acquire(ctx, nil, true, nil, []string{"ev/process/>"})
	if err != nil {
		t.Fatal(err)
	}
	rel2, err := b.acquire(ctx, nil, true, nil, []string{"ev/process/>"})
	if err != nil {
		t.Fatal(err)
	}
	if got := acc.activePatterns(); !slices.Equal(got, []string{"ev/process/>"}) {
		t.Fatalf("active = %v, want one shared ev/process/>", got)
	}

	// A narrower pattern subsumed by the active one adds nothing.
	rel3, err := b.acquire(ctx, nil, true, nil, []string{"ev/process/progress/*"})
	if err != nil {
		t.Fatal(err)
	}
	if got := acc.activePatterns(); !slices.Equal(got, []string{"ev/process/>"}) {
		t.Fatalf("active = %v, want the broad pattern only", got)
	}

	// Dropping both broad refs re-subscribes the narrow survivor.
	rel1()
	rel2()
	if got := acc.activePatterns(); !slices.Equal(got, []string{"ev/process/progress/*"}) {
		t.Fatalf("active = %v, want the narrow pattern after broad release", got)
	}

	rel3()
	if got := acc.activePatterns(); got != nil {
		t.Fatalf("active = %v, want none after full release", got)
	}
	if len(b.scopes) != 0 {
		t.Fatalf("scopes not cleaned up: %v", b.scopes)
	}
}

// A failed re-subscribe on the release path (broad pattern released,
// narrower survivor must be re-subscribed) does not strand the
// remaining subscribers: the bridge retries in the background until
// the desired set is active again.
func TestEventsBridgeResyncRetry(t *testing.T) {
	old := bridgeResyncRetry
	bridgeResyncRetry = 10 * time.Millisecond
	defer func() { bridgeResyncRetry = old }()

	d := &deps{}
	acc := newFakePubSub()
	b := testBridge(d, map[string]*fakePubSub{"": acc})
	ctx := context.Background()

	relStanding, err := b.acquire(ctx, nil, true, nil, []string{"ev/process/>"})
	if err != nil {
		t.Fatal(err)
	}
	relBroad, err := b.acquire(ctx, nil, true, nil, []string{"ev/>"})
	if err != nil {
		t.Fatal(err)
	}
	if got := acc.activePatterns(); !slices.Equal(got, []string{"ev/>"}) {
		t.Fatalf("active = %v, want the broad cover", got)
	}

	// Subscribe fails while the broad pattern is released — the
	// standing interest cannot be re-subscribed right away.
	acc.mu.Lock()
	acc.err = space.ErrPubSubTooManyPatterns
	acc.mu.Unlock()
	relBroad()
	if got := acc.activePatterns(); got != nil {
		t.Fatalf("active = %v, want none while subscribe fails", got)
	}

	// Once the transient failure clears, the scheduled retry restores it.
	acc.mu.Lock()
	acc.err = nil
	acc.mu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if got := acc.activePatterns(); slices.Equal(got, []string{"ev/process/>"}) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("standing interest never restored; active = %v", acc.activePatterns())
		}
		time.Sleep(5 * time.Millisecond)
	}
	relStanding()
}

func TestEventsBridgeAcquireRollback(t *testing.T) {
	d := &deps{}
	acc := newFakePubSub()
	b := testBridge(d, map[string]*fakePubSub{"": acc}) // no "sp1" → resolve fails
	ctx := context.Background()

	if _, err := b.acquire(ctx, nil, true, []string{"sp1"}, []string{"ev/>"}); err == nil {
		t.Fatal("acquire succeeded, want resolve error for sp1")
	}
	if got := acc.activePatterns(); got != nil {
		t.Fatalf("account interests not rolled back: %v", got)
	}
	if len(b.scopes) != 0 {
		t.Fatalf("scopes not cleaned up: %v", b.scopes)
	}
}

// A space that is deleted and joined again gets its subscriptions back,
// for the subscriber that stayed connected and for a new one, once the
// space loads.
func TestEventsBridgeSpaceBack(t *testing.T) {
	fake := newFakePubSub()
	b := testBridge(&deps{}, map[string]*fakePubSub{"s1": fake})
	ctx := context.Background()
	row := func(status space.Status) space.SpaceListEvent {
		return space.SpaceListEvent{Updated: []space.SpaceInfo{{Id: "s1", Status: status}}}
	}
	defer func(d time.Duration) { bridgeResyncRetry = d }(bridgeResyncRetry)
	bridgeResyncRetry = time.Millisecond
	const pattern = "ev/test/>"
	release, err := b.acquire(ctx, nil, false, []string{"s1"}, []string{pattern})
	require.NoError(t, err)
	assert.False(t, b.noteSpaces(ctx, row(space.StatusActive)), "a row change of a live space renews nothing")

	for _, dropped := range []bool{true, false} {
		subscribed := len(fake.cbs[pattern])
		fake.log = nil
		if dropped {
			fake.dropAll()
		}
		assert.False(t, b.noteSpaces(ctx, space.SpaceListEvent{Removed: []string{"s1"}}))
		assert.False(t, b.noteSpaces(ctx, row(space.StatusJoining)))
		assert.True(t, b.noteSpaces(ctx, row(space.StatusActive)))
		assert.False(t, b.noteSpaces(ctx, row(space.StatusActive)))

		assert.Equal(t, []string{"s1"}, b.takeBack(ctx))
		assert.Empty(t, b.takeBack(ctx), "one renewal per return")
		resolve, failures := b.resolve, 2
		b.resolve = func(ctx context.Context, sdk *anysyncsdk.SDK, key string) (space.PubSubAPI, error) {
			if failures--; failures >= 0 {
				return nil, space.ErrPubSubInvalidTopic
			}
			return resolve(ctx, sdk, key)
		}
		b.renewScope(ctx, nil, "s1") // retries until the space loads
		b.resolve = resolve
		b.renewScope(ctx, nil, "s1") // a live scope: nothing to do
		assert.Len(t, fake.cbs[pattern], subscribed+1)
		assert.Equal(t, 1, fake.active[pattern], "one live subscription, also when the SDK kept the old one")
		assert.Equal(t, []string{"subscribe", "cancel"}, fake.log, "the pattern is never without a subscription")
	}

	// Deleted again before the space loads: the renewal ends.
	b.noteSpaces(ctx, space.SpaceListEvent{Removed: []string{"s1"}})
	b.noteSpaces(ctx, row(space.StatusActive))
	b.takeBack(ctx)
	resolve := b.resolve
	b.resolve = func(context.Context, *anysyncsdk.SDK, string) (space.PubSubAPI, error) {
		b.noteSpaces(ctx, space.SpaceListEvent{Removed: []string{"s1"}})
		return nil, space.ErrSpaceDeleted
	}
	b.renewScope(ctx, nil, "s1")
	b.resolve = resolve

	// Deleted and joined again while the space loads: it loads once more.
	b.noteSpaces(ctx, row(space.StatusActive))
	b.takeBack(ctx)
	loads := 0
	b.resolve = func(ctx context.Context, sdk *anysyncsdk.SDK, key string) (space.PubSubAPI, error) {
		if loads++; loads == 1 {
			b.noteSpaces(ctx, space.SpaceListEvent{Removed: []string{"s1"}})
			b.noteSpaces(ctx, row(space.StatusActive))
			b.takeBack(ctx)
		}
		return resolve(ctx, sdk, key)
	}
	b.renewScope(ctx, nil, "s1")
	b.resolve = resolve
	assert.Equal(t, 2, loads)
	assert.Equal(t, 1, fake.active[pattern])

	// An engine that ended touches no scope.
	ended, end := context.WithCancel(ctx)
	end()
	b.noteSpaces(ended, space.SpaceListEvent{Removed: []string{"s1"}})
	assert.Equal(t, scopeLive, b.scopes["s1"].state)

	// While the space is gone, a subscriber that leaves subscribes nothing
	// for the ones that stay.
	releaseBroad, err := b.acquire(ctx, nil, false, []string{"s1"}, []string{"ev/>"})
	require.NoError(t, err)
	b.noteSpaces(ctx, space.SpaceListEvent{Removed: []string{"s1"}})
	fake.dropAll()
	releaseBroad()
	assert.Empty(t, fake.activePatterns())

	// A subscriber that comes before the space list tells that the space is
	// back renews the scope.
	release2, err := b.acquire(ctx, nil, false, []string{"s1"}, []string{pattern})
	require.NoError(t, err)
	assert.Equal(t, 1, fake.active[pattern])
	assert.False(t, b.noteSpaces(ctx, row(space.StatusActive)))
	assert.Empty(t, b.takeBack(ctx))
	release()
	assert.Equal(t, []string{pattern}, fake.activePatterns())
	release2()
	assert.Empty(t, fake.activePatterns())
}

// A subscriber whose space is deleted while it loads gets the error of a
// deleted space, and no scope is left behind.
func TestEventsBridgeDeletedWhileResolving(t *testing.T) {
	b := newEventsBridge(&deps{})
	ctx := context.Background()
	calls := 0
	b.resolve = func(context.Context, *anysyncsdk.SDK, string) (space.PubSubAPI, error) {
		if calls++; calls > 1 {
			return nil, space.ErrSpaceDeleted
		}
		b.noteSpaces(ctx, space.SpaceListEvent{Removed: []string{"s1"}})
		return newFakePubSub(), nil
	}
	_, err := b.acquire(ctx, nil, false, []string{"s1"}, []string{"ev/test/>"})
	require.ErrorIs(t, err, space.ErrSpaceDeleted)
	assert.Empty(t, b.scopes)
}

func TestEventsBridgeDeliver(t *testing.T) {
	d := &deps{}
	acc := newFakePubSub()
	sp := newFakePubSub()
	b := testBridge(d, map[string]*fakePubSub{"": acc, "sp1": sp})
	ctx := context.Background()

	rel, err := b.acquire(ctx, nil, true, []string{"sp1"}, []string{"ev/>", "acc/ev/>"})
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	id, ch := d.eventsHub().subscribe(eventFilter{})
	defer d.eventsHub().unsubscribe(id)

	// Space-scope delivery: scope/spaceId derived from arrival context,
	// sender from the verified message — never from the payload.
	sp.dispatch(space.PubSubMessage{
		SpaceId: "sp1", Topic: "ev/test/ping/-",
		SenderIdentity: "peerA", Self: false,
		Payload: []byte(`{"type":"test.ping","data":{"n":1}}`),
	})
	ev := <-ch
	if ev.Scope != "space" || ev.SpaceId != "sp1" || ev.Type != "test.ping" {
		t.Errorf("space event = %+v", ev)
	}
	if ev.Sender == nil || ev.Sender.Identity != "peerA" || ev.Sender.Self {
		t.Errorf("sender = %+v, want peerA/self=false", ev.Sender)
	}

	// Account-scope delivery: no spaceId leaks (tech space id is private).
	acc.dispatch(space.PubSubMessage{
		SpaceId: "tech-space-id", Topic: "ev/test/ping/-",
		SenderIdentity: "me", Self: true,
		Payload: []byte(`{"type":"test.ping"}`),
	})
	ev = <-ch
	if ev.Scope != "account" || ev.SpaceId != "" || ev.Sender == nil || !ev.Sender.Self {
		t.Errorf("account event = %+v", ev)
	}

	// Malformed and grammar-violating payloads are dropped.
	sp.dispatch(space.PubSubMessage{SpaceId: "sp1", Topic: "ev/x/-", Payload: []byte(`not json`)})
	sp.dispatch(space.PubSubMessage{SpaceId: "sp1", Topic: "ev/x/-", Payload: []byte(`{"type":"Bad/Type"}`)})
	select {
	case ev := <-ch:
		t.Fatalf("malformed payload delivered: %+v", ev)
	default:
	}
}

// A release from before a detach is a no-op even when the next engine
// acquired the same scope key: the previous engine's process interest
// or SSE subscriber leaving late must not drop the next engine's.
func TestEventsBridgeLateReleaseAfterDetach(t *testing.T) {
	fake := newFakePubSub()
	b := newEventsBridge(&deps{})
	b.resolve = func(context.Context, *anysyncsdk.SDK, string) (space.PubSubAPI, error) { return fake, nil }
	pat := []string{eventTopicPrefix + "process/>"}

	releaseA, err := b.acquire(context.Background(), nil, true, nil, pat)
	if err != nil {
		t.Fatal(err)
	}
	b.detach()
	releaseB, err := b.acquire(context.Background(), nil, true, nil, pat)
	if err != nil {
		t.Fatal(err)
	}
	releaseA()
	b.mu.Lock()
	n := 0
	if sc := b.scopes[""]; sc != nil {
		n = sc.desired[pat[0]]
	}
	b.mu.Unlock()
	if n != 1 || len(fake.activePatterns()) != 1 {
		t.Fatalf("after a late release: desired=%d active=%v, want 1 and one pattern", n, fake.activePatterns())
	}
	releaseB()
	if got := fake.activePatterns(); len(got) != 0 {
		t.Fatalf("after the live release: active=%v, want none", got)
	}
}
