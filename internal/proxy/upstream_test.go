package proxy

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

// counter is an upstream that answers with a fixed status and counts requests.
type counter struct {
	status int
	hits   atomic.Int64
}

func (c *counter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	c.hits.Add(1)
	w.WriteHeader(c.status)
}

func status(t *testing.T, method, url string, body io.Reader) int {
	t.Helper()
	res, _ := do(t, newRequest(t, method, url, body))
	return res.StatusCode
}

func TestCircuitBreakerShedsLoad(t *testing.T) {
	for _, tc := range []struct{ upstream, final int }{
		{http.StatusServiceUnavailable, 2},  // opens after two failures
		{http.StatusInternalServerError, 5}, // an application error never opens it
	} {
		backend := &counter{status: tc.upstream}
		cfg := testConfig(serve(t, backend).URL)
		cfg.Upstreams[0].CircuitBreaker = &config.CircuitBreaker{Failures: 2, Cooldown: time.Hour}
		proxy := serve(t, New(t.Context(), fixed(cfg)))
		for range 5 {
			if got := status(t, "GET", proxy.URL, nil); got != tc.upstream {
				t.Errorf("got %d, want %d", got, tc.upstream)
			}
		}
		if got := backend.hits.Load(); got != int64(tc.final) {
			t.Errorf("status %d: upstream got %d of 5 requests, want %d", tc.upstream, got, tc.final)
		}
	}
}

func TestClientDisconnectIsNotAFailure(t *testing.T) {
	started := make(chan struct{})
	cfg := testConfig(serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hang" {
			close(started)
			hang(w, r)
		}
	})).URL)
	cfg.Upstreams[0].CircuitBreaker = &config.CircuitBreaker{Failures: 1, Cooldown: time.Hour}
	finished := make(chan struct{}, 2)
	handler := New(t.Context(), fixed(cfg))
	proxy := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { finished <- struct{}{} }() // the handler aborts
		handler.ServeHTTP(w, r)
	}))

	ctx, disconnect := context.WithCancel(t.Context())
	go func() {
		<-started
		disconnect()
	}()
	if res, err := http.DefaultClient.Do(newRequest(t, "GET", proxy.URL+"/hang", nil).WithContext(ctx)); err == nil {
		res.Body.Close()
		t.Fatal("request was not canceled")
	}
	<-finished
	if got := status(t, "GET", proxy.URL, nil); got != http.StatusOK {
		t.Errorf("circuit opened because a client hung up: got %d", got)
	}
}

func TestRetries(t *testing.T) {
	for _, tc := range []struct {
		name, method, body string
		retries            int
		want               int
		badHits            int64
	}{
		{"GET", "GET", "", 1, 200, 1},
		{"DELETE", "DELETE", "", 1, 200, 1},
		{"retries off", "GET", "", 0, 503, 1},
		{"POST may have taken effect", "POST", "", 1, 503, 1},
		{"body was consumed", "PUT", "data", 1, 503, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad, good := &counter{status: 503}, &counter{status: 200}
			cfg := testConfig(serve(t, bad).URL, serve(t, good).URL)
			cfg.Upstreams[0].Retries = tc.retries
			proxy := serve(t, New(t.Context(), fixed(cfg)))
			if got := status(t, tc.method, proxy.URL, strings.NewReader(tc.body)); got != tc.want {
				t.Errorf("got %d, want %d", got, tc.want)
			}
			if got := bad.hits.Load(); got != tc.badHits {
				t.Errorf("failing target got %d requests, want %d", got, tc.badHits)
			}
		})
	}
}

func TestRetryAfterConnectionError(t *testing.T) {
	dead := serve(t, http.NotFoundHandler())
	dead.Close()
	cfg := testConfig(dead.URL, serve(t, &counter{status: 200}).URL)
	cfg.Upstreams[0].Retries = 1
	if got := status(t, "GET", serve(t, New(t.Context(), fixed(cfg))).URL, nil); got != 200 {
		t.Errorf("got %d", got)
	}
}

func TestExhaustedRetriesReturnTheLastAnswer(t *testing.T) {
	a, b := &counter{status: 503}, &counter{status: 502}
	cfg := testConfig(serve(t, a).URL, serve(t, b).URL)
	cfg.Upstreams[0].Retries = 1
	if got := status(t, "GET", serve(t, New(t.Context(), fixed(cfg))).URL, nil); got != 502 {
		t.Errorf("got %d", got)
	}
	if a.hits.Load() != 1 || b.hits.Load() != 1 {
		t.Errorf("hits: %d and %d, want 1 and 1", a.hits.Load(), b.hits.Load())
	}
}

func TestReloadKeepsUnchangedUpstreams(t *testing.T) {
	backend := &counter{status: 503}
	cfg := testConfig(serve(t, backend).URL)
	cfg.Upstreams[0].CircuitBreaker = &config.CircuitBreaker{Failures: 1, Cooldown: time.Hour}
	var live atomic.Pointer[config.Config]
	live.Store(cfg)
	proxy := serve(t, New(t.Context(), live.Load))
	status(t, "GET", proxy.URL, nil) // opens the circuit

	// A reload parses the file again, so nothing is shared with the old version.
	reloaded := testConfig(cfg.Upstreams[0].Targets[0])
	reloaded.Upstreams[0].CircuitBreaker = &config.CircuitBreaker{Failures: 1, Cooldown: time.Hour}
	reloaded.Routes[0].Timeout = time.Minute
	live.Store(reloaded)
	status(t, "GET", proxy.URL, nil)
	if got := backend.hits.Load(); got != 1 {
		t.Errorf("an unrelated reload closed the circuit: %d requests", got)
	}

	changed := *reloaded
	changed.Upstreams = []config.Upstream{{Name: "primary", Targets: cfg.Upstreams[0].Targets}}
	live.Store(&changed)
	status(t, "GET", proxy.URL, nil)
	if got := backend.hits.Load(); got != 2 {
		t.Errorf("a changed upstream kept its old settings: %d requests", got)
	}
}

func TestReloadStopsOldHealthChecks(t *testing.T) {
	checks := make(chan string, 100)
	backend := func(name string) string {
		return serve(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/healthz" {
				select {
				case checks <- name:
				default:
				}
			}
		})).URL
	}
	withChecks := func(target string) *config.Config {
		cfg := testConfig(target)
		cfg.Upstreams[0].HealthCheck = &config.HealthCheck{Path: "/healthz", Interval: 5 * time.Millisecond, Timeout: time.Second}
		return cfg
	}
	var live atomic.Pointer[config.Config]
	live.Store(withChecks(backend("old")))
	proxy := serve(t, New(t.Context(), live.Load))
	if got := <-checks; got != "old" { // before any request
		t.Fatalf("got %s", got)
	}

	live.Store(withChecks(backend("new")))
	status(t, "GET", proxy.URL, nil)
	for got := range checks { // skip old checks that were already queued
		if got == "new" {
			break
		}
	}
	time.Sleep(20 * time.Millisecond) // an old check may still be in flight
	for len(checks) > 0 {
		<-checks
	}
	for range 5 {
		if got := <-checks; got != "new" {
			t.Errorf("the removed upstream is still being checked")
		}
	}
}
