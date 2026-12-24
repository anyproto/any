package embedded

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
	"github.com/anyproto/any/internal/config"
)

// TestFileLinkSurvivesRestart loads an avatar by its URL alone, before and
// after a restart with the same control token and port. The link is signed
// here as an app does it, from docs/32-local-auth.md § File links.
func TestFileLinkSurvivesRestart(t *testing.T) {
	resetState(t)
	defer resetState(t)
	const controlToken, path = "the control token of the app", "/v1/account/icon"
	opts := Options{
		DataDir: t.TempDir(), ListenAddr: loopbackEphemeral, NodeconfYAML: nodeconfFixture(t), LocalDiscovery: new(bool),
		Mode: config.ModeManaged, ControlToken: controlToken, RequireTokens: true,
	}
	addr, err := Start(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, app := t.Context(), client.New(addr, 30*time.Second).WithControlToken(controlToken)
	account, err := app.Authorize(ctx, api.AuthRequest{})
	if err != nil {
		t.Fatal(err)
	}
	token, err := app.CreateToken(ctx, api.TokenRequest{Name: "app"})
	if err != nil {
		t.Fatal(err)
	}
	image := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 2000)...)
	// An error is expected: the avatar is stored, and there is no network to
	// publish it to.
	_, _ = app.WithToken(token.Token).AccountSetIcon(ctx, bytes.NewReader(image), "")

	sign := func(key []byte, message string) []byte {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(message))
		return mac.Sum(nil)
	}
	linkKey := sign([]byte(controlToken), "any file links v1")
	link := "http://" + addr + path + "?sig=" + hex.EncodeToString(sign(linkKey, account.AccountId+"\n"+path))
	loads := func() bool {
		t.Helper()
		resp, err := http.Get(link)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return err == nil && resp.StatusCode == http.StatusOK && bytes.Equal(body, image)
	}
	if !loads() {
		t.Fatal("the link does not load the avatar")
	}

	Stop(true)
	opts.ListenAddr = addr
	if _, err := Start(opts); err != nil {
		t.Fatalf("start on the same port again: %v", err)
	}
	if loads() {
		t.Fatal("the link loads while no account is open")
	}
	again := client.New(addr, 30*time.Second).WithControlToken(controlToken)
	if _, err := again.Authorize(ctx, api.AuthRequest{Mnemonic: account.Mnemonic}); err != nil {
		t.Fatal(err)
	}
	if !loads() {
		t.Fatal("the link of before the restart does not load the avatar")
	}
}
