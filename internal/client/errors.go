package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/anyproto/any/internal/api"
)

// TransportError wraps any failure to reach the server (connection refused,
// DNS, timeout). Maps to CLI exit code 3.
type TransportError struct {
	Addr string
	Err  error
}

func (e *TransportError) Error() string {
	addr := strings.TrimPrefix(e.Addr, "http://")
	if e.IsConnectionRefused() {
		return fmt.Sprintf("cannot reach server at %s\n  start it with `any run` in another terminal", addr)
	}
	return fmt.Sprintf("cannot reach server at %s: %v", addr, e.Err)
}

func (e *TransportError) Unwrap() error { return e.Err }

// IsConnectionRefused reports whether the transport error is "server not
// running" as opposed to a mid-flight network failure. The CLI prints a
// specific hint in that case.
func (e *TransportError) IsConnectionRefused() bool {
	return connRefused(e.Err)
}

// StreamError is a streamed response body that broke off after a 2xx
// status: the transfer failed on the server's side. Maps to CLI exit
// code 2.
type StreamError struct {
	Err error
}

func (e *StreamError) Error() string { return "response cut mid-stream: " + e.Err.Error() }

func (e *StreamError) Unwrap() error { return e.Err }

// streamBody reports a read error on a streamed body as a StreamError,
// except EOF and the caller's own cancellation.
type streamBody struct {
	io.ReadCloser
	ctx context.Context
}

func (b streamBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF && b.ctx.Err() == nil {
		err = &StreamError{Err: err}
	}
	return n, err
}

// ServerError is a 4xx/5xx response parsed out of the canonical envelope.
// Maps to CLI exit code 1 (4xx) or 2 (5xx).
type ServerError struct {
	Status int
	API    api.APIError
	// RetryAfter is the reply's Retry-After: how long to wait before
	// repeating the same call (409 space.not_pushed on the routes that
	// share a space). Zero when the reply carries none.
	RetryAfter time.Duration
}

func (e *ServerError) Error() string {
	if e.API.Message != "" {
		return fmt.Sprintf("%s: %s (%s)", http.StatusText(e.Status), e.API.Message, e.API.Code)
	}
	return fmt.Sprintf("%s (%d)", http.StatusText(e.Status), e.Status)
}

func (e *ServerError) IsClient() bool { return e.Status >= 400 && e.Status < 500 }
func (e *ServerError) IsServer() bool { return e.Status >= 500 }

func parseServerError(resp *http.Response) error {
	raw, _ := io.ReadAll(resp.Body)
	out := &ServerError{Status: resp.StatusCode, RetryAfter: retryAfter(resp.Header)}
	if len(raw) > 0 {
		var env api.ErrorEnvelope
		if err := json.Unmarshal(raw, &env); err == nil {
			out.API = env.Error
		}
	}
	if out.API.Code == "" {
		out.API.Code = "unknown"
		out.API.Message = http.StatusText(resp.StatusCode)
	}
	return out
}

// retryAfter reads a Retry-After header given in seconds, the form the
// server sends; zero for any other value.
func retryAfter(h http.Header) time.Duration {
	secs, err := strconv.ParseUint(h.Get("Retry-After"), 10, 31)
	if err != nil {
		return 0
	}
	return time.Duration(secs) * time.Second
}
