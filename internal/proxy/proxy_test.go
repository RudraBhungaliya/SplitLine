package proxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

// testConfig routes everything to one upstream with the given targets.
func testConfig(targets ...string) *config.Config {
	return &config.Config{
		Timeouts: config.Timeouts{
			ReadHeader: 5 * time.Second, Connect: 5 * time.Second, ResponseHeader: 5 * time.Second,
			Idle: 5 * time.Second, Shutdown: 5 * time.Second,
		},
		Shadowing: config.Shadowing{Workers: 4, Queue: 64, Drop: config.DropNewest, MaxMemory: 1 << 20, Timeout: 5 * time.Second},
		Upstreams: []config.Upstream{{Name: "primary", Targets: targets}},
		Routes:    []config.Route{{PathPrefix: "/", Upstream: "primary"}},
	}
}

// fixed adapts a configuration that never changes to New.
func fixed(cfg *config.Config) func() *config.Config {
	return func() *config.Config { return cfg }
}

func serve(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// startProxy starts an upstream running backend and a proxy in front of it.
func startProxy(t *testing.T, backend http.HandlerFunc) *httptest.Server {
	t.Helper()
	return serve(t, New(t.Context(), fixed(testConfig(serve(t, backend).URL))))
}

func do(t *testing.T, req *http.Request) (*http.Response, string) {
	t.Helper()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, string(body)
}

func newRequest(t *testing.T, method, url string, body io.Reader) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestForward(t *testing.T) {
	proxy := startProxy(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Upstream", "yes")
		w.WriteHeader(http.StatusTeapot)
		fmt.Fprintf(w, "%s %s %s %s", r.Method, r.Host, r.RequestURI, body)
	})
	// The escaped slash and the semicolon must both survive.
	req := newRequest(t, "POST", proxy.URL+"/a%2Fb/c?x=1;y=2&z=%zz", http.NoBody)
	req.Body = io.NopCloser(io.LimitReader(repeat('x'), 5))
	req.Host = "shop.example.com"
	res, body := do(t, req)
	if want := "POST shop.example.com /a%2Fb/c?x=1;y=2&z=%zz xxxxx"; body != want {
		t.Errorf("got %q, want %q", body, want)
	}
	if res.StatusCode != http.StatusTeapot || res.Header.Get("X-Upstream") != "yes" {
		t.Errorf("got %d %v", res.StatusCode, res.Header)
	}
}

// repeat is an endless reader of one byte.
type repeat byte

func (b repeat) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

func TestTargetsTakeTurns(t *testing.T) {
	var targets []string
	for _, name := range []string{"a", "b"} {
		targets = append(targets, serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, name)
		})).URL)
	}
	proxy := serve(t, New(t.Context(), fixed(testConfig(targets...))))
	var got string
	for range 4 {
		_, body := do(t, newRequest(t, "GET", proxy.URL, nil))
		got += body
	}
	if got != "abab" {
		t.Errorf("got %q", got)
	}
}

func TestRejectedRequests(t *testing.T) {
	cfg := testConfig("http://127.0.0.1:1")
	cfg.Routes[0].PathPrefix = "/api"
	h := New(t.Context(), fixed(cfg))
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/other", http.StatusNotFound},
		{"CONNECT", "/api", http.StatusMethodNotAllowed},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.want {
			t.Errorf("%s %s: got %d, want %d", tc.method, tc.path, w.Code, tc.want)
		}
	}
}

func TestConnectionsAreReused(t *testing.T) {
	remotes := make(map[string]bool) // the requests are sequential
	proxy := startProxy(t, func(_ http.ResponseWriter, r *http.Request) { remotes[r.RemoteAddr] = true })
	for range 10 {
		do(t, newRequest(t, "GET", proxy.URL, nil))
	}
	if len(remotes) != 1 {
		t.Errorf("10 requests used %d upstream connections", len(remotes))
	}
}

func TestReloadUnderLoad(t *testing.T) {
	upstream := func(name string) string {
		return serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, name) })).URL
	}
	var live atomic.Pointer[config.Config]
	before, after := testConfig(upstream("before")), testConfig(upstream("after"))
	live.Store(before)
	proxy := serve(t, New(t.Context(), live.Load))

	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				res, err := http.Get(proxy.URL)
				if err != nil {
					t.Error(err)
					return
				}
				body, _ := io.ReadAll(res.Body)
				res.Body.Close()
				if s := string(body); s != "before" && s != "after" {
					t.Errorf("got %d %q", res.StatusCode, s)
				}
			}
		})
	}
	for range 20 {
		for cfg, want := range map[*config.Config]string{before: "before", after: "after"} {
			live.Store(cfg)
			// The change must hold for every request that starts after it.
			if _, body := do(t, newRequest(t, "GET", proxy.URL, nil)); body != want {
				t.Errorf("got %q, want %q", body, want)
			}
		}
	}
	close(done)
	wg.Wait()
}
