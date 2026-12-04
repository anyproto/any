package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	anysyncsdk "github.com/anyproto/any-sync-sdk"
	"github.com/anyproto/any-sync/app/logger"

	"github.com/anyproto/any/internal/api"
)

// waitReturns runs w.wait in the background and reports when it returns.
func waitReturns(ctx context.Context, w *authWatch, revision string) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.wait(ctx, revision)
	}()
	return done
}

func expectParked(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
		t.Fatal("the wait returned with the revision unchanged")
	case <-time.After(100 * time.Millisecond):
	}
}

func expectReturns(t *testing.T, done <-chan struct{}, why string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("the wait did not return on %s", why)
	}
}

// A wait parks until the revision moves, the cap passes, the watch
// closes or its context ends; a revision it does not hold answers at once.
func TestAuthWatch_Wait(t *testing.T) {
	var w authWatch
	v, _, _ := w.current()

	done := waitReturns(context.Background(), &w, v)
	expectParked(t, done)
	w.bump()
	expectReturns(t, done, "a bump")
	if moved, _, _ := w.current(); moved == v {
		t.Fatalf("revision %q did not move on a bump", v)
	}

	expectReturns(t, waitReturns(context.Background(), &w, v), "a stale revision")
	expectReturns(t, waitReturns(context.Background(), &w, "another-server.0"), "a revision of another server")
	var other authWatch
	if ov, _, _ := other.current(); ov == v {
		t.Fatalf("two servers share revision %q", v)
	}

	v, _, _ = w.current()
	ctx, cancel := context.WithCancel(context.Background())
	done = waitReturns(ctx, &w, v)
	expectParked(t, done)
	cancel()
	expectReturns(t, done, "a cancelled context")

	defer func(prev time.Duration) { authWaitCap = prev }(authWaitCap)
	authWaitCap = 200 * time.Millisecond
	start := time.Now()
	expectReturns(t, waitReturns(context.Background(), &w, v), "the cap")
	if took := time.Since(start); took < authWaitCap {
		t.Fatalf("the wait returned after %v, before the cap", took)
	}
	authWaitCap = time.Minute

	done = waitReturns(context.Background(), &w, v)
	expectParked(t, done)
	w.close()
	expectReturns(t, done, "close")
	expectReturns(t, waitReturns(context.Background(), &w, v), "a wait after close")
}

// A client that follows GET /v1/auth?wait sees a waiting login open as
// soon as its first sync lands, and nothing wakes it while the reply
// stays the same.
func TestAuthWait_FollowsLogin(t *testing.T) {
	phrase, account := otherMnemonic(t)
	d, e := offlineDeps(t)
	synced := make(chan struct{})
	d.firstSync = func(ctx context.Context, _ *anysyncsdk.SDK) error {
		select {
		case <-synced:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	if st := authStatusOf(t, e); st.Revision == "" || st.Authorized {
		t.Fatalf("status before the login: %+v", st)
	}
	if login := postAuth(t, e, `{"mnemonic":`+strconv.Quote(phrase)+`}`); login.Login == nil {
		t.Fatalf("login reply: %+v", login)
	}
	st := authStatusOf(t, e)
	if st.Login == nil || st.Login.AccountId != account {
		t.Fatalf("status of a waiting login: %+v", st)
	}

	// Open the login three sampler ticks on, with waits parked. With
	// nothing to sync from, only the first sample changes the reply, so
	// at most one answer repeats it: the one a reply whose state ran
	// ahead of its revision gets.
	go func() {
		time.Sleep(3 * loginSampleInterval)
		close(synced)
	}()
	unchanged := 0
	for !st.Authorized {
		next := answered(t, d, parkWait(e, st.Revision), "the login")
		if !next.Authorized && sameLoginState(next.Login, st.Login) {
			unchanged++
		}
		st = next
	}
	if unchanged > 1 {
		t.Fatalf("%d answers repeated the reply: the revision moves without a change", unchanged)
	}
	if st.AccountId != account || st.Login != nil {
		t.Fatalf("status once open: %+v", st)
	}
}

// parkWait sends GET /v1/auth?wait=revision in the background. It never
// touches t, so a test that gives up on it can still end cleanly.
func parkWait(e http.Handler, revision string) <-chan *httptest.ResponseRecorder {
	got := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/auth?wait="+url.QueryEscape(revision), nil))
		got <- rec
	}()
	return got
}

// answered decodes a parked wait's reply, or fails when none came in
// time; it then releases the wait before failing.
func answered(t *testing.T, d *deps, got <-chan *httptest.ResponseRecorder, why string) api.AuthStatusResponse {
	t.Helper()
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-got:
	case <-time.After(5 * time.Second):
		d.authWatch.close()
		<-got
		t.Fatalf("%s did not answer the parked wait", why)
	}
	var st api.AuthStatusResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &st) != nil {
		t.Fatalf("GET /v1/auth?wait: %d %s", rec.Code, rec.Body.String())
	}
	return st
}

// A teardown answers a parked wait at once with the closed state.
func TestAuthWait_TeardownReleases(t *testing.T) {
	phrase, _ := otherMnemonic(t)
	d, e := offlineDeps(t)
	if login := postAuth(t, e, `{"mnemonic":`+strconv.Quote(phrase)+`}`); login.Login == nil {
		t.Fatalf("login reply: %+v", login)
	}
	st := authStatusOf(t, e)

	got := parkWait(e, st.Revision)
	time.Sleep(100 * time.Millisecond)
	d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedDeauthorized)
	// A sample that lands before the teardown answers first; follow on.
	next := answered(t, d, got, "the teardown")
	for next.Login != nil {
		next = answered(t, d, parkWait(e, next.Revision), "the teardown")
	}
	if next.Authorized {
		t.Fatalf("status after the teardown: %+v", next)
	}
}

// A client following ?wait through a discard reaches an account list
// without the discarded account, with no wait for the cap.
func TestAuthWait_DiscardDropsAccount(t *testing.T) {
	phrase, account := otherMnemonic(t)
	d, e := offlineDeps(t)
	if login := postAuth(t, e, `{"mnemonic":`+strconv.Quote(phrase)+`}`); login.Login == nil {
		t.Fatalf("login reply: %+v", login)
	}
	st := authStatusOf(t, e)
	if len(st.Accounts) != 1 || st.Accounts[0].Id != account {
		t.Fatalf("accounts of a waiting login: %+v", st.Accounts)
	}

	got := parkWait(e, st.Revision)
	time.Sleep(100 * time.Millisecond)
	expectDiscard(t, e, nil, http.StatusNoContent, "")
	for st = answered(t, d, got, "the discard"); len(st.Accounts) != 0; st = answered(t, d, got, "the dir removal") {
		got = parkWait(e, st.Revision)
	}
	if st.Authorized || st.Login != nil {
		t.Fatalf("status after the discard: %+v", st)
	}
}
