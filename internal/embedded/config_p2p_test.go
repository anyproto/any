package embedded

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A host that supplied no nodeconf is on the production network, so it
// gets the global layer — and must be able to say no, since this path
// reads neither a config file nor ANY_* env, and publishing a ticket
// into every space's records is one-way.
func TestAssembleConfigGlobalP2P(t *testing.T) {
	on, off := true, false

	t.Run("production default", func(t *testing.T) {
		cfg := assembleConfig(Options{DataDir: "/tmp/x"})
		assert.True(t, cfg.P2P.GlobalEnabled(), "an unconfigured embedded host is on production; the layer should run")
		assert.True(t, cfg.P2P.PairingEnabled())
	})
	t.Run("host opts out", func(t *testing.T) {
		cfg := assembleConfig(Options{DataDir: "/tmp/x", GlobalP2PEnabled: &off})
		assert.False(t, cfg.P2P.GlobalEnabled(), "a host must be able to refuse the endpoint")
		assert.False(t, cfg.P2P.PairingEnabled(), "defaulted relays do not stay on when global P2P is disabled")
	})
	t.Run("named network gets nothing by default", func(t *testing.T) {
		cfg := assembleConfig(Options{DataDir: "/tmp/x", NodeconfYAML: "networkId: local"})
		assert.False(t, cfg.P2P.GlobalEnabled(), "naming a network must not reach Anytype's relays")
		assert.False(t, cfg.P2P.PairingEnabled())
	})
	t.Run("host opts in on a named network without relays", func(t *testing.T) {
		cfg := assembleConfig(Options{DataDir: "/tmp/x", NodeconfYAML: "networkId: local", GlobalP2PEnabled: &on})
		assert.True(t, cfg.P2P.GlobalEnabled(), "an explicit opt-in must be honored")
		assert.Empty(t, cfg.P2P.Global.RelayUrls, "...but no relays may be defaulted in for it")
	})
	t.Run("named network with explicit relays and global opt-out keeps pairing enabled", func(t *testing.T) {
		cfg := assembleConfig(Options{
			DataDir:          "/tmp/x",
			NodeconfYAML:     "networkId: staging",
			RelayUrls:        "https://relay-a.example.com, https://relay-b.example.com ,",
			GlobalP2PEnabled: &off,
		})
		assert.Equal(t, []string{"https://relay-a.example.com", "https://relay-b.example.com"}, cfg.P2P.Global.RelayUrls)
		assert.False(t, cfg.P2P.GlobalEnabled())
		assert.True(t, cfg.P2P.PairingEnabled())
	})
	t.Run("named network with explicit relays and default global enables both", func(t *testing.T) {
		cfg := assembleConfig(Options{
			DataDir:      "/tmp/x",
			NodeconfYAML: "networkId: staging",
			RelayUrls:    "https://relay.example.com",
		})
		assert.True(t, cfg.P2P.GlobalEnabled())
		assert.True(t, cfg.P2P.PairingEnabled())
	})
	t.Run("production with explicit relays keeps host relays over defaults", func(t *testing.T) {
		cfg := assembleConfig(Options{
			DataDir:          "/tmp/x",
			RelayUrls:        "https://custom-relay.example.com",
			GlobalP2PEnabled: &off,
		})
		assert.Equal(t, []string{"https://custom-relay.example.com"}, cfg.P2P.Global.RelayUrls)
		assert.False(t, cfg.P2P.GlobalEnabled())
		assert.True(t, cfg.P2P.PairingEnabled())
	})
}

func TestValidateOptionsRelayUrls(t *testing.T) {
	base := Options{DataDir: "/d", ListenAddr: loopbackEphemeral, NodeconfYAML: "networkId: test"}

	for _, valid := range []string{
		"",
		"  ,  ",
		"https://relay.example.com",
		"https://relay1.example.com:8443, https://relay2.example.com/",
	} {
		opts := base
		opts.RelayUrls = valid
		require.NoError(t, validateOptions(opts), "RelayUrls=%q", valid)
	}

	for _, tc := range []struct {
		raw     string
		wantIdx string
	}{
		{"http://relay.example.com", "relayUrls[0]"},
		{"ftp://relay.example.com", "relayUrls[0]"},
		{"not-a-url", "relayUrls[0]"},
		{"https://relay.example.com?q=1", "relayUrls[0]"},
		{"https://user@relay.example.com", "relayUrls[0]"},
		{"https://ok.example.com,http://bad.example.com", "relayUrls[1]"},
	} {
		opts := base
		opts.RelayUrls = tc.raw
		err := validateOptions(opts)
		require.ErrorIs(t, err, ErrBadOptions, "RelayUrls=%q", tc.raw)
		assert.Equal(t, CodeBadOptions, Code(err), "RelayUrls=%q", tc.raw)
		assert.Contains(t, err.Error(), tc.wantIdx, "RelayUrls=%q", tc.raw)
	}

	on := true
	opts := base
	opts.GlobalP2PEnabled = &on
	err := validateOptions(opts)
	require.ErrorIs(t, err, ErrBadOptions)
	assert.Equal(t, CodeBadOptions, Code(err))
}
