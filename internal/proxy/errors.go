package proxy

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
)

// handleError answers a request that got no response from its upstream.
func handleError(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusBadGateway
	if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
		status = http.StatusGatewayTimeout
	}
	// A client that hung up is not an upstream failure.
	if !errors.Is(r.Context().Err(), context.Canceled) {
		// The query is left out of the log because it may hold secrets.
		slog.Warn("upstream request failed", "method", r.Method, "target", r.URL.Host,
			"path", r.URL.Path, "status", status, "error", err)
	}
	http.Error(w, http.StatusText(status), status)
}
