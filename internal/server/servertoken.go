package server

import (
	"net/netip"
	"os"
	"strings"

	"github.com/anyproto/any/internal/config"
)

// writeServerToken mints the standalone server's own token and leaves it at
// path for the CLI, in place of what a server before it left there.
func (d *deps) writeServerToken(path string) error {
	token := d.tokens.issue(&apiToken{owner: true})
	return os.WriteFile(path, []byte(token+"\n"), 0o600)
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
