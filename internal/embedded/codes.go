package embedded

import (
	"errors"
	"syscall"

	"github.com/anyproto/any/internal/indexer"
	"github.com/anyproto/any/internal/server"
)

// Result codes: the outcome of Start and SetDeviceState as both mobile
// shims return it. 0 means the server is up with a bound listener;
// non-zero means an error, with the message explaining why (code 9 keeps
// the server running without a listening socket). Hosts mirror these
// values: never renumber, only add.
const (
	// CodeOK: the server is up and bound.
	CodeOK int32 = 0
	// CodeAlreadyRunning: a server is already started in this process
	// (ErrAlreadyRunning). Stop it before starting again.
	CodeAlreadyRunning int32 = 1
	// CodeBadDataDir: the data dir is empty or cannot be created
	// (ErrBadDataDir).
	CodeBadDataDir int32 = 2
	// CodeBootFailed: any other boot failure (*BootError).
	CodeBootFailed int32 = 3
	// CodeIndexRebuildRequired: the boot could not rebuild a search index
	// it refused (indexer.ErrIndexRebuildRequired). The host deletes the
	// account's index dir and retries.
	CodeIndexRebuildRequired int32 = 4
	// CodeBadOptions: the mode, the control token, the nodeconf, the relay
	// URLs, the global P2P flag, or the device state is invalid
	// (ErrBadOptions). A host bug, never retryable.
	CodeBadOptions int32 = 5
	// CodeStorageFull: the disk is full (server.StorageFull). The host
	// frees space and retries.
	CodeStorageFull int32 = 6
	// CodeStoreCorrupt: the account's sdk.db has a broken header or a page
	// that fails its checksum (server.StoreCorrupt). It is never repaired
	// in place.
	CodeStoreCorrupt int32 = 7
	// CodeNotRunning: SetDeviceState found no running server (ErrNotRunning);
	// the state is remembered for the next Start.
	CodeNotRunning int32 = 8
	// CodeListenFailed: the server is running without a listening socket
	// (ErrListen). Call again, or stop and start.
	CodeListenFailed int32 = 9
	// CodeAddressInUse: another program has the port Start was given. The
	// host starts again on another port, and its file links change.
	CodeAddressInUse int32 = 10
)

// Code maps a Start or SetDeviceState error to its result code; nil is
// CodeOK. A full disk is checked first: freeing space is the fix even when
// it broke the data dir or an index rebuild.
func Code(err error) int32 {
	switch {
	case err == nil:
		return CodeOK
	case server.StorageFull(err):
		return CodeStorageFull
	case errors.Is(err, ErrNotRunning):
		return CodeNotRunning
	case errors.Is(err, ErrListen):
		return CodeListenFailed
	case errors.Is(err, ErrAlreadyRunning):
		return CodeAlreadyRunning
	case errors.Is(err, ErrBadDataDir):
		return CodeBadDataDir
	case errors.Is(err, ErrBadOptions):
		return CodeBadOptions
	case errors.Is(err, indexer.ErrIndexRebuildRequired):
		return CodeIndexRebuildRequired
	case server.StoreCorrupt(err):
		return CodeStoreCorrupt
	case errors.Is(err, syscall.EADDRINUSE):
		return CodeAddressInUse
	default:
		return CodeBootFailed
	}
}
