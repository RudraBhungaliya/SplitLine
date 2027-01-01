package proxy

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"

	"github.com/RudraBhungaliya/SplitLine/internal/balancer"
)

// handleError answers a request that got no response from its upstream.
func handleError(w http.ResponseWriter, r *http.Request, err error) {
	// Shadow copies take the error themselves. Logging each one would let a
	// staging outage flood the log of the production proxy.
	if rec, ok := w.(interface{ ProxyError(error) }); ok {
		rec.ProxyError(err)
		return
	}
	if errors.Is(r.Context().Err(), context.Canceled) {
		// The client hung up. An error status would be compared with the shadow
		// and recorded, as if the upstream had answered with it.
		panic(http.ErrAbortHandler)
	}
	status := http.StatusBadGateway
	if errors.Is(err, balancer.ErrUnavailable) {
		status = http.StatusServiceUnavailable
	} else if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
		status = http.StatusGatewayTimeout
	}
	// The query is left out of the log because it may hold secrets.
	slog.Warn("upstream request failed", "method", r.Method, "path", r.URL.Path,
		"status", status, "request_id", r.Header.Get(requestIDHeader), "error", err)
	http.Error(w, http.StatusText(status), status)
}
