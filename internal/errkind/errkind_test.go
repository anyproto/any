package errkind

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	anystorev1 "github.com/anyproto/any-store"
	"github.com/anyproto/any-sync-sdk/space"
	syncnet "github.com/anyproto/any-sync/net"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOf(t *testing.T) {
	const secret = "/Users/alice/Secret Plans"
	dns := &url.Error{Op: "Get", URL: "https://storage.example/blob/" + secret, Err: &net.OpError{
		Op: "dial", Net: "tcp",
		Err: &net.DNSError{Err: "no such host", Name: "storage.example", IsNotFound: true},
	}}
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"plain text", fmt.Errorf("open %s: broken", secret), Unknown},
		{"path errno", fmt.Errorf("load: %w", &fs.PathError{Op: "open", Path: secret, Err: syscall.EACCES}), "fs.PathError/EACCES"},
		{"dns", fmt.Errorf("%w: %w", space.ErrFileNotAvailable, dns), "space.ErrFileNotAvailable/url.Error/net.OpError:dial/net.DNSError:not_found"},
		{"no node", fmt.Errorf("%w: acl: %w", space.ErrNetworkUnavailable, syncnet.ErrUnableToConnect), "space.ErrNetworkUnavailable/net.ErrUnableToConnect"},
		{"cancelled", fmt.Errorf("query %q: %w", secret, context.Canceled), "context.Canceled"},
		{"joined", errors.Join(errors.New(secret), syscall.ENOSPC), "ENOSPC"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Of(tc.err)
			assert.Equal(t, tc.want, got)
			assert.NotContains(t, got, "alice")
		})
	}
}

// A real any-sync space store that is not a database names its SQLite
// code, not the store's path.
func TestOfSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "space.db")
	garbage := make([]byte, 8192)
	for i := range garbage {
		garbage[i] = 0xA5
	}
	require.NoError(t, os.WriteFile(path, garbage, 0o600))
	db, err := anystorev1.Open(context.Background(), path, nil)
	if err == nil {
		_ = db.Close()
	}
	require.Error(t, err)
	got := Of(fmt.Errorf("%w: %w", space.ErrSpaceNotAvailable, fmt.Errorf("load %s: %w", path, err)))
	assert.Equal(t, "space.ErrSpaceNotAvailable/sqlite:SQLITE_NOTADB", got)
}

func TestField(t *testing.T) {
	f := Field(syscall.ENOENT)
	assert.Equal(t, Key, f.Key)
	assert.Equal(t, "ENOENT", f.String)
}
