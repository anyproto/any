package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"

	"github.com/labstack/echo/v4"
)

// fileLinkKey derives the key that signs file links from the control token
// (docs/32-local-auth.md § File links). It opens the fileLink routes only, so
// a host may give it to a page.
func fileLinkKey(controlToken string) []byte {
	return hmacSHA256([]byte(controlToken), "any file links v1")
}

// fileLinkSig is the `sig` of the escaped path for the account.
func fileLinkSig(linkKey []byte, accountId, path string) string {
	return hex.EncodeToString(hmacSHA256(linkKey, accountId+"\n"+path))
}

func hmacSHA256(key []byte, message string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(message))
	return mac.Sum(nil)
}

// fileLinkToken checks the `sig` of a request to a fileLink route; the token
// it stands for has full access and ends with the request. sent is true also
// for a wrong one. Without a control token anyone could sign, so a standalone
// server takes no links.
func (d *deps) fileLinkToken(c echo.Context) (tok *apiToken, sent bool) {
	if d.controlToken == "" || !c.QueryParams().Has("sig") {
		return nil, false
	}
	want := fileLinkSig(fileLinkKey(d.controlToken), d.accountID(), c.Request().URL.EscapedPath())
	if !hmac.Equal([]byte(c.QueryParam("sig")), []byte(want)) {
		return nil, true
	}
	return &apiToken{}, true
}
