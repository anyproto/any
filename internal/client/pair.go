package client

import (
	"context"
	"net/http"
	"net/url"

	"github.com/anyproto/any/internal/api"
)

// AuthPairStart starts a joiner pairing session. POST /v1/auth/pair.
func (c *Client) AuthPairStart(ctx context.Context, req api.AuthPairStartRequest) (*api.PairStartResponse, error) {
	var out api.PairStartResponse
	if err := c.do(ctx, http.MethodPost, "/v1/auth/pair", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AuthPairGet fetches the current state of a joiner pairing session.
// GET /v1/auth/pair/:id.
func (c *Client) AuthPairGet(ctx context.Context, id string) (*api.AuthPairSnapshot, error) {
	var out api.AuthPairSnapshot
	if err := c.do(ctx, http.MethodGet, "/v1/auth/pair/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StreamAuthPairSubscribe subscribes to joiner pairing SSE updates.
// GET /v1/auth/pair/:id/subscribe.
func (c *Client) StreamAuthPairSubscribe(ctx context.Context, id string, fn func(SSEFrame) error) error {
	return c.streamSSE(ctx, http.MethodGet, "/v1/auth/pair/"+url.PathEscape(id)+"/subscribe", nil, fn)
}

// AuthPairSubmitCode submits the 6-digit verification code on the joiner.
// POST /v1/auth/pair/:id/code.
func (c *Client) AuthPairSubmitCode(ctx context.Context, id, code string) error {
	return c.do(ctx, http.MethodPost, "/v1/auth/pair/"+url.PathEscape(id)+"/code", api.PairCodeRequest{Code: code}, nil)
}

// AuthPairConfirm confirms the holder's offered account.
// POST /v1/auth/pair/:id/confirm.
func (c *Client) AuthPairConfirm(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/v1/auth/pair/"+url.PathEscape(id)+"/confirm", nil, nil)
}

// AuthPairClaim claims the 32-byte accountKey seed once on a managed server.
// POST /v1/auth/pair/:id/claim.
func (c *Client) AuthPairClaim(ctx context.Context, id string) (*api.AuthPairClaimResponse, error) {
	var out api.AuthPairClaimResponse
	if err := c.do(ctx, http.MethodPost, "/v1/auth/pair/"+url.PathEscape(id)+"/claim", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AuthPairCancel cancels a joiner pairing session. DELETE /v1/auth/pair/:id.
func (c *Client) AuthPairCancel(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/auth/pair/"+url.PathEscape(id), nil, nil)
}

// DevicePairStart starts a holder pairing session. POST /v1/devices/pair.
func (c *Client) DevicePairStart(ctx context.Context, req api.DevicePairStartRequest) (*api.PairStartResponse, error) {
	var out api.PairStartResponse
	if err := c.do(ctx, http.MethodPost, "/v1/devices/pair", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DevicePairGet fetches the current state of a holder pairing session.
// GET /v1/devices/pair/:id.
func (c *Client) DevicePairGet(ctx context.Context, id string) (*api.DevicePairSnapshot, error) {
	var out api.DevicePairSnapshot
	if err := c.do(ctx, http.MethodGet, "/v1/devices/pair/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StreamDevicePairSubscribe subscribes to holder pairing SSE updates.
// GET /v1/devices/pair/:id/subscribe.
func (c *Client) StreamDevicePairSubscribe(ctx context.Context, id string, fn func(SSEFrame) error) error {
	return c.streamSSE(ctx, http.MethodGet, "/v1/devices/pair/"+url.PathEscape(id)+"/subscribe", nil, fn)
}

// DevicePairConfirm approves the connected joiner and returns the 6-digit code.
// POST /v1/devices/pair/:id/confirm.
func (c *Client) DevicePairConfirm(ctx context.Context, id string) (*api.DevicePairConfirmResponse, error) {
	var out api.DevicePairConfirmResponse
	if err := c.do(ctx, http.MethodPost, "/v1/devices/pair/"+url.PathEscape(id)+"/confirm", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DevicePairCancel cancels a holder pairing session. DELETE /v1/devices/pair/:id.
func (c *Client) DevicePairCancel(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/devices/pair/"+url.PathEscape(id), nil, nil)
}
