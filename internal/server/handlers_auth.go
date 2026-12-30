package server

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"

	"github.com/labstack/echo/v4"

	"github.com/anyproto/any-sync/app/logger"
	"go.uber.org/zap"

	"github.com/anyproto/any-sync-sdk/auth"
	"github.com/anyproto/any-sync-sdk/space"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
)

var (
	authLog            = logger.NewNamed("auth")
	errAccountNotFound = errors.New("account wallet not found")
)

type authRequestWire struct {
	Mnemonic   *string `json:"mnemonic"`
	AccountKey *string `json:"accountKey"`
	AccountId  *string `json:"accountId"`
	Index      *uint32 `json:"index"`
	Replace    bool    `json:"replace"`
}

type parsedAuthRequest struct {
	mnemonic   string
	accountKey string
	accountId  string
	target     string
	derivedKey []byte
	seedBytes  []byte
	index      uint32
	replace    bool
}

type authBootPlan struct {
	identity  *Identity
	open      credential
	generated string
	created   bool
}

func (p *parsedAuthRequest) clear() {
	clear(p.derivedKey)
	clear(p.seedBytes)
}

func registerAuthRoutes(g *echo.Group, d *deps) {
	g.GET("/auth", d.authStatus)
	g.POST("/auth", d.authorize)
	g.POST("/auth/derive", d.authDerive)
	g.DELETE("/auth", d.deauthorize)
	g.DELETE("/auth/login", d.loginDiscard)
	registerAuthPairRoutes(g, d)
}

// authStatus handles GET /v1/auth, and with ?wait its long-poll.
//
//	@Summary		Authorization state, ownership mode, capabilities and locally available accounts
//	@Description	With `wait`, answers once the reply's revision differs from it, or after 25 s with the same state.
//	@Tags			auth
//	@Produce		json
//	@Param			wait	query		string	false	"a revision from an earlier reply"
//	@Success		200		{object}	api.AuthStatusResponse
//	@Router			/auth [get]
func (d *deps) authStatus(c echo.Context) error {
	if c.QueryParams().Has("wait") {
		ctx := c.Request().Context()
		d.authWatch.wait(ctx, c.QueryParam("wait"))
		if ctx.Err() != nil {
			// The client is gone: skip the account listing nobody reads.
			return nil
		}
	}
	revision, _, _ := d.authWatch.current()
	// One gated read decides authorized and accountId, so a teardown
	// racing this call never yields authorized:true with an empty account.
	account, login := d.authState()
	resp := api.AuthStatusResponse{
		Revision:     revision,
		Authorized:   account != "",
		AccountId:    account,
		Login:        login,
		Mode:         d.cfg.Mode,
		Capabilities: d.capabilities(),
		Accounts:     []api.AuthAccount{},
	}
	if d.cfg.Managed() {
		// A managed server holds no keys, so it cannot enumerate
		// accounts — the client owns the list. Wallets a standalone
		// server left under the same root are deliberately not shown:
		// managed never boots from one.
		return c.JSON(http.StatusOK, resp)
	}

	ids, err := config.ListAccounts(d.root)
	if err != nil {
		return writeError(c, http.StatusInternalServerError, "internal", "list accounts", nil)
	}
	if config.HasRootWallet(d.root) {
		resp.Accounts = append(resp.Accounts, api.AuthAccount{Id: d.rootWalletID(c.Request().Context()), Default: true})
	}
	for _, id := range ids {
		resp.Accounts = append(resp.Accounts, api.AuthAccount{Id: id})
	}
	return c.JSON(http.StatusOK, resp)
}

// rootWalletID best-effort derives the default (root) wallet's account
// id: free when it is the booted account, otherwise by opening the
// wallet — which fails silently (empty id) for an encrypted wallet
// without a passkey.
func (d *deps) rootWalletID(ctx context.Context) string {
	// Gate-scoped read (accountID), never authMu: this runs on the
	// exempt /v1/auth path while a teardown may hold that lock.
	if account := d.accountID(); account != "" && d.cfg.Auth.WalletPath == "" {
		// The engine booted from the root exactly when no per-account
		// dir matches its account id.
		if _, err := os.Stat(config.WalletPath(d.cfg, config.AccountDir(d.root, account))); err != nil {
			return account
		}
	}
	passkey, err := config.ResolvePasskey(d.cfg, false)
	if err != nil {
		return ""
	}
	provider, _, err := OpenWallet(config.WalletPath(config.Config{}, d.root), passkey, "", 0)
	if err != nil {
		return ""
	}
	id, err := AccountID(ctx, provider)
	if err != nil {
		return ""
	}
	return id
}

// authDerive handles POST /v1/auth/derive — derive the account id and
// 32-byte Ed25519 account seed for a BIP-39 mnemonic + optional index
// without touching disk or booting an engine.
//
//	@Summary	Derive accountId and 32-byte accountKey seed from a mnemonic
//	@Tags		auth
//	@Produce	json
//	@Param		X-Any-Control-Token	header		string					false	"managed servers: the control token"
//	@Param		body				body		api.AuthDeriveRequest	true	"Mnemonic phrase and optional derivation index"
//	@Success	200					{object}	api.AuthDeriveResponse
//	@Failure	400					{object}	api.ErrorEnvelope
//	@Failure	401					{object}	api.ErrorEnvelope
//	@Failure	403					{object}	api.ErrorEnvelope
//	@Router		/auth/derive [post]
func (d *deps) authDerive(c echo.Context) error {
	req, ok := bindBodyStrict[api.AuthDeriveRequest](c, "")
	if !ok {
		return nil
	}
	if req.Mnemonic == "" {
		return writeError(c, http.StatusBadRequest, "request.missing_field", "mnemonic required", nil)
	}
	idx := auth.DefaultAccountIndex
	if req.Index != nil {
		idx = *req.Index
	}
	accountId, rawKey, err := auth.DeriveAccount(req.Mnemonic, idx)
	if err != nil {
		if errors.Is(err, auth.ErrInvalidMnemonic) {
			return writeError(c, http.StatusBadRequest, "auth.bad_mnemonic", "invalid mnemonic", nil)
		}
		return writeError(c, http.StatusBadRequest, "request.invalid_field",
			"invalid derivation index", map[string]any{"field": "index"})
	}
	defer clear(rawKey)
	return c.JSON(http.StatusOK, api.AuthDeriveResponse{
		AccountId:  accountId,
		AccountKey: base64.StdEncoding.EncodeToString(rawKey[:ed25519.SeedSize]),
	})
}

// authorize handles POST /v1/auth — create, restore or select an
// account and boot the engine for it; on a managed server, also switch
// to another account in place.
//
//	@Summary	Authorize: generate, restore (mnemonic or accountKey) or select an account; replace switches (managed)
//	@Tags		auth
//	@Accept		json
//	@Produce	json
//	@Param		X-Any-Control-Token	header		string			false	"managed servers: the control token"
//	@Param		body				body		api.AuthRequest	false	"Auth mode: empty body generates, mnemonic or accountKey restores, accountId selects; replace switches on a managed server"
//	@Success	200	{object}	api.AuthResponse
//	@Failure	400	{object}	api.ErrorEnvelope
//	@Failure	401	{object}	api.ErrorEnvelope
//	@Failure	403	{object}	api.ErrorEnvelope
//	@Failure	404	{object}	api.ErrorEnvelope
//	@Failure	409	{object}	api.ErrorEnvelope
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Failure	503	{object}	api.ErrorEnvelope
//	@Failure	507	{object}	api.ErrorEnvelope
//	@Router		/auth [post]
func (d *deps) authorize(c echo.Context) error {
	parsed, ok, respErr := d.parseAuthRequest(c)
	if !ok {
		return respErr
	}
	defer parsed.clear()

	ctx := c.Request().Context()
	if current, peerId := d.accountAndPeerID(); current != "" {
		if parsed.target == current {
			handled, upErr := d.syncRunningAccount(ctx, current, parsed)
			if upErr != nil {
				return d.authBootError(c, upErr)
			}
			if handled {
				d.notifyPairingBooted(current, peerId)
				return c.JSON(http.StatusOK, api.AuthResponse{AccountId: current, AlreadyAuthorized: true, Login: d.loginState()})
			}
		} else if !(d.cfg.Managed() && parsed.replace && parsed.target != "") {
			return d.refuseOtherAccount(c, parsed.target, parsed.replace)
		}
	}

	plan, ok, respErr := d.prepareAuthBoot(c, &parsed)
	if !ok {
		return respErr
	}
	if plan.identity != nil && plan.identity.DeviceName == "" {
		if name := d.claimedPairingDeviceName(plan.identity.Account); name != "" {
			plan.identity.DeviceName = name
		}
	}

	var (
		eng *engine
		err error
	)
	if parsed.replace && d.cfg.Managed() {
		eng, err = d.switchAccount(plan.identity, plan.open)
	} else {
		eng, err = d.bootAccount(plan.identity, plan.open)
	}
	switch {
	case errors.Is(err, errAlreadyAuthorized):
		if eng != nil {
			handled, upErr := d.syncRunningAccount(ctx, eng.account, parsed)
			if upErr != nil {
				return d.authBootError(c, upErr)
			}
			if !handled {
				return d.authBootError(c, errServerShuttingDown)
			}
			if eng.sdk != nil {
				d.notifyPairingBooted(eng.account, eng.sdk.PeerId())
			}
		}
		return c.JSON(http.StatusOK, api.AuthResponse{AccountId: eng.account, AlreadyAuthorized: true, Login: d.loginState()})
	case errors.Is(err, errAccountMismatch):
		return d.refuseOtherAccount(c, parsed.target, parsed.replace)
	case err != nil:
		return d.authBootError(c, err)
	}
	if eng != nil && eng.sdk != nil {
		d.notifyPairingBooted(eng.account, eng.sdk.PeerId())
	}
	return c.JSON(http.StatusOK, api.AuthResponse{
		AccountId: eng.account,
		Created:   plan.created,
		Mnemonic:  plan.generated,
		Login:     d.loginState(),
	})
}

func (d *deps) parseAuthRequest(c echo.Context) (parsed parsedAuthRequest, ok bool, respErr error) {
	wire, bound := bindBodyStrict[authRequestWire](c, "modes: {} generates a new account, {\"mnemonic\": …[, \"index\": N]} restores, {\"accountKey\": …} logs in with a 32-byte seed, {\"accountId\": …} selects a local wallet; \"replace\": true switches a managed server to the named account")
	if !bound {
		return parsedAuthRequest{}, false, nil
	}
	if wire.Mnemonic != nil {
		parsed.mnemonic = *wire.Mnemonic
	}
	if wire.AccountKey != nil {
		parsed.accountKey = *wire.AccountKey
	}
	if wire.AccountId != nil {
		parsed.accountId = *wire.AccountId
	}
	parsed.replace = wire.Replace

	modesSet := 0
	if parsed.mnemonic != "" {
		modesSet++
	}
	if parsed.accountKey != "" {
		modesSet++
	}
	if parsed.accountId != "" {
		modesSet++
	}
	if modesSet > 1 {
		return parsedAuthRequest{}, false, writeError(c, http.StatusBadRequest, "request.invalid_field",
			"mnemonic, accountKey and accountId are mutually exclusive", nil)
	}
	if modesSet == 0 {
		for _, field := range []struct {
			name string
			ptr  *string
		}{
			{"mnemonic", wire.Mnemonic},
			{"accountKey", wire.AccountKey},
			{"accountId", wire.AccountId},
		} {
			if field.ptr != nil && *field.ptr == "" {
				return parsedAuthRequest{}, false, writeError(c, http.StatusBadRequest, "request.invalid_field",
					field.name+" must not be empty", map[string]any{"field": field.name})
			}
		}
	}
	if wire.Index != nil && parsed.mnemonic == "" {
		return parsedAuthRequest{}, false, writeError(c, http.StatusBadRequest, "request.invalid_field",
			"index applies only to mnemonic", nil)
	}
	if parsed.replace && modesSet == 0 {
		return parsedAuthRequest{}, false, writeError(c, http.StatusBadRequest, "request.invalid_field",
			"replace needs a credential — a fresh account is never a replacement", nil)
	}
	if d.cfg.Managed() && parsed.accountId != "" {
		return parsedAuthRequest{}, false, writeError(c, http.StatusBadRequest, "request.invalid_field",
			"managed server keeps no local wallets — supply mnemonic or accountKey", nil)
	}

	parsed.index = auth.DefaultAccountIndex
	if wire.Index != nil {
		parsed.index = *wire.Index
	}
	parsed.target = parsed.accountId

	switch {
	case parsed.mnemonic != "":
		id, key, err := auth.DeriveAccount(parsed.mnemonic, parsed.index)
		if err != nil {
			if errors.Is(err, auth.ErrInvalidMnemonic) {
				return parsedAuthRequest{}, false, writeError(c, http.StatusBadRequest, "auth.bad_mnemonic", "invalid mnemonic", nil)
			}
			return parsedAuthRequest{}, false, writeError(c, http.StatusBadRequest, "request.invalid_field",
				"invalid derivation index", map[string]any{"field": "index"})
		}
		parsed.target, parsed.derivedKey = id, key
	case parsed.accountKey != "":
		rawSeed, err := base64.StdEncoding.DecodeString(parsed.accountKey)
		if err != nil || len(rawSeed) != ed25519.SeedSize || isAllZero(rawSeed) {
			clear(rawSeed)
			return parsedAuthRequest{}, false, writeError(c, http.StatusBadRequest, "auth.bad_account_key",
				"accountKey must be base64 of a 32-byte Ed25519 account seed", nil)
		}
		id, key, err := auth.AccountFromSeed(rawSeed)
		if err != nil {
			clear(rawSeed)
			return parsedAuthRequest{}, false, writeError(c, http.StatusBadRequest, "auth.bad_account_key", "invalid account key", nil)
		}
		parsed.target, parsed.derivedKey, parsed.seedBytes = id, key, rawSeed
	}
	return parsed, true, nil
}

func (d *deps) prepareAuthBoot(c echo.Context, parsed *parsedAuthRequest) (plan authBootPlan, ok bool, respErr error) {
	ctx := c.Request().Context()
	switch {
	case parsed.mnemonic != "":
		id, open, created := d.credentialFor(ctx, parsed.target, parsed.mnemonic, parsed.derivedKey, parsed.index)
		return authBootPlan{identity: id, open: loginCredential(id.Dir, id.keyPath(), open), created: created}, true, nil

	case parsed.accountKey != "":
		seedClone := slices.Clone(parsed.seedBytes)
		id, open, created := d.credentialForSeed(ctx, parsed.target, seedClone, parsed.derivedKey)
		return authBootPlan{identity: id, open: loginCredential(id.Dir, id.keyPath(), open), created: created}, true, nil

	case parsed.accountId != "":
		id := d.identityForAccountID(ctx, parsed.accountId)
		if !d.hasTornWallet(id.WalletPath) {
			if _, err := os.Stat(id.WalletPath); err != nil {
				return authBootPlan{}, false, writeError(c, http.StatusNotFound, "auth.account_not_found",
					"no local wallet for account "+parsed.accountId, nil)
			}
		}
		return authBootPlan{identity: id, open: d.fileCredentialWithRecovery(id.WalletPath, walletSeed{})}, true, nil

	default:
		m, err := auth.GenerateMnemonic()
		if err != nil {
			authLog.Error("generate mnemonic", zap.Error(err))
			return authBootPlan{}, false, writeError(c, http.StatusInternalServerError, "internal", "generate mnemonic", nil)
		}
		id, key, err := auth.DeriveAccount(m, auth.DefaultAccountIndex)
		if err != nil {
			authLog.Error("derive account id", zap.Error(err))
			return authBootPlan{}, false, writeError(c, http.StatusInternalServerError, "internal", "derive account id", nil)
		}
		clear(parsed.derivedKey)
		parsed.derivedKey = key
		identity, open, created := d.credentialFor(ctx, id, m, key, auth.DefaultAccountIndex)
		return authBootPlan{identity: identity, open: open, created: created, generated: m}, true, nil
	}
}

func (d *deps) syncRunningAccount(ctx context.Context, accountId string, parsed parsedAuthRequest) (handled bool, err error) {
	if d.cfg.Managed() {
		return true, nil
	}
	return d.syncRunningStandaloneWallet(ctx, accountId, parsed)
}

// syncRunningStandaloneWallet verifies the on-disk wallet for a running
// standalone account and upgrades a seed-only wallet in place when mnemonic
// is provided. Returns handled=false if the engine stopped concurrently.
func (d *deps) syncRunningStandaloneWallet(ctx context.Context, accountId string, parsed parsedAuthRequest) (handled bool, err error) {
	d.authMu.Lock()
	defer d.authMu.Unlock()
	if d.shuttingDown {
		return false, errServerShuttingDown
	}
	eng := d.eng
	if eng == nil || eng.done.Load() || eng.account != accountId {
		return false, nil
	}
	walletPath := eng.walletPath
	if walletPath == "" {
		walletPath = d.identityForAccountID(ctx, accountId).WalletPath
	}
	if !d.hasTornWallet(walletPath) {
		if _, statErr := os.Stat(walletPath); statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) && parsed.accountId != "" {
				return true, errAccountNotFound
			}
			return true, fmt.Errorf("wallet unavailable: %w", statErr)
		}
	}

	passkey, err := config.ResolvePasskey(d.cfg, false)
	if err != nil {
		return true, err
	}
	var seed walletSeed
	switch {
	case parsed.mnemonic != "":
		seed = walletSeed{mnemonic: parsed.mnemonic, index: parsed.index}
	case len(parsed.seedBytes) > 0:
		seed = walletSeed{accountSeed: slices.Clone(parsed.seedBytes)}
		defer clear(seed.accountSeed)
	}
	prov, _, err := d.openStandaloneWalletWithRecovery(walletPath, passkey, seed)
	if err != nil {
		return true, err
	}
	if parsed.accountId != "" {
		gotID, err := AccountID(ctx, prov)
		if err != nil {
			return true, err
		}
		if gotID != accountId {
			return true, auth.ErrAccountSeedMismatch
		}
	}
	return true, nil
}

// refuseOtherAccount answers a request naming an account other than
// the running one (target "" = a fresh account was asked for). Refusals
// never echo the derived target account id.
func (d *deps) refuseOtherAccount(c echo.Context, target string, replace bool) error {
	switch {
	case target == "":
		return writeError(c, http.StatusConflict, "auth.already_authorized",
			"server already runs an account — a new one cannot be generated in place", nil)
	case !d.cfg.Managed():
		return writeError(c, http.StatusForbidden, "auth.not_managed",
			"server already runs another account; switching needs a managed server (restart with --account to change it)", nil)
	case !replace:
		return writeError(c, http.StatusConflict, "auth.account_mismatch",
			"server already runs another account; pass replace:true to switch", nil)
	}
	return writeError(c, http.StatusConflict, "auth.account_mismatch",
		"server switched to another account meanwhile; re-read GET /v1/auth and retry", nil)
}

// deauthorize handles DELETE /v1/auth — tear the account down in place
// and stay up unauthorized (managed only; a standalone server signs
// out by stopping). Idempotent: nothing to tear down is 204 too.
//
//	@Summary	Deauthorize: tear the account down in place (managed servers)
//	@Tags		auth
//	@Param		X-Any-Control-Token	header	string	false	"managed servers: the control token"
//	@Success	204
//	@Failure	403	{object}	api.ErrorEnvelope
//	@Router		/auth [delete]
func (d *deps) deauthorize(c echo.Context) error {
	if !d.cfg.Managed() {
		return writeError(c, http.StatusForbidden, "auth.not_managed",
			"standalone server: sign out by stopping it", nil)
	}
	d.teardownEngine(authLog, api.SubscribeClosedDeauthorized)
	return c.NoContent(http.StatusNoContent)
}

// loginDiscard handles DELETE /v1/auth/login — end a login that waits
// for its first sync and remove what it made on this device (its
// account dir: keys, data, state), in either mode. The server stays up
// unauthorized. An open account is never discarded: 409
// auth.already_authorized. Idempotent: no engine is 204 too.
//
//	@Summary	Discard a login that waits for its first sync
//	@Tags		auth
//	@Param		X-Any-Control-Token	header	string	false	"managed servers: the control token"
//	@Success	204
//	@Failure	403	{object}	api.ErrorEnvelope
//	@Failure	409	{object}	api.ErrorEnvelope
//	@Failure	500	{object}	api.ErrorEnvelope
//	@Router		/auth/login [delete]
func (d *deps) loginDiscard(c echo.Context) error {
	err := d.discardLogin(authLog)
	switch {
	case err == nil:
		return c.NoContent(http.StatusNoContent)
	case errors.Is(err, errAlreadyAuthorized):
		return writeError(c, http.StatusConflict, "auth.already_authorized",
			"the account is open, or its login state already reads complete — no login waits to be discarded", nil)
	case errors.Is(err, errLoginNotDiscardable):
		return writeError(c, http.StatusConflict, "auth.login_not_discardable",
			"the waiting login's dir may hold an account that was open: it is not an account dir of its own, its login state is unreadable, or the device is in the account's registry (a registry that cannot be read counts as such) — the server removes nothing", nil)
	case errors.Is(err, errAccountHeld):
		return writeError(c, http.StatusConflict, "auth.account_in_use",
			"the login is ended, but its account dir is still held by an unfinished request and was not removed; it still reads as a waiting login", nil)
	}
	authLog.Error("discard login", zap.Error(err))
	return writeError(c, http.StatusInternalServerError, "internal", "the login is ended, but its account dir was not removed in full; what is left still reads as a waiting login", nil)
}

func (d *deps) managedCredentialFor(id string, derivedKey []byte) (identity *Identity, open credential, created bool) {
	dir := config.AccountDir(d.root, id)
	_, err := os.Stat(deviceKeyPath(dir))
	return &Identity{Account: id, Dir: dir}, managedCredential(dir, derivedKey), os.IsNotExist(err)
}

// credentialFor resolves where an account derived from a phrase lives
// and how its keys open: managed serves derivedKey, standalone opens the
// wallet from (mnemonic, index). created = no device key / wallet yet.
func (d *deps) credentialFor(ctx context.Context, id, mnemonic string, derivedKey []byte, index uint32) (identity *Identity, open credential, created bool) {
	if d.cfg.Managed() {
		return d.managedCredentialFor(id, derivedKey)
	}
	identity = d.identityForAccountID(ctx, id)
	_, err := os.Stat(identity.WalletPath)
	return identity, d.fileCredentialWithRecovery(identity.WalletPath, walletSeed{mnemonic: mnemonic, index: index}), os.IsNotExist(err)
}

// credentialForSeed resolves where an account backed by a 32-byte seed
// lives and how its keys open: managed serves derivedKey, standalone
// opens or creates a seed-only wallet from seedBytes.
func (d *deps) credentialForSeed(ctx context.Context, id string, seedBytes, derivedKey []byte) (identity *Identity, open credential, created bool) {
	if d.cfg.Managed() {
		return d.managedCredentialFor(id, derivedKey)
	}
	identity = d.identityForAccountID(ctx, id)
	_, err := os.Stat(identity.WalletPath)
	return identity, d.fileCredentialWithRecovery(identity.WalletPath, walletSeed{accountSeed: seedBytes}), os.IsNotExist(err)
}

// identityForAccountID places an account id in the root: its per-account dir
// when present (or to be created), else the legacy root wallet when that
// wallet belongs to id.
func (d *deps) identityForAccountID(ctx context.Context, id string) *Identity {
	dir := config.AccountDir(d.root, id)
	walletPath := config.WalletPath(config.Config{}, dir)
	if _, err := os.Stat(walletPath); err == nil {
		return &Identity{Account: id, Dir: dir, WalletPath: walletPath}
	}
	if config.HasRootWallet(d.root) && d.rootWalletID(ctx) == id {
		return &Identity{Account: id, Dir: d.root, WalletPath: config.WalletPath(config.Config{}, d.root)}
	}
	return &Identity{Account: id, Dir: dir, WalletPath: walletPath}
}

// authBootError maps engine-boot failures onto the auth error surface.
func (d *deps) authBootError(c echo.Context, err error) error {
	m := classifyBootError(err)
	switch {
	case m.warn:
		authLog.Warn("boot account", zap.Error(err))
	case m.logErr:
		authLog.Error("boot account", zap.Error(err))
	}
	return writeError(c, m.status, m.code, m.message, m.details)
}

type bootErrorMapping struct {
	details map[string]any
	code    string
	message string
	status  int
	warn    bool
	logErr  bool
}

func classifyBootError(err error) bootErrorMapping {
	var (
		locked   *ErrLocked
		mismatch *ErrNetworkMismatch
	)
	switch {
	case errors.As(err, &mismatch):
		return bootErrorMapping{
			status:  http.StatusConflict,
			code:    "auth.network_mismatch",
			message: "this account's data belongs to another any-sync network than the server is configured for — start the server with that network's nodeconf, or keep a separate data dir per network",
			details: map[string]any{"pinned": mismatch.Pinned, "configured": mismatch.Configured},
		}
	case errors.Is(err, errNetworkPinCorrupt):
		return bootErrorMapping{
			status:  http.StatusInternalServerError,
			code:    "auth.network_pin_corrupt",
			message: "this account's network.json is unreadable — remove it from the account dir and start the server with the account's network, which the next boot pins again",
		}
	case errors.Is(err, errDeviceKeyCorrupt):
		return bootErrorMapping{
			status:  http.StatusInternalServerError,
			code:    "auth.device_key_corrupt",
			message: "this account's cached device key is unreadable — remove device.key from its account dir to mint a new device identity (this device then registers as a new peer)",
		}
	case errors.As(err, &locked):
		return bootErrorMapping{
			status:  http.StatusConflict,
			code:    "auth.account_in_use",
			message: "account is already served by another process",
			details: map[string]any{"pid": locked.PID},
		}
	case errors.Is(err, errAccountNotFound):
		return bootErrorMapping{
			status:  http.StatusNotFound,
			code:    "auth.account_not_found",
			message: "no local wallet for account",
		}
	case errors.Is(err, errServerShuttingDown):
		return bootErrorMapping{
			status:  http.StatusServiceUnavailable,
			code:    "server.shutting_down",
			message: "server is shutting down",
		}
	case errors.Is(err, errAccountHeld):
		return bootErrorMapping{
			status:  http.StatusConflict,
			code:    "auth.account_in_use",
			message: "account is still held by an unfinished request of its previous session; retry later",
		}
	case errors.Is(err, auth.ErrInvalidMnemonic):
		return bootErrorMapping{
			status:  http.StatusBadRequest,
			code:    "auth.bad_mnemonic",
			message: "invalid mnemonic",
		}
	case errors.Is(err, auth.ErrInvalidAccountSeed):
		return bootErrorMapping{
			status:  http.StatusBadRequest,
			code:    "auth.bad_account_key",
			message: "invalid account key",
		}
	case errors.Is(err, auth.ErrMnemonicMismatch):
		return bootErrorMapping{
			status:  http.StatusConflict,
			code:    "auth.mnemonic_mismatch",
			message: "existing wallet for this account was created from a different mnemonic/index",
		}
	case errors.Is(err, auth.ErrAccountSeedMismatch):
		return bootErrorMapping{
			status:  http.StatusConflict,
			code:    "auth.account_key_mismatch",
			message: "existing wallet for this account was created from a different account seed",
		}
	case errors.Is(err, auth.ErrPasskeyRequired), errors.Is(err, auth.ErrWrongPasskey):
		return bootErrorMapping{
			status:  http.StatusBadRequest,
			code:    "auth.passkey_required",
			message: "wallet is encrypted — provide the passkey via the configured passkey env",
		}
	case errors.Is(err, space.ErrCRDTVersionNewer):
		return bootErrorMapping{
			status:  http.StatusConflict,
			code:    "sdk.crdt_version_newer",
			message: "the account's data was written by a newer version — upgrade this server before opening it",
			details: crdtVersionDetails(err, nil),
		}
	case StorageFull(err):
		return bootErrorMapping{
			status:  http.StatusInsufficientStorage,
			code:    "storage.no_space",
			message: "the device has no disk space left — free space and retry",
			warn:    true,
		}
	case StoreCorrupt(err):
		return bootErrorMapping{
			status:  http.StatusInternalServerError,
			code:    "sdk.store_corrupt",
			message: "this account's SDK store (sdk.db) is damaged and cannot be opened — it is never repaired in place: remove sdk.db and the files named after it from the account's sdk dir, then boot the account again; the SDK replays the synced trees into a fresh one, and what lived only in sdk.db is lost: the local store, local-scope values and the files bookkeeping (durable files download again, files not yet durable are gone)",
			logErr:  true,
		}
	case errors.Is(err, os.ErrPermission):
		return bootErrorMapping{
			status:  http.StatusInternalServerError,
			code:    "internal",
			message: "permission denied accessing account storage",
			logErr:  true,
		}
	default:
		return bootErrorMapping{
			status:  http.StatusInternalServerError,
			code:    "internal",
			message: "account boot failed",
			logErr:  true,
		}
	}
}

func isAllZero(b []byte) bool {
	var acc byte
	for _, v := range b {
		acc |= v
	}
	return acc == 0
}
