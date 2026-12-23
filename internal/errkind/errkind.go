// Package errkind names the kind of an error from the types, sentinels
// and codes in its chain, never from its text, so a kind carries no
// user data (paths, titles, ids) and can leave the device.
package errkind

import (
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"

	anystorev1 "github.com/anyproto/any-store"
	anystore "github.com/anyproto/any-store/v2"
	"github.com/anyproto/any-sync-sdk/space"
	"github.com/anyproto/any-sync/app/ocache"
	"github.com/anyproto/any-sync/app/ocache2"
	"github.com/anyproto/any-sync/commonspace/spacestorage"
	"github.com/anyproto/any-sync/commonspace/spacesyncproto"
	syncnet "github.com/anyproto/any-sync/net"
	"github.com/anyproto/go-sqlite"
	"go.uber.org/zap"
)

// Key is the log field that carries the kind.
const Key = "errorKind"

// Unknown is the kind of an error with nothing in its chain to name.
const Unknown = "unknown"

type sentinel struct {
	err  error
	name string
}

// sentinels are matched by identity at each link of the chain.
var sentinels = []sentinel{
	{context.Canceled, "context.Canceled"},
	{context.DeadlineExceeded, "context.DeadlineExceeded"},
	{io.EOF, "io.EOF"},
	{io.ErrUnexpectedEOF, "io.ErrUnexpectedEOF"},
	{net.ErrClosed, "net.ErrClosed"},
	{space.ErrSpaceNotAvailable, "space.ErrSpaceNotAvailable"},
	{space.ErrFileNotAvailable, "space.ErrFileNotAvailable"},
	{space.ErrNetworkUnavailable, "space.ErrNetworkUnavailable"},
	{space.ErrOffline, "space.ErrOffline"},
	{anystore.ErrDocNotFound, "anystore.ErrDocNotFound"},
	{anystore.ErrCollectionNotFound, "anystore.ErrCollectionNotFound"},
	{anystore.ErrIndexNotFound, "anystore.ErrIndexNotFound"},
	{anystore.ErrDBIsNotOpened, "anystore.ErrDBIsNotOpened"},
	{anystore.ErrTxIsReadOnly, "anystore.ErrTxIsReadOnly"},
	{anystore.ErrTxIsUsed, "anystore.ErrTxIsUsed"},
	{anystore.ErrIterClosed, "anystore.ErrIterClosed"},
	{anystore.ErrIncompatibleVersion, "anystore.ErrIncompatibleVersion"},
	{anystore.ErrPageIntegrity, "anystore.ErrPageIntegrity"},
	{anystore.ErrHeaderCorrupt, "anystore.ErrHeaderCorrupt"},
	{anystorev1.ErrDocNotFound, "anystorev1.ErrDocNotFound"},
	{anystorev1.ErrCollectionNotFound, "anystorev1.ErrCollectionNotFound"},
	{anystorev1.ErrQuickCheckFailed, "anystorev1.ErrQuickCheckFailed"},
	{spacestorage.ErrSpaceStorageMissing, "spacestorage.ErrSpaceStorageMissing"},
	{spacesyncproto.ErrSpaceMissing, "spacesyncproto.ErrSpaceMissing"},
	{spacesyncproto.ErrSpaceIsDeleted, "spacesyncproto.ErrSpaceIsDeleted"},
	{spacesyncproto.ErrUnexpected, "spacesyncproto.ErrUnexpected"},
	{ocache.ErrClosed, "ocache.ErrClosed"},
	{ocache2.ErrClosed, "ocache2.ErrClosed"},
	{syncnet.ErrUnableToConnect, "net.ErrUnableToConnect"},
}

// wrappers only carry text around the next link: nothing to name.
var wrappers = map[string]bool{
	"fmt.wrapError":      true,
	"fmt.wrapErrors":     true,
	"errors.errorString": true,
	"errors.joinError":   true,
}

// Of returns err's kind: one part per named link, outermost first,
// joined by "/", such as "space.ErrSpaceNotAvailable/sqlite:SQLITE_NOTADB"
// or "fs.PathError/EACCES". "" for nil, Unknown when nothing is named.
func Of(err error) string {
	if err == nil {
		return ""
	}
	parts := walk(err, nil)
	if len(parts) == 0 {
		return Unknown
	}
	return strings.Join(parts, "/")
}

// Field is the errorKind log field for err.
func Field(err error) zap.Field { return zap.String(Key, Of(err)) }

func walk(err error, parts []string) []string {
	for err != nil {
		part, leaf := name(err)
		if part != "" && (len(parts) == 0 || parts[len(parts)-1] != part) {
			parts = append(parts, part)
		}
		if leaf {
			return parts
		}
		switch u := err.(type) {
		case interface{ Unwrap() []error }:
			for _, e := range u.Unwrap() {
				parts = walk(e, parts)
			}
			return parts
		case interface{ Unwrap() error }:
			err = u.Unwrap()
		default:
			return parts
		}
	}
	return parts
}

// name names one link of the chain; leaf stops the walk below it.
func name(err error) (part string, leaf bool) {
	for _, s := range sentinels {
		if err == s.err {
			return s.name, true
		}
	}
	switch e := err.(type) {
	case syscall.Errno:
		return errnoName(e), true
	case *net.DNSError:
		return dnsName(e), true
	case *net.OpError:
		return "net.OpError:" + e.Op, false
	}
	typ := strings.TrimPrefix(fmt.Sprintf("%T", err), "*")
	switch {
	case wrappers[typ]:
		return "", false
	case strings.HasPrefix(typ, "sqlite."):
		return "sqlite:" + sqlite.ErrCode(err).String(), true
	}
	return typ, false
}

func dnsName(e *net.DNSError) string {
	switch {
	case e.IsNotFound:
		return "net.DNSError:not_found"
	case e.IsTimeout:
		return "net.DNSError:timeout"
	case e.IsTemporary:
		return "net.DNSError:temporary"
	}
	return "net.DNSError"
}
