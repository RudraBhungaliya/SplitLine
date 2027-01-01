package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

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
