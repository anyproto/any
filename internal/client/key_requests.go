package client

import (
	"context"
	"net/http"
	"net/url"

	"github.com/anyproto/any/internal/api"
)

// KeyRequests lists the requests for a key that wait for an answer.
// GET /v1/key-requests.
func (c *Client) KeyRequests(ctx context.Context) (*api.KeyRequestListResponse, error) {
	var out api.KeyRequestListResponse
	if err := c.do(ctx, http.MethodGet, "/v1/key-requests", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AnswerKeyRequest allows or denies a request. PUT /v1/key-requests/:id.
func (c *Client) AnswerKeyRequest(ctx context.Context, id string, answer api.KeyRequestAnswer) error {
	return c.do(ctx, http.MethodPut, "/v1/key-requests/"+url.PathEscape(id), answer, nil)
}
