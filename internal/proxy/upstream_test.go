package proxy

import (
	"context"
	"io"
	"net/http"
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
		proxy := serve(t, New(fixed(cfg)))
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
	handler := New(fixed(cfg))
	proxy := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
		finished <- struct{}{}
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
