package server

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/anyproto/any/internal/config"
)

// writeServerToken mints the standalone server's own token and leaves it at
// path for the CLI, in place of what a server before it left there.
func (d *deps) writeServerToken(path string) error {
	token := d.tokens.issue(&apiToken{owner: true})
	d.tokenFile = path
	return os.WriteFile(path, []byte(token+"\n"), 0o600)
}

// moveServerToken names the file after the address the server has now, and
// keeps the token. The caller holds addrMu.
func (d *deps) moveServerToken(addr string) {
	if d.tokenFile == "" {
		return
	}
	next := config.ServerTokenPath(filepath.Dir(d.tokenFile), netip.MustParseAddrPort(addr))
	if err := os.Rename(d.tokenFile, next); err != nil {
		pidLockLog.Warn("move server token file: " + err.Error())
	}
	d.tokenFile = next
}

func (d *deps) removeServerToken() {
	d.addrMu.Lock()
	defer d.addrMu.Unlock()
	_ = os.Remove(d.tokenFile)
}

// ReadServerToken returns the token that the standalone server on addr left
// under root, and the file it is from; "" when there is none. addr is a
// literal ip:port, as in the file's name.
func ReadServerToken(root, addr string) (token, path string) {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil {
		return "", ""
	}
	path = config.ServerTokenPath(root, ap)
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", ""
	}
	return strings.TrimSpace(string(raw)), path
}
