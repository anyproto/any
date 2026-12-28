package api

import "time"

// HealthPublic is the part of GET /v1/health every caller gets.
type HealthPublic struct {
	Status  string `json:"status"`
	Version string `json:"version"`
	// TokensRequired says that a call needs a token, but for this one and for
	// a tool that asks for a key and collects it.
	TokensRequired bool `json:"tokensRequired"`
}

// HealthResponse is GET /v1/health. A server that requires tokens answers
// a caller without one with the HealthPublic fields alone.
type HealthResponse struct {
	HealthPublic
	StartedAt time.Time `json:"startedAt"`
	// NetworkId is the any-sync network this server joins: the networkId
	// of the nodeconf it started with. In every full reply, whether or not
	// an account is authorized. The server names no networks; clients map
	// well-known ids to names themselves.
	NetworkId string `json:"networkId"`
	Account   string `json:"account"`
	// Login is set while a login waits for the account's first sync;
	// Account is empty until the wait ends (see LoginState).
	Login *LoginState `json:"login,omitempty"`
	// Bootstrapping is true while the booted SDK's background boot pass
	// (eager space loading + offline catch-up) is still running. The
	// server serves throughout; per-space convergence is /sync-status.
	// False when unauthorized and after the pass completes.
	Bootstrapping bool `json:"bootstrapping"`
	// CRDTVersion is the account's CRDT data-model version state
	// (absent when unauthorized): the version this server's SDK
	// supports, the one recorded on the account's tech space, and
	// `newer` — true when the recorded one is above the supported one,
	// which makes the account read-only until the server is upgraded
	// (every synced write answers 409 sdk.crdt_version_newer).
	CRDTVersion *CRDTVersionState `json:"crdtVersion,omitempty"`
}

// CRDTVersionState mirrors the SDK's account CRDT-version state.
type CRDTVersionState struct {
	Supported int  `json:"supported"`
	Stored    int  `json:"stored"`
	Newer     bool `json:"newer"`
}
