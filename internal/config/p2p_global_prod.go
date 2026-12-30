package config

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// The production global-p2p infrastructure: the iroh relays that
// forward encrypted QUIC between two devices that cannot reach each
// other directly, and the pkarr relays that hold each account's
// device-discovery record.
//
// Packaged as config the way the push node and the invite service are:
// neither is named by the nodeconf, so the binary carries the default
// and keeps it in step with nodeconf-prod.yml.
//
// A relay never sees content — it forwards an end-to-end-encrypted
// stream and helps the two sides hole-punch a direct path — and the
// pkarr record is signed and encrypted under keys derived from the
// account identity, so a relay holds opaque bytes it cannot read,
// write, or attribute to an account.
var (
	ProdRelayUrls = []string{
		"https://relay-fr-1.anytype.io",
		"https://relay-de-1.anytype.io",
	}

	// ProdPkarrRelayUrls are Anytype's pkarr relays (iroh-dns-server,
	// pkarr HTTP API only). They are equal peers with no replication
	// between them: a device PUTs its record to every one and reads the
	// newest packet any of them holds, so one host down or wiped costs
	// nothing while the other answers.
	ProdPkarrRelayUrls = []string{
		"https://pkarr-fr-1.anytype.io",
		"https://pkarr-de-1.anytype.io",
	}
)

// ApplyGlobalP2PDefaults fills in the production relays when the
// network is the embedded production default.
//
// Same pairing as ApplyPushDefaults: a device on staging, local infra
// or a self-hosted network reaches Anytype's relays only by naming
// them, and tests — which always name a nodeconf — never do. Without
// the pairing every test run would hold a relay session.
//
// The two lists fill independently, so every combination on the
// production network is coherent: naming your own relays keeps the
// packaged pkarr relays, naming your own pkarr relays keeps the packaged
// relays. Filling only together would make "pkarr relays, nothing
// else" resolve the layer OFF — the SDK cannot run account discovery
// without the transport — which is the opposite of what writing that
// line asks for, and it would fail silently.
//
// `p2p.global.enabled: false` still wins afterwards, through the
// tristate, as does an explicit `p2p.enabled: false` — but only
// against these packaged values, not against relays an operator wrote
// (see GlobalP2P.isEnabled).
func ApplyGlobalP2PDefaults(cfg *Config) {
	if !UsesEmbeddedNodeconf(cfg.Network) {
		return
	}
	if len(cfg.P2P.Global.RelayUrls) == 0 {
		cfg.P2P.Global.RelayUrls = append([]string(nil), ProdRelayUrls...)
		cfg.P2P.Global.relaysDefaulted = true
	}
	if len(cfg.P2P.Global.PkarrRelayUrls) == 0 {
		cfg.P2P.Global.PkarrRelayUrls = append([]string(nil), ProdPkarrRelayUrls...)
	}
}

// validateGlobalP2P refuses a global block the layer cannot run with,
// at config load rather than from inside the SDK at boot: without a
// relay the published ticket would have to carry this device's IP
// addresses into every space's records, so the SDK errors out and
// takes the whole server with it. Catching it here names the key the
// operator actually wrote.
func validateGlobalP2P(cfg *Config) error {
	g := cfg.P2P.Global
	if cfg.P2P.GlobalEnabled() && len(g.RelayUrls) == 0 {
		return errors.New("p2p.global.enabled is true but p2p.global.relayUrls is empty: " +
			"the layer needs a relay, or the published ticket would carry this device's addresses")
	}
	// URLs are checked whether or not the layer is on: the SDK
	// validates them unconditionally, so a malformed one in a disabled
	// block still aborts the boot — from inside the SDK, naming
	// neither the key nor the file the operator wrote it in.
	for _, raw := range g.RelayUrls {
		if err := validateRelayURL(raw, g.InsecureRelay); err != nil {
			return err
		}
	}
	for _, raw := range g.PkarrRelayUrls {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return fmt.Errorf("p2p.global.pkarrRelayUrls: %q is not a URL", raw)
		}
		switch u.Scheme {
		case "https":
		case "http":
			if !g.InsecurePkarr {
				return fmt.Errorf("p2p.global.pkarrRelayUrls: %q is plaintext; set p2p.global.insecurePkarr to allow it", raw)
			}
		default:
			return fmt.Errorf("p2p.global.pkarrRelayUrls: %q must be http(s)", raw)
		}
	}
	return nil
}

func validateRelayURL(raw string, allowInsecure bool) error {
	safe := redactConfigURL(raw)
	if raw == "" || strings.TrimSpace(raw) != raw || hasASCIIControl(raw) {
		return fmt.Errorf("p2p.global.relayUrls: %q is not a URL", safe)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("p2p.global.relayUrls: %q is not a URL", safe)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
	case "http":
		if !allowInsecure {
			return fmt.Errorf("p2p.global.relayUrls: %q is plaintext; set p2p.global.insecureRelay to allow it", safe)
		}
	default:
		return fmt.Errorf("p2p.global.relayUrls: %q must be http(s)", safe)
	}
	if strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("p2p.global.relayUrls: %q has an invalid port", safe)
	}
	if portStr := u.Port(); portStr != "" {
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("p2p.global.relayUrls: %q has an invalid port", safe)
		}
	}
	return nil
}

func hasASCIIControl(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func redactConfigURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.User != nil {
		return u.Redacted()
	}
	schemeSep := strings.Index(raw, "://")
	if schemeSep < 0 {
		return raw
	}
	rest := raw[schemeSep+3:]
	endAuth := strings.IndexAny(rest, "/?#")
	authPart := rest
	if endAuth >= 0 {
		authPart = rest[:endAuth]
	}
	at := strings.LastIndex(authPart, "@")
	if at < 0 {
		return raw
	}
	userInfo := authPart[:at]
	if colon := strings.IndexByte(userInfo, ':'); colon >= 0 {
		userInfo = userInfo[:colon] + ":xxxxx"
	}
	return raw[:schemeSep+3] + userInfo + rest[at:]
}
