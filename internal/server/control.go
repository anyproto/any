package server

import (
	"crypto/rand"
	"encoding/hex"

	"github.com/anyproto/any/internal/api"
)

// mintToken returns 32 fresh random bytes, in hex.
func mintToken() string {
	var buf [32]byte
	rand.Read(buf[:]) // never returns an error
	return hex.EncodeToString(buf[:])
}

// capabilities reports the lifecycle and pairing operations this server
// accepts. Lifecycle bits follow the ownership mode; Pair follows relay
// configuration.
func (d *deps) capabilities() api.AuthCapabilities {
	managed := d.cfg.Managed()
	return api.AuthCapabilities{
		Deauthorize:   managed,
		SwitchAccount: managed,
		Shutdown:      managed,
		Pair:          d.cfg.P2P.PairingEnabled(),
	}
}
