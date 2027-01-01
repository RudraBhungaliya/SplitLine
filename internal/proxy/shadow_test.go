package proxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/cassette"
	"github.com/RudraBhungaliya/SplitLine/internal/config"
	"github.com/RudraBhungaliya/SplitLine/internal/shadow"
)

// shadowConfig copies every request for production to staging.
func shadowConfig(production, staging string) *config.Config {
	cfg := testConfig(production)
	cfg.Upstreams = append(cfg.Upstreams, config.Upstream{Name: "staging", Targets: []string{staging}})
	cfg.Routes[0].Shadow = &config.Shadow{Upstream: "staging", SamplePercent: 100, MaxBodyBytes: 1 << 10}
	return cfg
}

// waitStats waits until done accepts the handler's shadow statistics.
func waitStats(t *testing.T, h *Handler, done func(shadow.Stats) bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !done(h.ShadowStats()); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("shadow stats never settled: %+v", h.ShadowStats())
		}
	}
}

func TestShadowGetsTheSameRequest(t *testing.T) {
	type seen struct{ method, uri, host, body, forwarded, private, marker string }
	record := func(to chan<- seen, answer string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			to <- seen{r.Method, r.RequestURI, r.Host, string(body), r.Header.Get("X-Forwarded-For"), r.Header.Get("X-Private"), r.Header.Get("X-Shadow")}
			io.WriteString(w, answer)
		})
	}
	production, staging := make(chan seen, 1), make(chan seen, 1)
	cfg := shadowConfig(serve(t, record(production, "production")).URL, serve(t, record(staging, "staging")).URL)
	cfg.Routes[0].Shadow.SetHeaders = map[string]string{"X-Shadow": "1"}
	proxy := serve(t, New(t.Context(), fixed(cfg)))

	req := newRequest(t, "POST", proxy.URL+"/a%2Fb?x=1;y", strings.NewReader("order"))
	req.Host = "shop.example.com"
	req.Header.Set("Connection", "X-Private")
	req.Header.Set("X-Private", "hop-by-hop")
	if _, body := do(t, req); body != "production" {
		t.Errorf("client got %q", body)
	}
	want := seen{"POST", "/a%2Fb?x=1;y", "shop.example.com", "order", "127.0.0.1", "", ""}
	if got := <-production; got != want {
		t.Errorf("production got %+v, want %+v", got, want)
	}
	want.marker = "1"
	if got := <-staging; got != want {
		t.Errorf("staging got %+v, want %+v", got, want)
	}
}

// With every worker stuck, production must answer as if shadowing were off.
func TestStuckStagingNeverBlocksProduction(t *testing.T) {
	for _, drop := range []string{config.DropNewest, config.DropOldest} {
		t.Run(drop, func(t *testing.T) {
			release := make(chan struct{})
			staging := serve(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
			cfg := shadowConfig(serve(t, &counter{status: 200}).URL, staging.URL)
			cfg.Shadowing.Workers, cfg.Shadowing.Queue, cfg.Shadowing.Drop = 2, 3, drop
			h := New(t.Context(), fixed(cfg))
			proxy := serve(t, h)

			// No response could arrive here if production waited for staging,
			// because staging answers only after this loop.
			var wg sync.WaitGroup
			for range 10 {
				wg.Go(func() {
					for range 20 {
						if got := status(t, "POST", proxy.URL, strings.NewReader("body")); got != 200 {
							t.Errorf("got %d", got)
						}
					}
				})
			}
			wg.Wait()
			waitStats(t, h, func(s shadow.Stats) bool { return s.QueueFull == 195 && s.BufferedBytes == 5*4 })
			close(release)
			waitStats(t, h, func(s shadow.Stats) bool { return s.Sent == 5 && s.BufferedBytes == 0 })
		})
	}
}

func TestBrokenStagingNeverReachesTheClient(t *testing.T) {
	hijack := func(raw string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				io.WriteString(conn, raw)
				conn.Close()
			}
		}
	}
	for name, tc := range map[string]struct {
		staging http.Handler // nil refuses connections
		failed  bool
	}{
		"refused":         {nil, true},
		"closes at once":  {hijack(""), true},
		"garbage":         {hijack("not http\r\n\r\n"), true},
		"breaks mid-body": {hijack("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\npartial"), true},
		"too slow": {http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body) // a server notices a disconnect only after the body
			hang(w, r)
		}), true},
		"500 storm": {&counter{status: 500}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			staging := serve(t, tc.staging)
			if tc.staging == nil {
				staging.Close()
			}
			cfg := shadowConfig(serve(t, &counter{status: 200}).URL, staging.URL)
			cfg.Shadowing.Timeout = 100 * time.Millisecond
			h := New(t.Context(), fixed(cfg))
			proxy := serve(t, h)
			for range 20 {
				if got := status(t, "POST", proxy.URL, strings.NewReader("body")); got != 200 {
					t.Errorf("client got %d", got)
				}
			}
			waitStats(t, h, func(s shadow.Stats) bool {
				done := s.Sent
				if tc.failed {
					done = s.Failed
				}
				return done == 20 && s.BufferedBytes == 0
			})
		})
	}
}

func TestShadowIsSentWhenProductionFails(t *testing.T) {
	staging := &counter{status: 200}
	cfg := shadowConfig(serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		panic(http.ErrAbortHandler) // production drops the connection
	})).URL, serve(t, staging).URL)
	h := New(t.Context(), fixed(cfg))
	if got := status(t, "POST", serve(t, h).URL, strings.NewReader("body")); got != http.StatusBadGateway {
		t.Errorf("got %d", got)
	}
	waitStats(t, h, func(s shadow.Stats) bool { return s.Sent == 1 })
}

func TestLiveDiff(t *testing.T) {
	answer := func(body string) string {
		return serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/stream" {
				http.NewResponseController(w).Flush()
			}
			io.WriteString(w, body)
		})).URL
	}
	for _, tc := range []struct {
		staging          string
		matched, drifted int64
	}{{`{"ts":2,"v":1}`, 2, 0}, {`{"ts":2,"v":2}`, 0, 2}} {
		cfg := shadowConfig(answer(`{"v":1,"ts":1}`), answer(tc.staging))
		cfg.Diff.Ignore = []string{"$.ts"}
		h := New(t.Context(), fixed(cfg))
		proxy := serve(t, h)
		for _, path := range []string{"/", "/stream"} {
			if _, body := do(t, newRequest(t, "GET", proxy.URL+path, nil)); body != `{"v":1,"ts":1}` {
				t.Errorf("client got %s", body)
			}
		}
		waitStats(t, h, func(s shadow.Stats) bool {
			return s.Matched == tc.matched && s.Drifted == tc.drifted && s.BufferedBytes == 0
		})
	}
}

// The client saw no answer, so there is nothing to compare or record.
func TestClientDisconnectIsNotDrift(t *testing.T) {
	arrived := make(chan struct{}, 1)
	production := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		hang(w, r)
	}))
	staging := serve(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	cfg := shadowConfig(production.URL, staging.URL)
	cfg.Recording = cassette.DefaultRecording()
	cfg.Recording.Enabled, cfg.Recording.Dir = true, t.TempDir()
	h := New(t.Context(), fixed(cfg))
	proxy := serve(t, h)

	ctx, hangUp := context.WithCancel(t.Context())
	go func() { <-arrived; hangUp() }()
	if res, err := http.DefaultClient.Do(newRequest(t, "GET", proxy.URL, nil).WithContext(ctx)); err == nil {
		res.Body.Close()
		t.Fatal("expected an error")
	}
	waitStats(t, h, func(s shadow.Stats) bool { return s.Sent == 1 })
	if s := h.ShadowStats(); s.Drifted != 0 || h.Recorded().Frames.Load() != 0 {
		t.Errorf("got %+v, recorded %d", s, h.Recorded().Frames.Load())
	}
}

func TestRecentDrifts(t *testing.T) {
	answer := func(body string) string {
		return serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) })).URL
	}
	h := New(t.Context(), fixed(shadowConfig(answer(`{"n":1}`), answer(`{"n":2}`))))
	proxy := serve(t, h)
	for n := range 12 {
		status(t, "GET", fmt.Sprintf("%s/%d?token=x", proxy.URL, n), nil)
		waitStats(t, h, func(s shadow.Stats) bool { return s.Drifted == int64(n+1) })
	}
	got := h.RecentDrifts()
	if last := got[len(got)-1]; len(got) != 10 || got[0].Path != "/2" || last.Path != "/11" || last.First != "body $.n changed" || last.Differences != 1 || last.RequestID == "" {
		t.Errorf("got %+v", got)
	}
}
