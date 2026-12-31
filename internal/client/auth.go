package client

import (
	"context"
	"net/http"

	"github.com/anyproto/any/internal/api"
)

// AuthStatus reports the server's authorization state and the locally
// available accounts. GET /v1/auth.
func (c *Client) AuthStatus(ctx context.Context) (*api.AuthStatusResponse, error) {
	var out api.AuthStatusResponse
	if err := c.do(ctx, http.MethodGet, "/v1/auth", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Authorize creates, restores or selects an account on a server that
// started unauthorized — or, with Replace on a managed server,
// switches it to another account in place. POST /v1/auth.
func (c *Client) Authorize(ctx context.Context, req api.AuthRequest) (*api.AuthResponse, error) {
	var out api.AuthResponse
	if err := c.do(ctx, http.MethodPost, "/v1/auth", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AuthDerive derives the accountId and 32-byte base64 accountKey seed
// for a BIP-39 mnemonic + optional index. POST /v1/auth/derive.
func (c *Client) AuthDerive(ctx context.Context, req api.AuthDeriveRequest) (*api.AuthDeriveResponse, error) {
	var out api.AuthDeriveResponse
	if err := c.do(ctx, http.MethodPost, "/v1/auth/derive", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Deauthorize tears the account down in place on a managed server,
// which stays up unauthorized. DELETE /v1/auth.
func (c *Client) Deauthorize(ctx context.Context) error {
	return c.do(ctx, http.MethodDelete, "/v1/auth", nil, nil)
}

// TokenCreate creates a full-access token for an app. POST /v1/tokens.
func (c *Client) TokenCreate(ctx context.Context, req api.TokenRequest) (*api.TokenResponse, error) {
	var out api.TokenResponse
	if err := c.do(ctx, http.MethodPost, "/v1/tokens", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DiscardLogin ends a login that waits for its first sync and removes
// what it made on the device. DELETE /v1/auth/login.
func (c *Client) DiscardLogin(ctx context.Context) error {
	return c.do(ctx, http.MethodDelete, "/v1/auth/login", nil, nil)
}
