package metrics

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/cassette"
	"github.com/RudraBhungaliya/SplitLine/internal/config"
	"github.com/RudraBhungaliya/SplitLine/internal/proxy"
)

func get(h http.Handler, path string) (int, string) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w.Code, w.Body.String()
}

func TestMetrics(t *testing.T) {
	answer := func(body string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	production, staging := answer("a"), answer("b")
	recording := cassette.DefaultRecording()
	recording.Enabled, recording.Dir = true, t.TempDir()
	cfg := &config.Config{
		Timeouts:  config.Timeouts{Connect: time.Second, ResponseHeader: time.Second, Idle: time.Second},
		Shadowing: config.Shadowing{Workers: 1, Queue: 10, Drop: config.DropNewest, MaxMemory: 1 << 20, Timeout: time.Second},
		Recording: recording,
		Upstreams: []config.Upstream{
			{Name: "production", Targets: []string{production}},
			{Name: "staging", Targets: []string{staging}},
			{Name: "gone", Targets: []string{"http://127.0.0.1:1"}, CircuitBreaker: &config.CircuitBreaker{Failures: 1, Cooldown: time.Hour}},
		},
		Routes: []config.Route{
			{PathPrefix: "/a", Upstream: "production", Shadow: &config.Shadow{Upstream: "staging", SamplePercent: 100, MaxBodyBytes: 100}},
			{PathPrefix: "/gone", Upstream: "gone"},
		},
	}
	p := proxy.New(t.Context(), func() *config.Config { return cfg })
	for _, path := range []string{"/a", "/a", "/gone", "/nowhere"} {
		get(p, path)
	}
	admin := NewHandler(p, func() bool { return true })

	want := []string{
		`splitline_requests_total{code="200",upstream="production"} 2`,
		`splitline_requests_total{code="502",upstream="gone"} 1`,
		`splitline_requests_total{code="404",upstream=""} 1`,
		fmt.Sprintf(`splitline_upstream_latency_seconds_count{target=%q,upstream="production"} 2`, production),
		fmt.Sprintf(`splitline_upstream_latency_seconds_bucket{target=%q,upstream="production",le="+Inf"} 2`, production),
		`splitline_circuit_open{target="http://127.0.0.1:1",upstream="gone"} 1`,
		fmt.Sprintf(`splitline_circuit_open{target=%q,upstream="production"} 0`, production),
		fmt.Sprintf(`splitline_target_healthy{target=%q,upstream="staging"} 1`, staging),
		`splitline_shadow_requests_total{result="answered"} 2`,
		`splitline_shadow_dropped_total{reason="queue_full"} 0`,
		`splitline_shadow_queue_length 0`,
		`splitline_diff_responses_total{result="drift"} 2`,
		`splitline_cassette_requests_total{result="written"} 3`,
		"go_goroutines ",
	}
	var missing []string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		status, body := get(admin, "/metrics")
		if status != 200 {
			t.Fatalf("got %d: %s", status, body)
		}
		missing = nil
		for _, line := range want {
			if !strings.Contains(body, line) {
				missing = append(missing, line)
			}
		}
		if strings.Contains(body, "splitline_cassette_written_bytes_total 0\n") {
			missing = append(missing, "written bytes")
		}
		if missing == nil {
			return
		}
	}
	t.Errorf("missing:\n%s", strings.Join(missing, "\n"))
}

func TestHealthEndpoints(t *testing.T) {
	cfg := &config.Config{Shadowing: config.Shadowing{Workers: 1}}
	var ready atomic.Bool
	h := NewHandler(proxy.New(t.Context(), func() *config.Config { return cfg }), ready.Load)
	check := func(path string, want int) {
		t.Helper()
		if got, _ := get(h, path); got != want {
			t.Errorf("%s: got %d, want %d", path, got, want)
		}
	}
	check("/healthz", 200)
	check("/readyz", 503)
	ready.Store(true)
	check("/readyz", 200)
	check("/", 404)
}
