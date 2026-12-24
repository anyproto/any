package client

import (
	"context"
	"net/http"
	"net/url"

	"github.com/anyproto/any/internal/api"
)

// Keys lists the account's keys. GET /v1/keys.
func (c *Client) Keys(ctx context.Context) (*api.KeyListResponse, error) {
	var out api.KeyListResponse
	if err := c.do(ctx, http.MethodGet, "/v1/keys", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateKey creates a key for an outside tool. The reply is the only one
// with its text. POST /v1/keys.
func (c *Client) CreateKey(ctx context.Context, req api.KeyCreateRequest) (*api.KeyCreateResponse, error) {
	var out api.KeyCreateResponse
	if err := c.do(ctx, http.MethodPost, "/v1/keys", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ChangeKey replaces a key's name and access. PUT /v1/keys/:id.
func (c *Client) ChangeKey(ctx context.Context, id string, req api.KeyChangeRequest) (*api.KeyInfo, error) {
	var out api.KeyInfo
	if err := c.do(ctx, http.MethodPut, "/v1/keys/"+url.PathEscape(id), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeKey ends a key. DELETE /v1/keys/:id.
func (c *Client) RevokeKey(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/keys/"+url.PathEscape(id), nil, nil)
}
