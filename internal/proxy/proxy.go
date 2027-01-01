// Package proxy forwards HTTP/1.1 and HTTP/2 requests to the configured
// upstreams.
package proxy

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/cassette"
	"github.com/RudraBhungaliya/SplitLine/internal/config"
	"github.com/RudraBhungaliya/SplitLine/internal/shadow"
)

// maxIdlePerTarget replaces the standard library's limit of 2, which would
// reconnect constantly under concurrent load.
const maxIdlePerTarget = 256

// Handler is the reverse proxy. It is safe for concurrent use.
type Handler struct {
	ctx       context.Context // bounds background work
	current   func() *config.Config
	transport *http.Transport
	shadows   *shadow.Pool
	recorded  cassette.Counters
	rejected  statusCounts
	closing   sync.WaitGroup // recorders that a reload replaced
	table     atomic.Pointer[table]
	rebuild   sync.Mutex // held while replacing table
}

// New returns a proxy that follows the configuration returned by current, such
// as config.Store.Current. Routes and upstreams apply from the next request;
// timeouts and shadow limits are fixed here, so that reloads keep the connection
// pool and the shadow queue. Health checks and shadow workers run until ctx is
// done.
func New(ctx context.Context, current func() *config.Config) *Handler {
	h := &Handler{
		ctx:       ctx,
		current:   current,
		transport: newTransport(current().Timeouts),
		shadows:   shadow.NewPool(ctx, current().Shadowing),
	}
	h.currentTable() // starts the health checks before the first request
	return h
}

// Close waits for the shadow workers, which stop at the end of New's ctx, and
// writes the rest of a recording. Call it when no request is running anymore.
func (h *Handler) Close() {
	h.shadows.Wait()
	h.table.Load().recorder.Close()
	h.closing.Wait()
}

// Recorded returns the live recording counters.
func (h *Handler) Recorded() *cassette.Counters { return &h.recorded }

// ShadowStats returns what happened to the shadow copies so far.
func (h *Handler) ShadowStats() shadow.Stats { return h.shadows.Stats() }

// RecentDrifts returns the latest shadow responses that differed, oldest first.
func (h *Handler) RecentDrifts() []shadow.Drift { return h.shadows.RecentDrifts() }

// currentTable compiles the routing table again when the configuration changed.
func (h *Handler) currentTable() *table {
	if t := h.table.Load(); t != nil && t.cfg == h.current() {
		return t
	}
	h.rebuild.Lock()
	defer h.rebuild.Unlock()
	cfg, old := h.current(), h.table.Load()
	if old != nil && old.cfg == cfg {
		return old // another request was faster
	}

	upstreams := make(map[string]*upstream)
	for _, u := range cfg.Upstreams {
		// An unchanged upstream keeps its latencies and open circuits.
		if old != nil && old.upstreams[u.Name] != nil && reflect.DeepEqual(old.upstreams[u.Name].cfg, u) {
			upstreams[u.Name] = old.upstreams[u.Name]
		} else {
			upstreams[u.Name] = newUpstream(h.ctx, u, h.transport)
			if old != nil && old.upstreams[u.Name] != nil {
				upstreams[u.Name].statuses = old.upstreams[u.Name].statuses
			}
		}
	}
	t := newTable(cfg, upstreams)
	if old != nil && reflect.DeepEqual(old.cfg.Recording, cfg.Recording) {
		t.recorder = old.recorder
	} else if cfg.Recording.Enabled {
		var err error
		if t.recorder, err = cassette.NewRecorder(cfg.Recording, &h.recorded); err != nil {
			slog.Error("recording is off", "error", err)
		}
	}
	h.table.Store(t)
	if old != nil {
		if old.recorder != t.recorder {
			h.closing.Go(old.recorder.Close) // may wait for the disk
		}
		for name, u := range old.upstreams {
			if upstreams[name] != u {
				u.stop()
			}
		}
	}
	return t
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start, answer, complete := time.Now(), &statusWriter{ResponseWriter: w}, false
	w = answer
	identify(r)
	table := h.currentTable()
	route := table.match(r.Host, r.URL.Path)
	defer func() {
		statuses, name := &h.rejected, ""
		if route != nil {
			statuses, name = route.upstream.statuses, route.upstream.cfg.Name
		}
		statuses[answer.result(complete)].Add(1)
		logAccess(&table.cfg.Logging, r, answer, name, complete, time.Since(start))
	}()

	if r.Method == http.MethodConnect {
		route = nil // CONNECT names a host, not a path
		http.Error(w, "CONNECT is not supported", http.StatusMethodNotAllowed)
		complete = true
		return
	}
	if route == nil {
		http.Error(w, "no route matches this request", http.StatusNotFound)
		complete = true
		return
	}
	e := table.recorder.Capture(r) // nil if this request is not recorded
	w = e.Observe(w)
	defer func() { e.Submit(complete) }()

	var c *shadow.Copy // nil is valid and does nothing
	if route.shadow != nil {
		c = h.shadows.Tee(r, route.shadow)
		defer c.Submit() // deferred, so that an aborted response does not lose the copy
		w = c.Observe(w)
	}
	if route.timeout > 0 {
		ctx, cancel := context.WithTimeout(r.Context(), route.timeout)
		defer cancel()
		r = r.WithContext(ctx)
	}
	route.upstream.ServeHTTP(w, r)
	// Not reached if the response was aborted.
	c.Finish()
	complete = true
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
