package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/balancer"
	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

func newUpstream(u config.Upstream, transport http.RoundTripper) http.Handler {
	return &httputil.ReverseProxy{
		Transport:    &balancedTransport{base: transport, balancer: balancer.New(u)},
		ErrorHandler: handleError,
		BufferPool:   copyBuffers,
		Rewrite: func(r *httputil.ProxyRequest) {
			// ReverseProxy drops query parameters that Go cannot parse. Forward
			// the original, so upstreams see what the client sent.
			r.Out.URL.RawQuery = r.In.URL.RawQuery
			r.SetXForwarded()
		},
	}
}

// balancedTransport sends each request to a target chosen by the balancer and
// reports the result back to it.
type balancedTransport struct {
	base     http.RoundTripper
	balancer *balancer.Balancer
}

func (t *balancedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	target, err := t.balancer.Pick(nil)
	if err != nil {
		return nil, err
	}
	return t.attempt(req, target)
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
