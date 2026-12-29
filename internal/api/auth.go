package api

// ControlTokenHeader carries the managed-mode control token. A managed
// server accepts the operations of its owner only with the token its
// spawning host holds (docs/32-local-auth.md § Owner's operations).
const ControlTokenHeader = "X-Any-Control-Token"

// AuthAccount is one locally-available account in AuthStatusResponse.
type AuthAccount struct {
	// Id is the StrKey account address ("A…"). Empty for a default
	// root wallet whose id can't be derived without a passkey.
	Id string `json:"id,omitempty"`
	// Default marks the legacy flat-layout wallet at the data-dir root.
	Default bool `json:"default,omitempty"`
}

// AuthCapabilities are the lifecycle operations this server accepts.
// Clients branch on these bits, never on the mode string, so a future
// mode does not break them.
type AuthCapabilities struct {
	// Deauthorize: DELETE /v1/auth tears the account down in place.
	Deauthorize bool `json:"deauthorize"`
	// SwitchAccount: POST /v1/auth with replace:true switches accounts
	// in place.
	SwitchAccount bool `json:"switchAccount"`
	// Shutdown: POST /v1/shutdown stops the server.
	Shutdown bool `json:"shutdown"`
	// Pair: POST /v1/auth/pair and POST /v1/devices/pair may run
	// (relay URLs configured and pairing enabled). Can be true in
	// either mode.
	Pair bool `json:"pair"`
}

// LoginState describes a login that waits for the account's first
// sync. Logging in to an existing account (a phrase on a device that
// holds nothing of it) keeps the server closed until the account's
// space registry has synced once from a sync node or a direct peer:
// until then Authorized is false and every guarded route answers 503
// auth.login_pending, DELETE /v1/account/deletion and
// POST /v1/account/access-code excepted. The wait survives a restart.
// Without a grant, a phrase login whose tech space already exists on a
// sync node syncs it and opens on its own; when the tech space is
// absent on sync nodes, the login waits in Sync "plan_required" until a
// direct P2P peer syncs it, an access code is redeemed (opening with
// whatever spaces the network/account holds), or DELETE /v1/auth/login
// cancels. Follow it with GET /v1/auth?wait=<revision>.
type LoginState struct {
	// AccountId is the account being logged in.
	AccountId string `json:"accountId"`
	// Sync is the sync state of the account's space registry, as last
	// sampled: offline means no sync node and no direct peer is
	// connected, so the wait cannot end yet.
	Sync string `json:"sync" enums:"unknown,offline,plan_required,syncing,synced,error"`
	// NetworkPeers, LocalPeers and GlobalPeers count the live
	// connections the registry can sync over: sync nodes, local-network
	// devices of the account, and its devices reached over the internet.
	NetworkPeers int `json:"networkPeers"`
	LocalPeers   int `json:"localPeers"`
	GlobalPeers  int `json:"globalPeers"`
	// Deletion is the account's deletion state on the network; omitted
	// while the network has never answered on this device. A sync
	// node may refuse an account whose deletion is pending, so a
	// waiting login serves DELETE /v1/account/deletion.
	Deletion *AccountDeletion `json:"deletion,omitempty"`
}

// AuthStatusResponse is the GET /v1/auth reply.
type AuthStatusResponse struct {
	// Revision is opaque. It moves when Authorized, AccountId or Login
	// changes and with the server's own changes to Accounts;
	// GET /v1/auth?wait=<revision> answers once it has moved.
	Revision string `json:"revision"`
	// Authorized is true once an account is open for requests. A login
	// that still waits for its first sync reads false, with Login set.
	Authorized bool   `json:"authorized"`
	AccountId  string `json:"accountId,omitempty"`
	// Login is set while a login waits for the account's first sync.
	Login *LoginState `json:"login,omitempty"`
	// Mode is the server's ownership mode, fixed at launch.
	Mode string `json:"mode" enums:"standalone,managed"`
	// Capabilities lists which lifecycle operations this server
	// accepts. Deauthorize, SwitchAccount and Shutdown are managed-only;
	// Pair reflects whether relay-only pairing is enabled.
	Capabilities AuthCapabilities `json:"capabilities"`
	// Accounts are the wallets on disk (standalone only — a managed
	// server holds no keys and reports an empty list; the client owns
	// the account list there).
	Accounts []AuthAccount `json:"accounts"`
}

// AuthRequest is the POST /v1/auth body. Mnemonic, AccountKey and
// AccountId are pairwise mutually exclusive; with none set a fresh
// account is generated.
type AuthRequest struct {
	// Mnemonic restores (or first-creates) the account derived from
	// this BIP-39 phrase.
	Mnemonic string `json:"mnemonic,omitempty"`
	// AccountKey is a base64-encoded 32-byte Ed25519 account seed
	// (paired device or host-derived key, without a recovery phrase).
	AccountKey string `json:"accountKey,omitempty"`
	// AccountId selects an account that already has a local wallet
	// (standalone only).
	AccountId string `json:"accountId,omitempty"`
	// Index is the account derivation index for Mnemonic. Omitted
	// means 1, the `any` default; pass 0 explicitly to restore an
	// anytype-derived (or pre-index-1 any) account.
	Index *uint32 `json:"index,omitempty"`
	// Replace switches a managed server from its current account to
	// the one this request names, tearing the current engine down
	// first. Without it a different account is refused. Never implied.
	Replace bool `json:"replace,omitempty"`
}

// AuthDeriveRequest is the POST /v1/auth/derive body.
type AuthDeriveRequest struct {
	// Mnemonic is the BIP-39 recovery phrase to derive from.
	Mnemonic string `json:"mnemonic" validate:"required"`
	// Index is the SLIP-10 account index. Omitted means 1 (the `any`
	// default); pass 0 for anytype-derived accounts.
	Index *uint32 `json:"index,omitempty"`
}

// AuthDeriveResponse is the POST /v1/auth/derive reply.
type AuthDeriveResponse struct {
	AccountId string `json:"accountId"`
	// AccountKey is the base64-encoded 32-byte Ed25519 account seed.
	AccountKey string `json:"accountKey"`
}

// AuthResponse is the POST /v1/auth reply.
type AuthResponse struct {
	AccountId string `json:"accountId"`
	// Created is true when this account had no local state before this
	// call (fresh generation or first restore on this device).
	Created bool `json:"created"`
	// Mnemonic is returned exactly once: when the server generated a
	// fresh account (no mnemonic/accountId in the request). The caller
	// must surface it to the user for backup.
	Mnemonic string `json:"mnemonic,omitempty"`
	// AlreadyAuthorized reports that the request named the account the
	// server already runs: nothing was booted. With a mnemonic this
	// confirms the phrase derives to the running account; with an
	// accountId it confirms only that the id matches.
	AlreadyAuthorized bool `json:"alreadyAuthorized,omitempty"`
	// Login is set when the account is not open yet: the call logged in
	// to an existing account, and the server waits for its first sync
	// (see LoginState). Absent means the account is open for requests.
	Login *LoginState `json:"login,omitempty"`
}
