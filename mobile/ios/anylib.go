// Package main is the C-archive surface that embeds the `any` engine in
// an iOS app. Built with `-tags mobile -buildmode=c-archive` it
// links the full embedded dependency graph (any-sync + libp2p + QUIC +
// the modernc SQLite shim) and exposes ten C entry points the Swift
// side calls over its lifecycle: AnyLibStart, AnyLibStartWithMode,
// AnyLibStartWithTokens, AnyLibStartWithOptions, AnyLibSetDeviceState,
// AnyLibStop, AnyLibStopNow, AnyLibTrim, AnyLibDumpGoroutines and
// AnyLibVersion.
//
// It lives under mobile/ rather than cmd/ because cmd/ is Go's convention
// for runnable binaries and a c-archive is not one — the Android gomobile
// shim sits beside it at mobile/android.
//
// All real lifecycle logic lives in internal/embedded — the shared,
// build-tag-free core both mobile shims sit on. This package is a thin
// host-idiom adapter: the //export wrappers only marshal C<->Go types and
// return the core's start codes (embedded.Code), which the Swift side
// mirrors. The plain Go functions (startEngine / setDeviceState /
// stopEngine / dumpGoroutines / copyBounded) carry the Go side of the bridge and are what the host-build test
// suite exercises; the //export wrappers themselves cannot be called from
// `go test`, and neither can anything typed in terms of C (cgo is not
// permitted in _test.go). That's why the core below is pure Go and the
// cgo layer is a two-line adapter over it.
package main

/*
#include <stdint.h>

// AnyLibStartResult carries the outcome of the four AnyLibStart functions
// and AnyLibSetDeviceState: the status code, listener generation, bound
// address, and — on failure — the engine's explanation.
//
// Fixed-size buffers returned BY VALUE, deliberately: no malloc, no
// free, no lifetime contract for the caller to get wrong. Both buffers
// are always NUL-terminated at the boundary, so a long message loses
// its tail rather than the terminator (512 bytes holds the observed
// boot errors).
//
// code:
//   0  ok
//   1  already running (stop the current instance first)
//   2  bad data directory (empty, or not creatable)
//   3  boot failed
//   4  the boot could not rebuild the search index it refused
//   5  bad options (unknown mode, managed without a control token, a
//      nodeconfYAML that isn't YAML or names no networkId, invalid
//      relayUrls, out-of-range globalP2P, NULL options, or an invalid
//      state passed to AnyLibSetDeviceState)
//   6  the disk is full (free space and retry)
//   7  the account's sdk.db is damaged (never repaired in place)
//   8  not running (the state is remembered for the next start)
//   9  listen failed (the engine is up without a listening socket; retry,
//      or stop and start)
//  10  another program has the port of listenAddr (start again on another one)
typedef struct {
    int32_t code;
    int64_t listenerGeneration; // 1 on start, incremented on each listener replacement; 0 on failure
    char    address[64];        // "127.0.0.1:53421" when code == 0, empty otherwise
    char    message[512];       // the engine's own detail when code != 0, empty on success
} AnyLibStartResult;

// AnyLibStartOptions carries the host-supplied inputs for
// AnyLibStartWithOptions. Any string pointer may be NULL and reads as an
// empty string. globalP2P is a tristate: 0 default, 1 enabled, -1 disabled
// (explicit relayUrls remain available for relay-only device pairing).
typedef struct {
    const char* dataDir;
    const char* listenAddr;
    const char* nodeconfYAML;
    const char* pushPeerId;
    const char* pushAddrs;
    const char* relayUrls;
    const char* mode;
    const char* controlToken;
    int32_t     globalP2P;
    int32_t     requireTokens;
} AnyLibStartOptions;
*/
import "C"

import (
	"fmt"
	"unicode/utf8"
	"unsafe"

	"github.com/anyproto/any/internal/embedded"
)

// startResult is the Go-side mirror of C.AnyLibStartResult. Keeping the
// outcome in a plain Go value is what makes the whole translation
// testable on the host: the cgo layer below does nothing but copy these
// fields into the C struct.
type startResult struct {
	address            string
	message            string
	listenerGeneration int64
	code               int32
}

// startOptions is the Go-side mirror of C.AnyLibStartOptions.
type startOptions struct {
	dataDir       string
	listenAddr    string
	nodeconfYAML  string
	pushPeerId    string
	pushAddrs     string
	relayUrls     string
	mode          string
	controlToken  string
	globalP2P     int32
	requireTokens bool
}

// startEngineWithOptions translates structured options (including nil guard
// and the globalP2P tristate) into embedded.Options and boots the engine.
// It is the testable core behind AnyLibStartWithOptions.
func startEngineWithOptions(opts *startOptions) startResult {
	if opts == nil {
		err := fmt.Errorf("%w: nil AnyLibStartOptions", embedded.ErrBadOptions)
		return startResult{code: embedded.Code(err), message: err.Error()}
	}
	var globalP2P *bool
	switch opts.globalP2P {
	case 0:
	case 1:
		v := true
		globalP2P = &v
	case -1:
		v := false
		globalP2P = &v
	default:
		err := fmt.Errorf("%w: invalid globalP2P %d (want -1, 0, or 1)", embedded.ErrBadOptions, opts.globalP2P)
		return startResult{code: embedded.Code(err), message: err.Error()}
	}
	return startEngine(embedded.Options{
		DataDir:          opts.dataDir,
		ListenAddr:       opts.listenAddr,
		NodeconfYAML:     opts.nodeconfYAML,
		PushPeerId:       opts.pushPeerId,
		PushAddrs:        opts.pushAddrs,
		RelayUrls:        opts.relayUrls,
		GlobalP2PEnabled: globalP2P,
		Mode:             opts.mode,
		ControlToken:     opts.controlToken,
		RequireTokens:    opts.requireTokens,
	})
}

// startEngine boots the embedded engine and blocks until the listener
// binds (returning embedded.CodeOK, the bound host:port and generation) or
// boot fails (returning a code and the underlying error's message). It is
// the testable core behind the //export AnyLibStart wrapper.
//
// The search index is not a host parameter: FTS on, no embedder, same as
// the Android bind.
func startEngine(opts embedded.Options) startResult {
	res, err := embedded.StartWithResult(opts)
	if err != nil {
		return startResult{code: embedded.Code(err), message: err.Error()}
	}
	return startResult{
		code:               embedded.CodeOK,
		address:            res.Address,
		listenerGeneration: res.ListenerGeneration,
	}
}

// setDeviceState is the testable core behind AnyLibSetDeviceState
// (0 background, 1 foreground).
func setDeviceState(state int32) startResult {
	res, err := embedded.SetDeviceState(embedded.DeviceState(state))
	if err != nil {
		return startResult{code: embedded.Code(err), message: err.Error()}
	}
	return startResult{
		code:               embedded.CodeOK,
		address:            res.Address,
		listenerGeneration: res.ListenerGeneration,
	}
}

// stopEngine tears down the running engine via the core. graceful waits
// for the drain (embedded.Stop(true)); non-graceful returns promptly
// (embedded.StopNow). It is the testable core behind the //export
// AnyLibStop / AnyLibStopNow wrappers.
func stopEngine(graceful bool) {
	if graceful {
		embedded.Stop(true)
		return
	}
	embedded.StopNow()
}

// copyBounded writes s into dst, truncating so dst always ends
// NUL-terminated within its own bounds. It is the whole safety argument
// for the fixed-size buffers, so it is pure Go and directly tested.
//
// Truncation lands on a UTF-8 rune boundary: the strings that reach here
// are Go error texts and several carry an em dash, so a byte-exact cut
// could leave a half-encoded rune that Swift's
// String(validatingCString:) rejects outright. Dropping the partial rune
// costs at most three bytes of an already-truncated message.
func copyBounded(dst []byte, s string) {
	if len(dst) == 0 {
		return
	}
	if lim := len(dst) - 1; len(s) > lim {
		s = s[:lim]
		for len(s) > 0 {
			// DecodeLastRuneInString reports (RuneError, 1) only for an
			// invalid encoding; a genuine U+FFFD decodes with size 3, so
			// this trims the partial rune without eating a real one.
			if r, size := utf8.DecodeLastRuneInString(s); r != utf8.RuneError || size > 1 {
				break
			}
			s = s[:len(s)-1]
		}
	}
	dst[copy(dst, s)] = 0
}

// fillC is the only bridge between the pure-Go core and the C buffers:
// it reinterprets the C char array as bytes and hands it to copyBounded.
func fillC(dst []C.char, s string) {
	copyBounded(unsafe.Slice((*byte)(unsafe.Pointer(&dst[0])), len(dst)), s)
}

// versionString is allocated ONCE, at package init, and never freed.
// That is the whole lifetime contract for AnyLibVersion: the version is
// a build-stamped constant, so one allocation per process is honest and
// the caller has nothing to release. Do not hand this pointer to free().
var versionString = C.CString(embedded.Version())

// AnyLibStart boots the embedded engine with its data under dataDir,
// listening on listenAddr (pass "127.0.0.1:0" for an OS-assigned
// ephemeral port), joining the network described by nodeconfYAML.
//
// pushPeerId / pushAddrs configure the push-notification node. It is a
// direct out-of-band peer, not part of nodeconfYAML, but it pairs with
// the nodeconf choice (staging vs prod), so the host passes both from
// the same place. pushAddrs is comma-separated, the same format
// ANY_PUSH_ADDRS parses (e.g. "quic://host:port"). Empty strings select
// the production push node when nodeconfYAML is empty too, and turn push
// off (409 push.disabled) when it is not.
//
// It blocks until the listener binds, then returns code 0 with the bound
// address, or a non-zero code with the engine's own error message. See
// the AnyLibStartResult typedef and embedded.Code.
//
// Any argument may be NULL and reads as an empty string (C.GoString
// treats NULL as ""), which spares the Swift caller a strdup for each
// argument it leaves empty.
//
//export AnyLibStart
func AnyLibStart(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs *C.char) C.AnyLibStartResult {
	return AnyLibStartWithMode(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs, nil, nil)
}

// toCResult copies a Go startResult into the value-returned C struct.
func toCResult(res startResult) C.AnyLibStartResult {
	var out C.AnyLibStartResult
	out.code = C.int32_t(res.code)
	out.listenerGeneration = C.int64_t(res.listenerGeneration)
	fillC(out.address[:], res.address)
	fillC(out.message[:], res.message)
	return out
}

// AnyLibStartWithMode is AnyLibStart plus the ownership mode. mode is
// "standalone" (or NULL/empty — the AnyLibStart behavior: the account
// resolves from the wallet on disk) or "managed": the host states the
// account over POST /v1/auth on every launch, keys never touch disk,
// and DELETE /v1/auth, account switch and POST /v1/shutdown are
// accepted only with controlToken (X-Any-Control-Token). A managed
// start without a token, or an unknown mode, fails with code 5 (see
// embedded.ErrBadOptions) before anything touches the data dir.
//
//export AnyLibStartWithMode
func AnyLibStartWithMode(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs, mode, controlToken *C.char) C.AnyLibStartResult {
	return AnyLibStartWithTokens(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs, mode, controlToken, 0)
}

// AnyLibStartWithTokens is AnyLibStartWithMode plus the token requirement: with
// a non-zero requireTokens only the few public routes answer a call without a
// token. A managed host gets one from POST /v1/tokens, which takes controlToken.
//
//export AnyLibStartWithTokens
func AnyLibStartWithTokens(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs, mode, controlToken *C.char, requireTokens C.int32_t) C.AnyLibStartResult {
	return toCResult(startEngine(embedded.Options{
		DataDir:       C.GoString(dataDir),
		ListenAddr:    C.GoString(listenAddr),
		NodeconfYAML:  C.GoString(nodeconfYAML),
		PushPeerId:    C.GoString(pushPeerId),
		PushAddrs:     C.GoString(pushAddrs),
		Mode:          C.GoString(mode),
		ControlToken:  C.GoString(controlToken),
		RequireTokens: requireTokens != 0,
	}))
}

// AnyLibStartWithOptions boots the embedded engine from an AnyLibStartOptions
// struct, supporting comma-separated HTTPS relayUrls and the globalP2P
// tristate (0 default, 1 enabled, -1 disabled). A NULL pointer or out-of-range
// globalP2P returns code 5 (embedded.CodeBadOptions).
//
//export AnyLibStartWithOptions
func AnyLibStartWithOptions(opts *C.AnyLibStartOptions) C.AnyLibStartResult {
	if opts == nil {
		return toCResult(startEngineWithOptions(nil))
	}
	return toCResult(startEngineWithOptions(&startOptions{
		dataDir:       C.GoString(opts.dataDir),
		listenAddr:    C.GoString(opts.listenAddr),
		nodeconfYAML:  C.GoString(opts.nodeconfYAML),
		pushPeerId:    C.GoString(opts.pushPeerId),
		pushAddrs:     C.GoString(opts.pushAddrs),
		relayUrls:     C.GoString(opts.relayUrls),
		mode:          C.GoString(opts.mode),
		controlToken:  C.GoString(opts.controlToken),
		globalP2P:     int32(opts.globalP2P),
		requireTokens: opts.requireTokens != 0,
	}))
}

// AnyLibSetDeviceState reports the app's lifecycle state (0 background,
// 1 foreground), replacing a dead loopback listener and returning the
// current address and listenerGeneration. Call it off the main thread: in
// rare cases the listener probe can take up to about a second. Safe when
// not running (returns code 8 and remembers the state for the next start).
//
//export AnyLibSetDeviceState
func AnyLibSetDeviceState(state C.int32_t) C.AnyLibStartResult {
	return toCResult(setDeviceState(int32(state)))
}

// AnyLibStop gracefully stops the engine: it cancels the run context,
// waits for the graceful drain to complete, returns the closed engine's
// heap to the OS (two garbage collections), and clears the handle. Call it
// off the main thread. This is the async-stop path the Swift
// stop(graceful:) calls.
//
//export AnyLibStop
func AnyLibStop() {
	stopEngine(true)
}

// AnyLibStopNow hard-stops the engine and returns promptly (well under
// 1s): it cancels the run context to force the listener closed but does
// NOT wait for a clean drain. The iOS beginBackgroundTask expiration
// handler calls this synchronously, so it must not block on shutdown.
//
//export AnyLibStopNow
func AnyLibStopNow() {
	stopEngine(false)
}

// AnyLibTrim returns the heap the engine no longer uses to the OS. Call it
// on didReceiveMemoryWarningNotification, off the main thread: it blocks
// for two garbage collections. Safe when the engine is not running.
//
//export AnyLibTrim
func AnyLibTrim() {
	embedded.Trim()
}

// AnyLibDumpGoroutines writes every goroutine's stack to path and returns
// 0, or 1 when the file cannot be written. Call it when a stop overruns
// its deadline: it needs no listener.
//
//export AnyLibDumpGoroutines
func AnyLibDumpGoroutines(path *C.char) C.int32_t {
	return C.int32_t(dumpGoroutines(C.GoString(path)))
}

// dumpGoroutines is the testable core behind AnyLibDumpGoroutines.
func dumpGoroutines(path string) int32 {
	if embedded.DumpGoroutines(path) != nil {
		return 1
	}
	return 0
}

// AnyLibVersion returns the build-stamped version string of the linked
// archive ("any <version> (commit <sha>, built <ts>)"), so the host can
// report which one it is actually running.
//
// The pointer is valid for the process lifetime and must NOT be freed —
// it is allocated once at init (see versionString). Callable before
// AnyLibStart.
//
//export AnyLibVersion
func AnyLibVersion() *C.char {
	return versionString
}

func main() {}
