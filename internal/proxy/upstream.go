package proxy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/balancer"
	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

// upstream forwards requests to the targets of one configured upstream.
type upstream struct {
	http.Handler
	cfg      config.Upstream
	stop     context.CancelFunc // ends the health checks
	targets  *balancer.Balancer
	statuses *statusCounts // of client requests; shared by all versions of the upstream
}

func newUpstream(ctx context.Context, u config.Upstream, transport http.RoundTripper) *upstream {
	ctx, stop := context.WithCancel(ctx)
	targets := balancer.New(u)
	if u.HealthCheck != nil {
		targets.StartHealthChecks(ctx, *u.HealthCheck, transport)
	}
	return &upstream{cfg: u, stop: stop, targets: targets, statuses: new(statusCounts), Handler: &httputil.ReverseProxy{
		Transport:    &balancedTransport{base: transport, balancer: targets, retries: u.Retries},
		ErrorHandler: handleError,
		BufferPool:   copyBuffers,
		Rewrite: func(r *httputil.ProxyRequest) {
			// ReverseProxy drops query parameters that Go cannot parse. Forward
			// the original, so upstreams see what the client sent.
			r.Out.URL.RawQuery = r.In.URL.RawQuery
			r.SetXForwarded()
		},
	}}
}

// balancedTransport sends each request to a target chosen by the balancer and
// reports the result back to it.
type balancedTransport struct {
	base     http.RoundTripper
	balancer *balancer.Balancer
	retries  int
}

func (t *balancedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	target, err := t.balancer.Pick(nil)
	if err != nil {
		return nil, err
	}
	var tried []*balancer.Target
	for {
		res, err := t.attempt(req, target)
		if len(tried) == t.retries || !failed(res, err) || !retryable(req) {
			return res, err
		}
		tried = append(tried, target)
		next, pickErr := t.balancer.Pick(tried)
		if pickErr != nil {
			return res, err // the first failure says more than "no target"
		}
		if res != nil {
			res.Body.Close()
		}
		slog.Warn("retrying on another target", "method", req.Method, "path", req.URL.Path,
			"failed", target.URL.Host, "next", next.URL.Host, "request_id", req.Header.Get(requestIDHeader))
		target = next
	}
}

// retryable reports whether sending req twice is safe and possible. A body can
// be read only once, and the first attempt may have consumed it.
func retryable(req *http.Request) bool {
	if req.Context().Err() != nil || (req.Body != nil && req.Body != http.NoBody) {
		return false
	}
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, http.MethodPut, http.MethodDelete:
		return true
	}
	return false
}

func (t *balancedTransport) attempt(req *http.Request, target *balancer.Target) (*http.Response, error) {
	// A RoundTripper must not modify its request, so route a copy.
	out := req.WithContext(req.Context())
	url := *req.URL
	out.URL = &url
	(&httputil.ProxyRequest{Out: out}).SetURL(target.URL)
	out.Host = req.Host // SetURL clears it; upstreams must see the client's Host

	start := time.Now()
	res, err := t.base.RoundTrip(out)
	if err != nil && errors.Is(req.Context().Err(), context.Canceled) {
		target.Cancel() // the client hung up, which is not the target's fault
		return nil, err
	}
	target.Done(time.Since(start), !failed(res, err))
	if err != nil {
		return nil, fmt.Errorf("target %s: %w", target.URL.Host, err)
	}
	return res, nil
}

// failed reports whether the target could not serve the request. Other statuses
// such as 500 may be the fault of one request, so they do not count.
func failed(res *http.Response, err error) bool {
	if err != nil {
		return true
	}
	switch res.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}
