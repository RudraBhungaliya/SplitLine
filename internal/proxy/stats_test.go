package proxy

import (
	"maps"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/circuit"
	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

func TestStats(t *testing.T) {
	backend := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/new":
			w.WriteHeader(http.StatusEarlyHints)
			w.WriteHeader(http.StatusCreated)
		case "/api/down":
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	cfg := testConfig(backend.URL)
	cfg.Routes[0].PathPrefix = "/api"
	cfg.Upstreams[0].CircuitBreaker = &config.CircuitBreaker{Failures: 1, Cooldown: time.Hour}
	var live atomic.Pointer[config.Config]
	live.Store(cfg)
	h := New(t.Context(), live.Load)
	proxy := serve(t, h)
	for _, path := range []string{"/api", "/api", "/api/new", "/api/down", "/api", "/nowhere"} {
		status(t, "GET", proxy.URL+path, nil)
	}

	got := h.Stats()
	want := map[int]int64{200: 2, 201: 1, 503: 2} // the last one without an attempt
	u := got.Upstreams[0]
	if u.Name != "primary" || !maps.Equal(u.Statuses, want) || !maps.Equal(got.Rejected, map[int]int64{404: 1}) {
		t.Errorf("got %v and %v", u.Statuses, got.Rejected)
	}
	if target := u.Targets[0]; target.URL != backend.URL || !target.Healthy || target.Circuit != circuit.Open || target.Latencies.Count() != 4 {
		t.Errorf("got %+v, %d attempts", target, target.Latencies.Count())
	}

	changed := *cfg
	changed.Upstreams = []config.Upstream{{Name: "primary", Targets: cfg.Upstreams[0].Targets}}
	live.Store(&changed)
	status(t, "GET", proxy.URL+"/api", nil)
	if n := h.Stats().Upstreams[0].Statuses[200]; n != 3 {
		t.Errorf("a reload reset the counter to %d", n)
	}
}
