//go:build android || gomobile

// Package mobile is the gomobile bind surface for embedding the any HTTP
// server inside an Android (or, in principle, iOS) process. Only basic
// types cross the bridge — keep the surface flat: top-level funcs over
// strings and errors, plus StartResult, a struct of basic fields. All
// lifecycle logic lives in internal/embedded; this
// package is a thin host-idiom adapter over it so both mobile shims (this
// gomobile one and the iOS c-archive at mobile/ios) share one tested core.
//
// The package is NAMED mobile while its directory is mobile/android:
// gomobile derives the generated Java class from the package name, so the
// name is the AAR's public API and the directory is free to move. Do not
// "fix" the mismatch.
package mobile

import (
	"fmt"

	"github.com/anyproto/any/internal/embedded"
)

// Start boots the any server. dataDir maps to Context.getFilesDir() on Android.
// listenAddr is typically "127.0.0.1:2046"; pass "127.0.0.1:0" to let the OS
// pick a free port (read it back with Address()). nodeconfYAML overrides
// the network: pass "" for the embedded PRODUCTION nodeconf that ships in
// the AAR, or a conf's YAML text to join another network (staging, local
// infra). Hosts targeting production need not vendor a copy of the conf —
// an AAR bump carries a new one.
//
// Returns once the server has bound the listener (success) or failed during
// wallet / SDK / listener setup (error). The error string is suitable for
// surfacing to the host app — it carries the underlying Go error message.
// Subsequent calls while a server is running return an error.
//
// The gomobile bind surface keeps the bound address out of the return tuple
// (a flat `error`-only signature); read it back with Address(). Index policy:
// BM25 on, embedder "none".
func Start(dataDir, listenAddr, nodeconfYAML string) error {
	return StartWithPush(dataDir, listenAddr, nodeconfYAML, "", "")
}

// StartWithPush is Start plus the push-notification node. The
// push node is a direct out-of-band peer, not part of nodeconfYAML — it
// pairs with the nodeconf choice, so a host overriding the network passes
// both from the same place. pushPeerId is the node's peer id; pushAddrs
// its dial addresses, comma-separated (same format ANY_PUSH_ADDRS
// parses, e.g. "quic://host:port" or "host:port"). Empty strings are the
// Start behavior: the production push node when nodeconfYAML is empty
// too, push off (409 push.disabled) when it is not.
func StartWithPush(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs string) error {
	return StartWithMode(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs, "", "")
}

// StartWithMode is StartWithPush plus the ownership mode. mode is
// "standalone" (or "" — the Start behavior: the account resolves from
// the wallet on disk) or "managed": the host states the account over
// POST /v1/auth on every launch, keys never touch disk, and
// DELETE /v1/auth, account switch and POST /v1/shutdown are accepted
// only with controlToken (X-Any-Control-Token). A managed start without
// a token is an error (embedded.ErrBadOptions).
func StartWithMode(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs, mode, controlToken string) error {
	_, err := startResult(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs, mode, controlToken, false)
	return err
}

const (
	// DeviceBackground reports the app left the screen and may be suspended.
	DeviceBackground int32 = int32(embedded.DeviceBackground)
	// DeviceForeground reports the app returned to the screen.
	DeviceForeground int32 = int32(embedded.DeviceForeground)

	// GlobalP2PDefault lets the core decide global P2P from the network
	// and RelayUrls.
	GlobalP2PDefault int32 = 0
	// GlobalP2PEnabled forces global P2P on.
	GlobalP2PEnabled int32 = 1
	// GlobalP2PDisabled forces global P2P off while keeping explicit
	// RelayUrls available for relay-only device pairing.
	GlobalP2PDisabled int32 = -1
)

// StartOptions holds the host-supplied configuration for StartWithOptions.
type StartOptions struct {
	DataDir       string
	ListenAddr    string
	NodeconfYAML  string
	PushPeerId    string
	PushAddrs     string
	RelayUrls     string
	Mode          string
	ControlToken  string
	GlobalP2P     int32
	RequireTokens bool
}

// String formats StartOptions without leaking ControlToken into Java toString()
// or crash logs.
func (o *StartOptions) String() string {
	if o == nil {
		return "<nil>"
	}
	tok := ""
	if o.ControlToken != "" {
		tok = "[REDACTED]"
	}
	return fmt.Sprintf("StartOptions{DataDir:%q ListenAddr:%q Mode:%q RelayUrls:%q GlobalP2P:%d RequireTokens:%t ControlToken:%s}",
		o.DataDir, o.ListenAddr, o.Mode, o.RelayUrls, o.GlobalP2P, o.RequireTokens, tok)
}

// StartResult is the outcome of StartWithResult and SetDeviceState. Code is
// the result code (embedded.Code, matching the iOS shim): 0 means the server
// is up with Address bound and ListenerGeneration >= 1; any other code means
// an error, with Message explaining why.
type StartResult struct {
	Address            string
	Message            string
	ListenerGeneration int64
	Code               int32
}

// StartWithResult is StartWithMode with a typed outcome: it never throws,
// and a failed start carries its code in the result.
func StartWithResult(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs, mode, controlToken string) *StartResult {
	return StartWithTokens(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs, mode, controlToken, false)
}

// StartWithTokens is StartWithResult plus the token requirement: with
// requireTokens only the few public routes answer a call without a token. A
// managed host gets one from POST /v1/tokens, which takes controlToken.
func StartWithTokens(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs, mode, controlToken string, requireTokens bool) *StartResult {
	res, err := startResult(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs, mode, controlToken, requireTokens)
	if err != nil {
		return &StartResult{Code: embedded.Code(err), Message: err.Error()}
	}
	return &StartResult{
		Code:               embedded.CodeOK,
		Address:            res.Address,
		ListenerGeneration: res.ListenerGeneration,
	}
}

// StartWithOptions boots the embedded server with a structured options bag,
// including comma-separated HTTPS RelayUrls and the GlobalP2P tristate
// (GlobalP2PDefault, GlobalP2PEnabled, GlobalP2PDisabled). A nil opts or an
// out-of-range GlobalP2P returns embedded.CodeBadOptions.
func StartWithOptions(opts *StartOptions) *StartResult {
	if opts == nil {
		err := fmt.Errorf("%w: nil StartOptions", embedded.ErrBadOptions)
		return &StartResult{Code: embedded.Code(err), Message: err.Error()}
	}
	var globalP2P *bool
	switch opts.GlobalP2P {
	case GlobalP2PDefault:
	case GlobalP2PEnabled:
		v := true
		globalP2P = &v
	case GlobalP2PDisabled:
		v := false
		globalP2P = &v
	default:
		err := fmt.Errorf("%w: invalid GlobalP2P %d (want -1, 0, or 1)", embedded.ErrBadOptions, opts.GlobalP2P)
		return &StartResult{Code: embedded.Code(err), Message: err.Error()}
	}
	res, err := embedded.StartWithResult(embedded.Options{
		DataDir:          opts.DataDir,
		ListenAddr:       opts.ListenAddr,
		NodeconfYAML:     opts.NodeconfYAML,
		PushPeerId:       opts.PushPeerId,
		PushAddrs:        opts.PushAddrs,
		RelayUrls:        opts.RelayUrls,
		GlobalP2PEnabled: globalP2P,
		Mode:             opts.Mode,
		ControlToken:     opts.ControlToken,
		RequireTokens:    opts.RequireTokens,
	})
	if err != nil {
		return &StartResult{Code: embedded.Code(err), Message: err.Error()}
	}
	return &StartResult{
		Code:               embedded.CodeOK,
		Address:            res.Address,
		ListenerGeneration: res.ListenerGeneration,
	}
}

// SetDeviceState reports the app's lifecycle state (DeviceBackground or
// DeviceForeground), replaces a dead loopback listener, and returns the
// current Address and ListenerGeneration. Call it off the main thread: in
// rare cases the listener probe can take up to about a second. Safe when
// not running (returns code 8 and remembers the state for the next Start).
func SetDeviceState(state int32) *StartResult {
	res, err := embedded.SetDeviceState(embedded.DeviceState(state))
	if err != nil {
		return &StartResult{Code: embedded.Code(err), Message: err.Error()}
	}
	return &StartResult{
		Code:               embedded.CodeOK,
		Address:            res.Address,
		ListenerGeneration: res.ListenerGeneration,
	}
}

// startResult is the one call into the core. The index policy (FTS on, no
// embedder) is not a bind parameter.
func startResult(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs, mode, controlToken string, requireTokens bool) (embedded.Result, error) {
	return embedded.StartWithResult(embedded.Options{
		DataDir:       dataDir,
		ListenAddr:    listenAddr,
		NodeconfYAML:  nodeconfYAML,
		PushPeerId:    pushPeerId,
		PushAddrs:     pushAddrs,
		Mode:          mode,
		ControlToken:  controlToken,
		RequireTokens: requireTokens,
	})
}

// Stop signals graceful shutdown, waits for the server to exit and returns
// its heap to the OS (two garbage collections); call it off the main thread.
// Safe to call when the server is not running.
func Stop() error {
	embedded.Stop(true)
	return nil
}

// StopNow hard-stops the server and returns promptly without waiting for a
// clean drain. Use it from a deadline-bounded teardown (e.g. an OS-imposed
// background-task expiration). Safe to call when the server is not running.
func StopNow() {
	embedded.StopNow()
}

// Trim returns the heap the server no longer uses to the OS. Call it from
// onTrimMemory, off the main thread: it blocks for two garbage collections.
// Safe to call when the server is not running.
func Trim() {
	embedded.Trim()
}

// DumpGoroutines writes every goroutine's stack to path, replacing the file.
// Call it when a stop overruns its deadline: it needs no listener.
func DumpGoroutines(path string) error {
	return embedded.DumpGoroutines(path)
}

// Address returns the actually-bound listen address (host:port). Differs
// from the listenAddr passed to Start when ":0" was used and the OS picked
// a port. Empty when the server is not running.
func Address() string {
	return embedded.Address()
}

// Version returns the build-stamped version string ("any <version> (commit
// <sha>, built <ts>)").
func Version() string {
	return embedded.Version()
}
