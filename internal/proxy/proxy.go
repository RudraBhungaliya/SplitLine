// Package proxy forwards HTTP/1.1 and HTTP/2 requests to the configured
// upstreams.
package proxy

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

// maxIdlePerTarget replaces the standard library's limit of 2, which would
// reconnect constantly under concurrent load.
const maxIdlePerTarget = 256

// Handler is the reverse proxy. It is safe for concurrent use.
type Handler struct {
	current   func() *config.Config
	transport *http.Transport
	table     atomic.Pointer[table]
}

// New returns a proxy that follows the configuration returned by current, such
// as config.Store.Current. Routes and upstreams apply from the next request;
// timeouts are fixed here, so that reloads keep the connection pool.
func New(current func() *config.Config) *Handler {
	return &Handler{current: current, transport: newTransport(current().Timeouts)}
}

// currentTable compiles the routing table again when the configuration changed.
func (h *Handler) currentTable() *table {
	cfg := h.current()
	if t := h.table.Load(); t != nil && t.cfg == cfg {
		return t
	}
	// Concurrent requests may each compile it. That is cheap, harmless and
	// over after one round, so it needs no lock.
	t := newTable(cfg, func(u config.Upstream) http.Handler {
		return newUpstream(u, h.transport)
	})
	h.table.Store(t)
	return t
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		http.Error(w, "CONNECT is not supported", http.StatusMethodNotAllowed)
		return
	}
	route := h.currentTable().match(r.Host, r.URL.Path)
	if route == nil {
		http.Error(w, "no route matches this request", http.StatusNotFound)
		return
	}
	if route.timeout > 0 {
		ctx, cancel := context.WithTimeout(r.Context(), route.timeout)
		defer cancel()
		r = r.WithContext(ctx)
	}
	route.upstream.ServeHTTP(w, r)
}

func newTransport(t config.Timeouts) *http.Transport {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true) // for https targets that negotiate it
	return &http.Transport{
		Protocols:             protocols,
		DialContext:           (&net.Dialer{Timeout: t.Connect, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   t.Connect,
		ResponseHeaderTimeout: t.ResponseHeader,
		IdleConnTimeout:       t.Idle,
		MaxIdleConnsPerHost:   maxIdlePerTarget,
		// Pass bodies through untouched: the transport would otherwise ask for
		// gzip on its own and hand the client a decompressed body.
		DisableCompression: true,
	}
}

func newUpstream(u config.Upstream, transport http.RoundTripper) http.Handler {
	targets := make([]*url.URL, len(u.Targets))
	for i, target := range u.Targets {
		targets[i], _ = url.Parse(target) // config.Validate has already parsed it
	}
	var next atomic.Uint64
	return &httputil.ReverseProxy{
		Transport:    transport,
		ErrorHandler: handleError,
		BufferPool:   copyBuffers,
		Rewrite: func(r *httputil.ProxyRequest) {
			// ReverseProxy drops query parameters that Go cannot parse. Forward
			// the original, so upstreams see what the client sent.
			r.Out.URL.RawQuery = r.In.URL.RawQuery
			r.SetURL(targets[(next.Add(1)-1)%uint64(len(targets))])
			r.Out.Host = r.In.Host
			r.SetXForwarded()
		},
	}
}
