package server

import (
	"crypto/rand"
	"encoding/hex"

	"github.com/anyproto/any/internal/api"
)

// mintToken returns a fresh random token (32 bytes, hex): the control token
// of a managed server that was not handed one by its host, a standalone
// server's own token, an app token.
func mintToken() string {
	var buf [32]byte
	rand.Read(buf[:]) // never returns an error
	return hex.EncodeToString(buf[:])
}

// capabilities reports the lifecycle operations this server accepts.
// Every bit follows the mode: a managed host owns the server's
// session and lifetime, a standalone server refuses all three.
func (d *deps) capabilities() api.AuthCapabilities {
	managed := d.cfg.Managed()
	return api.AuthCapabilities{
		Deauthorize:   managed,
		SwitchAccount: managed,
		Shutdown:      managed,
	}
}
