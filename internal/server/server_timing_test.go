package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServerTiming_EveryResponseCarriesHandlerTime(t *testing.T) {
	d, teardown := newTestDeps(t)
	defer teardown()
	e := buildEcho(d)

	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/v1/health", http.StatusOK},
		{http.MethodPost, "/v1/spaces/s/objects/query", http.StatusNotFound},
		{http.MethodGet, "/v1/no-such-route", http.StatusNotFound},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)

		require.Equal(t, tc.status, rec.Code, tc.path)
		assert.Regexp(t, `^app;dur=\d+\.\d$`, rec.Header().Get(serverTimingHeader), tc.path)
	}
}
