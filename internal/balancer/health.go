package balancer

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

// unhealthyAfter failed checks in a row take a target out of rotation, so that
// one lost packet does not. A single good check brings it back.
const unhealthyAfter = 2

// StartHealthChecks checks every target in the background until ctx is done.
// Targets count as healthy until their checks fail.
func (b *Balancer) StartHealthChecks(ctx context.Context, hc config.HealthCheck, transport http.RoundTripper) {
	for _, t := range b.targets {
		go t.checkHealth(ctx, hc, transport)
	}
}

func (t *Target) checkHealth(ctx context.Context, hc config.HealthCheck, transport http.RoundTripper) {
	ticker := time.NewTicker(hc.Interval)
	defer ticker.Stop()
	failures := 0
	for {
		healthy := t.healthy(ctx, hc, transport)
		if ctx.Err() != nil {
			return // the check was interrupted, so its result means nothing
		}
		if healthy {
			failures = 0
			if t.down.Swap(false) {
				slog.Info("health check passed, target is back in use", "target", t.URL.Host)
			}
		} else if failures++; failures >= unhealthyAfter && !t.down.Swap(true) {
			slog.Warn("health check failed, target is skipped", "target", t.URL.Host)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (t *Target) healthy(ctx context.Context, hc config.HealthCheck, transport http.RoundTripper) bool {
	ctx, cancel := context.WithTimeout(ctx, hc.Timeout)
	defer cancel()
	url, err := t.URL.Parse(hc.Path) // replaces any path in the target URL
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url.String(), nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "splitline-health-check")
	res, err := transport.RoundTrip(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	io.CopyN(io.Discard, res.Body, 4<<10) // lets the connection be reused
	return res.StatusCode >= 200 && res.StatusCode < 300
}
