package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	"github.com/anyproto/any/internal/api"
)

// authWaitCap is how long GET /v1/auth?wait holds a request whose
// version has not moved; it then answers with the same state.
var authWaitCap = 25 * time.Second

// authWatch versions the GET /v1/auth reply: every change of
// authorized, accountId or login moves the version, and
// GET /v1/auth?wait parks until it moves. The zero value is ready.
type authWatch struct {
	mu sync.Mutex
	// boot is random per server, so a version from another one never
	// matches and its wait answers at once.
	boot string
	seq  uint64
	// moved is closed by the next bump or by close.
	moved  chan struct{}
	closed bool
}

// bump moves the version. Call it after the state it covers is written.
func (w *authWatch) bump() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	w.releaseLocked()
}

// close ends every wait, present and future: the server is stopping.
func (w *authWatch) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	w.releaseLocked()
}

func (w *authWatch) releaseLocked() {
	if w.moved != nil {
		close(w.moved)
		w.moved = nil
	}
}

// current returns the version, a channel closed once it moves, and
// whether waits are over. Read it before the state it versions, so a
// reply never carries a version newer than its state.
func (w *authWatch) current() (version string, moved <-chan struct{}, closed bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.boot == "" {
		w.boot = rand.Text()
	}
	if w.moved == nil {
		w.moved = make(chan struct{})
	}
	return w.boot + "." + strconv.FormatUint(w.seq, 10), w.moved, w.closed
}

// wait returns once the version differs from version, authWaitCap has
// passed, the watch is closed or ctx is done.
func (w *authWatch) wait(ctx context.Context, version string) {
	timer := time.NewTimer(authWaitCap)
	defer timer.Stop()
	for {
		cur, moved, closed := w.current()
		if cur != version || closed {
			return
		}
		select {
		case <-moved:
		case <-timer.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// sameLoginState reports whether a and b render the same JSON: the
// sampler stores a sample, and moves the version, only on a change.
func sameLoginState(a, b *api.LoginState) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}
