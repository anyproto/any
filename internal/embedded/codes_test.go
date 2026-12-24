package embedded

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	anystore "github.com/anyproto/any-store/v2"
	"github.com/anyproto/go-sqlite"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
	"github.com/anyproto/any/internal/indexer"
)

// Each case copies the wraps internal/server and internal/indexer apply;
// TestStartCodeStoreCorrupt covers one real chain end to end.
func TestCode(t *testing.T) {
	enospc := func(op string) error {
		return &os.PathError{Op: op, Path: "/data/A1/x", Err: syscall.ENOSPC}
	}
	sdkOpen := func(err error) error {
		return &BootError{Err: fmt.Errorf("open sdk: anysyncsdk: open sdk db: %w", err)}
	}
	indexRefusal := indexer.RefuseDamaged(fmt.Errorf("btree: page 3: %w", anystore.ErrPageIntegrity))
	rebuildFailed := func(err error) error {
		return &BootError{Err: fmt.Errorf("open indexer: %w",
			fmt.Errorf("rebuild search index: %w (%w)", err, indexRefusal))}
	}
	for name, tc := range map[string]struct {
		err   error
		want  int32
		posix bool // syscall.ENOSPC never comes back on Windows
	}{
		"nil":                                  {nil, CodeOK, false},
		"already running":                      {ErrAlreadyRunning, CodeAlreadyRunning, false},
		"not running":                          {ErrNotRunning, CodeNotRunning, false},
		"not running, wrapped":                 {fmt.Errorf("state: %w", ErrNotRunning), CodeNotRunning, false},
		"listen failed":                        {ErrListen, CodeListenFailed, false},
		"listen failed, wrapped":               {fmt.Errorf("%w: %w", ErrListen, errors.New("emfile")), CodeListenFailed, false},
		"listen failed, port taken":            {fmt.Errorf("%w: %w", ErrListen, syscall.EADDRINUSE), CodeListenFailed, false},
		"listen failed, disk full":             {fmt.Errorf("%w: %w", ErrListen, enospc("listen")), CodeStorageFull, true},
		"bad data dir":                         {ErrBadDataDir, CodeBadDataDir, false},
		"bad data dir, wrapped":                {fmt.Errorf("ensure: %w", ErrBadDataDir), CodeBadDataDir, false},
		"bad data dir, not creatable":          {fmt.Errorf("%w: %w", ErrBadDataDir, &os.PathError{Op: "mkdir", Path: "/x", Err: syscall.ENOTDIR}), CodeBadDataDir, false},
		"bad options":                          {fmt.Errorf("%w: managed mode needs a control token", ErrBadOptions), CodeBadOptions, false},
		"boot error":                           {&BootError{Err: errors.New("listen: permission denied")}, CodeBootFailed, false},
		"unknown error":                        {errors.New("some other error"), CodeBootFailed, false},
		"index rebuild required, bare":         {indexer.ErrIndexRebuildRequired, CodeIndexRebuildRequired, false},
		"index rebuild failed":                 {rebuildFailed(errors.New("remove index db: permission denied")), CodeIndexRebuildRequired, false},
		"index rebuild failed, disk full":      {rebuildFailed(enospc("write")), CodeStorageFull, true},
		"sdk.db quick check":                   {sdkOpen(fmt.Errorf("%w: %w", anystore.ErrQuickCheckFailed, fmt.Errorf("btree: page 2: %w", anystore.ErrPageIntegrity))), CodeStoreCorrupt, false},
		"sdk.db quick check read error":        {sdkOpen(fmt.Errorf("any-store: quick check on db open did not complete: %w", syscall.EIO)), CodeBootFailed, false},
		"sdk.db header":                        {sdkOpen(fmt.Errorf("btree: open: %w", anystore.ErrHeaderCorrupt)), CodeStoreCorrupt, false},
		"sdk.db WAL read past its tail":        {sdkOpen(fmt.Errorf("btree: read page 4: %w", anystore.ErrWALShortRead)), CodeBootFailed, false},
		"sdk.db page checksum":                 {&BootError{Err: fmt.Errorf("open sdk: anysyncsdk: open files store: filestore: open files_local: %w", fmt.Errorf("btree: page 1759: %w", anystore.ErrPageIntegrity))}, CodeStoreCorrupt, false},
		"sdk.db page checksum, cancelled boot": {sdkOpen(errors.Join(fmt.Errorf("btree: page 2: %w", anystore.ErrPageIntegrity), context.Canceled)), CodeBootFailed, false},
		"sdk.db quick check cancelled":         {sdkOpen(fmt.Errorf("%w: %w", anystore.ErrQuickCheckFailed, context.Canceled)), CodeBootFailed, false},
		"sdk.db quick check timed out":         {sdkOpen(fmt.Errorf("%w: %w", anystore.ErrQuickCheckFailed, context.DeadlineExceeded)), CodeBootFailed, false},
		"sdk.db disk full":                     {sdkOpen(enospc("write")), CodeStorageFull, true},
		"any-sync store full":                  {&BootError{Err: fmt.Errorf("open sdk: anysyncx: app start: %w", sqlite.ResultFull.ToError())}, CodeStorageFull, false},
		"account dir full":                     {&BootError{Err: fmt.Errorf("create account dir: %w", enospc("mkdir"))}, CodeStorageFull, true},
		"data dir full":                        {fmt.Errorf("%w: %w", ErrBadDataDir, enospc("mkdir")), CodeStorageFull, true},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.posix && runtime.GOOS == "windows" {
				t.Skip("ENOSPC is a POSIX errno")
			}
			if got := Code(tc.err); got != tc.want {
				t.Fatalf("Code(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}

// A start on a port that another program has reports it, and the host can
// start on another one.
func TestStartCodeAddressInUse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("EADDRINUSE is a POSIX errno")
	}
	resetState(t)
	defer resetState(t)
	taken, err := net.Listen("tcp", loopbackEphemeral)
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()

	opts := Options{DataDir: t.TempDir(), ListenAddr: taken.Addr().String(), NodeconfYAML: nodeconfFixture(t)}
	if _, err = Start(opts); Code(err) != CodeAddressInUse {
		t.Fatalf("start on a taken port: Code(%v) = %d, want %d", err, Code(err), CodeAddressInUse)
	}
	opts.ListenAddr = loopbackEphemeral
	if _, err = Start(opts); err != nil {
		t.Fatalf("start on another port: %v", err)
	}
}

// A standalone relaunch over a torn sdk.db reports CodeStoreCorrupt through
// the real boot chain, with and without the dirty sentinel. Needs the
// staging nodeconf to create the account.
func TestStartCodeStoreCorrupt(t *testing.T) {
	nodeconf, err := os.ReadFile("../../staging.yml")
	if err != nil {
		t.Skipf("staging config not available: %v", err)
	}
	for name, sentinel := range map[string]bool{"quick check": true, "page checksum": false} {
		t.Run(name, func(t *testing.T) {
			resetState(t)
			defer resetState(t)

			root := t.TempDir()
			addr, err := start(root, string(nodeconf))
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			client := &http.Client{Timeout: time.Minute}
			resp, err := client.Post("http://"+addr+"/v1/auth", "application/json", strings.NewReader(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			var auth api.AuthResponse
			err = json.NewDecoder(resp.Body).Decode(&auth)
			resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusOK || auth.AccountId == "" {
				t.Fatalf("create account: %d %+v %v", resp.StatusCode, auth, err)
			}
			Stop(true)

			// Tear page 2, the system namespace root: the quick check reads
			// it on a dirty open, the first catalog read otherwise.
			db := filepath.Join(config.AccountDir(root, auth.AccountId), "sdk", "sdk.db")
			b, err := os.ReadFile(db)
			if err != nil {
				t.Fatal(err)
			}
			const pageSize = 4096
			if len(b) < 2*pageSize {
				t.Fatalf("sdk.db is %d bytes, want at least two pages", len(b))
			}
			for i := pageSize + 100; i < pageSize+600; i++ {
				b[i] ^= 0xff
			}
			if err := os.WriteFile(db, b, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(db + ".lock"); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if sentinel {
				if err := os.WriteFile(db+".lock", nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			_, err = start(root, string(nodeconf))
			if got := Code(err); got != CodeStoreCorrupt {
				t.Fatalf("relaunch over a torn sdk.db: Code(%v) = %d, want %d", err, got, CodeStoreCorrupt)
			}
		})
	}
}
