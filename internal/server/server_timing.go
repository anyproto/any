package server

import (
	"strconv"
	"time"

	"github.com/labstack/echo/v4"
)

const serverTimingHeader = "Server-Timing"

// serverTimingMiddleware sets Server-Timing: app;dur=<ms>, the time from the
// request reaching the server to its response headers being written.
func serverTimingMiddleware(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		start := time.Now()
		res := c.Response()
		res.Before(func() {
			ms := float64(time.Since(start).Microseconds()) / 1000
			res.Header().Set(serverTimingHeader, "app;dur="+strconv.FormatFloat(ms, 'f', 1, 64))
		})
		return next(c)
	}
}
