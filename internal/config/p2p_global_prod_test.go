package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An unconfigured binary joins the production network, so it gets the
// production relays with it — and the tristate then resolves the layer
// on, without anyone writing a config file.
func TestGlobalP2PDefaultsAppliedWithEmbeddedNodeconf(t *testing.T) {
	cfg := Defaults()
	ApplyGlobalP2PDefaults(&cfg)
	if got := cfg.P2P.Global.RelayUrls; len(got) != len(ProdRelayUrls) {
		t.Fatalf("relayUrls = %v, want the production relays", got)
	}
	for i, want := range ProdRelayUrls {
		if cfg.P2P.Global.RelayUrls[i] != want {
			t.Errorf("relayUrls[%d] = %q, want %q", i, cfg.P2P.Global.RelayUrls[i], want)
		}
	}
	if got := cfg.P2P.Global.PkarrRelayUrls; !slices.Equal(got, ProdPkarrRelayUrls) {
		t.Errorf("pkarrRelayUrls = %v, want %v", got, ProdPkarrRelayUrls)
	}
	if !cfg.P2P.GlobalEnabled() {
		t.Error("global p2p should be on once the packaged relays are in")
	}
}

// The defaults are copied, so mutating one config's list can never
// reach the package-level vars and every later boot. The expectations
// are captured BEFORE the mutation: comparing against the package var
// afterwards would pass even when it was the thing mutated.
func TestGlobalP2PDefaultsCopyTheSlices(t *testing.T) {
	wantRelay, wantPkarr := ProdRelayUrls[0], ProdPkarrRelayUrls[0]

	cfg := Defaults()
	ApplyGlobalP2PDefaults(&cfg)
	cfg.P2P.Global.RelayUrls[0] = "https://evil.example"
	cfg.P2P.Global.PkarrRelayUrls[0] = "https://evil.example"

	if ProdRelayUrls[0] != wantRelay {
		t.Errorf("package relay default mutated to %q", ProdRelayUrls[0])
	}
	if ProdPkarrRelayUrls[0] != wantPkarr {
		t.Errorf("package pkarr default mutated to %q", ProdPkarrRelayUrls[0])
	}
	other := Defaults()
	ApplyGlobalP2PDefaults(&other)
	if other.P2P.Global.RelayUrls[0] != wantRelay {
		t.Errorf("a later boot got %q", other.P2P.Global.RelayUrls[0])
	}
	if other.P2P.Global.PkarrRelayUrls[0] != wantPkarr {
		t.Errorf("a later boot got pkarr %q", other.P2P.Global.PkarrRelayUrls[0])
	}
}

// The pairing rule: a config that names a network is not on production,
// so it must not reach Anytype's relays. This is what keeps every test
// — they all name a nodeconf — off them, and what leaves a self-hosted
// network to name its own.
func TestGlobalP2PDefaultsSkippedWhenNetworkConfigured(t *testing.T) {
	for name, n := range map[string]Network{
		"path":   {NodeconfPath: "staging.yml"},
		"inline": {Nodeconf: "networkId: local"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := Defaults()
			cfg.Network = n
			ApplyGlobalP2PDefaults(&cfg)
			if len(cfg.P2P.Global.RelayUrls) > 0 || len(cfg.P2P.Global.PkarrRelayUrls) > 0 {
				t.Errorf("relays defaulted in on a configured network: %v / %v",
					cfg.P2P.Global.RelayUrls, cfg.P2P.Global.PkarrRelayUrls)
			}
			if cfg.P2P.GlobalEnabled() {
				t.Error("global p2p must stay off without relays")
			}
		})
	}
}

// Caller-supplied relays are never overwritten, and the list the
// caller did NOT name still gets its production default — so naming
// only pkarr relays cannot leave the transport empty and resolve the
// whole layer off, which is the opposite of what writing that line
// asks for.
func TestGlobalP2PDefaultsFillEachListIndependently(t *testing.T) {
	t.Run("relays only", func(t *testing.T) {
		cfg := Defaults()
		cfg.P2P.Global.RelayUrls = []string{"https://relay.example"}
		ApplyGlobalP2PDefaults(&cfg)
		if len(cfg.P2P.Global.RelayUrls) != 1 || cfg.P2P.Global.RelayUrls[0] != "https://relay.example" {
			t.Errorf("relayUrls overwritten to %v", cfg.P2P.Global.RelayUrls)
		}
		if !slices.Equal(cfg.P2P.Global.PkarrRelayUrls, ProdPkarrRelayUrls) {
			t.Errorf("pkarrRelayUrls = %v, want the packaged default", cfg.P2P.Global.PkarrRelayUrls)
		}
		if !cfg.P2P.GlobalEnabled() {
			t.Error("layer must run on the caller's relays")
		}
	})
	t.Run("pkarr only", func(t *testing.T) {
		cfg := Defaults()
		cfg.P2P.Global.PkarrRelayUrls = []string{"https://dns.example"}
		ApplyGlobalP2PDefaults(&cfg)
		if len(cfg.P2P.Global.PkarrRelayUrls) != 1 || cfg.P2P.Global.PkarrRelayUrls[0] != "https://dns.example" {
			t.Errorf("pkarrRelayUrls overwritten to %v", cfg.P2P.Global.PkarrRelayUrls)
		}
		if len(cfg.P2P.Global.RelayUrls) == 0 {
			t.Fatal("naming a pkarr relay must not leave the transport unconfigured")
		}
		if !cfg.P2P.GlobalEnabled() {
			t.Error("layer must run: a pkarr relay is useless without the transport")
		}
	})
}

// An explicit LAN opt-out suppresses the derived global default: a
// config whose whole content is "turn peer-to-peer off" must not
// acquire an iroh endpoint and a dialable ticket in every space.
func TestGlobalP2PFollowsAnExplicitLanOptOut(t *testing.T) {
	cfg := Defaults()
	off := false
	cfg.P2P.Enabled = &off
	ApplyGlobalP2PDefaults(&cfg)
	if cfg.P2P.GlobalEnabled() {
		t.Error("p2p.enabled:false must not leave the global layer on by derivation")
	}

	// ...but naming it explicitly still wins: the layers are independent.
	on := true
	cfg.P2P.Global.Enabled = &on
	if !cfg.P2P.GlobalEnabled() {
		t.Error("an explicit global enable must survive p2p.enabled:false")
	}
}

// An explicit opt-out still wins over the packaged default: no iroh
// endpoint, no relay session, nothing on the wire.
func TestGlobalP2PRespectsExplicitDisable(t *testing.T) {
	cfg := Defaults()
	off := false
	cfg.P2P.Global.Enabled = &off
	ApplyGlobalP2PDefaults(&cfg)
	if len(cfg.P2P.Global.RelayUrls) == 0 {
		t.Fatal("relays should still be filled; enablement is a separate switch")
	}
	if cfg.P2P.GlobalEnabled() {
		t.Error("p2p.global.enabled:false must beat the packaged default")
	}
}

// And an explicit opt-in is honored on a custom network, where nothing
// is defaulted: the operator naming relays is the whole configuration.
func TestGlobalP2PExplicitEnableOnCustomNetwork(t *testing.T) {
	cfg := Defaults()
	cfg.Network = Network{NodeconfPath: "staging.yml"}
	on := true
	cfg.P2P.Global.Enabled = &on
	cfg.P2P.Global.RelayUrls = []string{"https://relay.example"}
	ApplyGlobalP2PDefaults(&cfg)
	if !cfg.P2P.GlobalEnabled() {
		t.Error("an explicit enable must hold on a custom network")
	}
	if len(cfg.P2P.Global.PkarrRelayUrls) > 0 {
		t.Errorf("pkarr defaulted in on a custom network: %v", cfg.P2P.Global.PkarrRelayUrls)
	}
}

// A global block the layer cannot run with must fail at config load,
// naming the key the operator wrote — not from inside the SDK at boot,
// which aborts the whole server with SDK wording.
func TestValidateGlobalP2P(t *testing.T) {
	custom := Network{NodeconfPath: "staging.yml"}
	on := true

	t.Run("enabled with no relays", func(t *testing.T) {
		cfg := Defaults()
		cfg.Network = custom
		cfg.P2P.Global.Enabled = &on
		if err := validateGlobalP2P(&cfg); err == nil {
			t.Fatal("want an error naming relayUrls")
		}
	})
	t.Run("plaintext relay needs the opt-in", func(t *testing.T) {
		cfg := Defaults()
		cfg.Network = custom
		cfg.P2P.Global.RelayUrls = []string{"http://relay.internal:3340"}
		if err := validateGlobalP2P(&cfg); err == nil {
			t.Fatal("want an error naming insecureRelay")
		}
		cfg.P2P.Global.InsecureRelay = true
		if err := validateGlobalP2P(&cfg); err != nil {
			t.Errorf("insecureRelay must admit it: %v", err)
		}
	})
	t.Run("plaintext pkarr needs its own opt-in", func(t *testing.T) {
		cfg := Defaults()
		cfg.Network = custom
		cfg.P2P.Global.RelayUrls = []string{"https://relay.example"}
		cfg.P2P.Global.PkarrRelayUrls = []string{"http://dns.internal:3341"}
		if err := validateGlobalP2P(&cfg); err == nil {
			t.Fatal("want an error naming insecurePkarr")
		}
		cfg.P2P.Global.InsecurePkarr = true
		if err := validateGlobalP2P(&cfg); err != nil {
			t.Errorf("insecurePkarr must admit it: %v", err)
		}
	})
	t.Run("junk url", func(t *testing.T) {
		cfg := Defaults()
		cfg.Network = custom
		cfg.P2P.Global.RelayUrls = []string{"relay.example:3340"}
		if err := validateGlobalP2P(&cfg); err == nil {
			t.Fatal("a scheme-less relay must be refused, not silently dialed")
		}
	})
	// The SDK validates the URL lists whether or not the layer is on,
	// so a malformed URL in a disabled block still aborts the boot —
	// from inside the SDK, naming neither the key nor the file. It has
	// to be caught here too.
	t.Run("a disabled layer's urls are still checked", func(t *testing.T) {
		cfg := Defaults()
		cfg.Network = custom
		off := false
		cfg.P2P.Global.Enabled = &off
		cfg.P2P.Global.RelayUrls = []string{"nonsense"}
		if err := validateGlobalP2P(&cfg); err == nil {
			t.Error("a malformed url must be refused even with the layer off")
		}
	})
	// ...but a disabled EMPTY block is the ordinary opt-out and must
	// not trip the "enabled without relays" rule.
	t.Run("a disabled empty layer loads", func(t *testing.T) {
		cfg := Defaults()
		cfg.Network = custom
		off := false
		cfg.P2P.Global.Enabled = &off
		if err := validateGlobalP2P(&cfg); err != nil {
			t.Errorf("an off, unconfigured layer must load: %v", err)
		}
	})
	t.Run("the packaged production default validates", func(t *testing.T) {
		cfg := Defaults()
		ApplyGlobalP2PDefaults(&cfg)
		if err := validateGlobalP2P(&cfg); err != nil {
			t.Errorf("the shipped default must load: %v", err)
		}
	})
}

// Relays an operator wrote are a deliberate configuration: turning the
// LAN layer off — common on a noisy datacenter network — must not
// silently discard them. Only the PACKAGED default defers.
func TestGlobalP2PLanOptOutKeepsHandConfiguredRelays(t *testing.T) {
	cfg := Defaults()
	cfg.Network = Network{NodeconfPath: "staging.yml"}
	off := false
	cfg.P2P.Enabled = &off
	cfg.P2P.Global.RelayUrls = []string{"https://relay.internal"}
	ApplyGlobalP2PDefaults(&cfg)
	if !cfg.P2P.GlobalEnabled() {
		t.Error("hand-named relays must survive p2p.enabled:false")
	}

	// The packaged default still defers to it.
	packaged := Defaults()
	packaged.P2P.Enabled = &off
	ApplyGlobalP2PDefaults(&packaged)
	if packaged.P2P.GlobalEnabled() {
		t.Error("a packaged default must not survive p2p.enabled:false")
	}
}

func TestValidateGlobalP2P_RelayURLCompatibilityAndErrors(t *testing.T) {
	// Global P2P accepts userinfo, query, fragment, and IDN relay URLs while
	// PairingRelayURLs filters out forms incompatible with pairing payloads.
	t.Run("global_accepts_extended_urls_and_pairing_filters_them", func(t *testing.T) {
		for _, raw := range []string{
			"https://user:pw@relay.example",
			"https://relay.example?x=1",
			"https://relay.example#frag",
			"https://релей.рф",
		} {
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.yml")
			body := "p2p:\n  global:\n    enabled: true\n    relayUrls: [" + `"` + raw + `"` + "]\n"
			require.NoError(t, os.WriteFile(cfgPath, []byte(body), 0o600))
			cfg, err := Load(Flags{DataDir: dir, ConfigPath: cfgPath})
			require.NoError(t, err, raw)
			assert.Empty(t, cfg.P2P.PairingRelayURLs(), raw)
			assert.False(t, cfg.P2P.PairingEnabled(), raw)
		}

		// Trailing empty port loads and normalizes cleanly for pairing.
		for _, raw := range []string{"https://relay.example:", "https://relay.example:/"} {
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.yml")
			body := "p2p:\n  global:\n    enabled: true\n    relayUrls: [" + `"` + raw + `"` + "]\n"
			require.NoError(t, os.WriteFile(cfgPath, []byte(body), 0o600))
			cfg, err := Load(Flags{DataDir: dir, ConfigPath: cfgPath})
			require.NoError(t, err, raw)
			assert.Equal(t, []string{"https://relay.example"}, cfg.P2P.PairingRelayURLs(), raw)
			assert.True(t, cfg.P2P.PairingEnabled(), raw)
			assert.False(t, cfg.P2P.HasFilteredOnlyPairingRelays(), raw)
			assert.False(t, cfg.P2P.HasSkippedPairingRelays(), raw)
		}

		// Mixed list keeps pairing-compatible URLs in first-seen order without duplicates.
		cfg := Defaults()
		cfg.Network = Network{NodeconfPath: "staging.yml"}
		cfg.P2P.Global.RelayUrls = []string{
			"https://user:pw@proxy.example",
			"HTTPS://Relay-1.Example/",
			"https://relay-1.example:443",
			"https://relay.example?x=1",
			"https://relay-2.example:8443/prefix/",
			"https://relay-2.example:8443/prefix",
		}
		require.NoError(t, validateGlobalP2P(&cfg))
		assert.Equal(t, []string{
			"https://relay-1.example",
			"https://relay-2.example:8443/prefix",
		}, cfg.P2P.PairingRelayURLs())
		assert.True(t, cfg.P2P.PairingEnabled())
		assert.False(t, cfg.P2P.HasFilteredOnlyPairingRelays())
		assert.True(t, cfg.P2P.HasSkippedPairingRelays())

		// Filtered-only list sets HasFilteredOnlyPairingRelays and HasSkippedPairingRelays.
		filteredCfg := Defaults()
		filteredCfg.Network = Network{NodeconfPath: "staging.yml"}
		filteredCfg.P2P.Global.RelayUrls = []string{
			"https://user:pw@proxy.example",
			"https://relay.example?x=1",
		}
		require.NoError(t, validateGlobalP2P(&filteredCfg))
		assert.Empty(t, filteredCfg.P2P.PairingRelayURLs())
		assert.False(t, filteredCfg.P2P.PairingEnabled())
		assert.True(t, filteredCfg.P2P.HasFilteredOnlyPairingRelays())
		assert.True(t, filteredCfg.P2P.HasSkippedPairingRelays())

		// Disabled pairing (both LAN and global opted out) does not report skipped pairing relays.
		disabledCfg := filteredCfg
		disabledCfg.P2P.Enabled = new(false)
		disabledCfg.P2P.Global.Enabled = new(false)
		assert.False(t, disabledCfg.P2P.HasSkippedPairingRelays())
	})

	t.Run("invalid_urls_rejected_without_echoing_secrets", func(t *testing.T) {
		const secret = "S3cr3tPW"
		for _, tc := range []struct {
			raw     string
			wantSub string
		}{
			{raw: "http://relay.example", wantSub: "p2p.global.insecureRelay"},
			{raw: "http://user:" + secret + "@relay.example", wantSub: "p2p.global.insecureRelay"},
			{raw: "http://" + secret + "@relay.example", wantSub: "p2p.global.insecureRelay"},
			{raw: "http://relay.example/?token=" + secret, wantSub: "p2p.global.insecureRelay"},
			{raw: "https://user:" + secret + "@relay.example:99999", wantSub: "invalid port"},
			{raw: "https://user:" + secret + "/x@relay.example", wantSub: "is not a URL"},
			{raw: "https://user:" + secret + "#x@relay.example", wantSub: "is not a URL"},
			{raw: "https://user:" + secret + "?x@relay.example", wantSub: "is not a URL"},
			{raw: "user:" + secret + "@relay.example", wantSub: "is not a URL"},
			{raw: "https://relay.example:0", wantSub: "invalid port"},
			{raw: "https://:443", wantSub: "is not a URL"},
			{raw: "relay.example:443", wantSub: "is not a URL"},
			{raw: "foo", wantSub: "is not a URL"},
			{raw: " https://relay.example", wantSub: "is not a URL"},
			{raw: "wss://user:" + secret + "@relay.example", wantSub: "must be http(s)"},
		} {
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.yml")
			body := "p2p:\n  global:\n    enabled: false\n    relayUrls: [\"https://ok.example\", " + `"` + tc.raw + `"` + "]\n"
			require.NoError(t, os.WriteFile(cfgPath, []byte(body), 0o600))
			_, err := Load(Flags{DataDir: dir, ConfigPath: cfgPath})
			require.Error(t, err, tc.raw)
			assert.Contains(t, err.Error(), "p2p.global.relayUrls[1]", tc.raw)
			assert.Contains(t, err.Error(), tc.wantSub, tc.raw)
			assert.NotContains(t, err.Error(), secret, tc.raw)
		}

		// Pkarr relay errors also name only the index and never echo secrets.
		for _, tc := range []struct {
			raw     string
			wantSub string
		}{
			{raw: "http://user:" + secret + "@pkarr.example", wantSub: "p2p.global.insecurePkarr"},
			{raw: "user:" + secret + "@pkarr.example", wantSub: "is not a URL"},
			{raw: "wss://user:" + secret + "@pkarr.example", wantSub: "must be http(s)"},
		} {
			cfg := Defaults()
			cfg.Network = Network{NodeconfPath: "staging.yml"}
			cfg.P2P.Global.RelayUrls = []string{"https://relay.example"}
			cfg.P2P.Global.PkarrRelayUrls = []string{"https://ok-pkarr.example", tc.raw}
			err := validateGlobalP2P(&cfg)
			require.Error(t, err, tc.raw)
			assert.Contains(t, err.Error(), "p2p.global.pkarrRelayUrls[1]", tc.raw)
			assert.Contains(t, err.Error(), tc.wantSub, tc.raw)
			assert.NotContains(t, err.Error(), secret, tc.raw)
		}
	})
}
