// Package benchmarks measures the cost of each feature. Run it with make bench.
package benchmarks

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/cassette"
	"github.com/RudraBhungaliya/SplitLine/internal/config"
	"github.com/RudraBhungaliya/SplitLine/internal/diff"
	"github.com/RudraBhungaliya/SplitLine/internal/proxy"
	"github.com/RudraBhungaliya/SplitLine/internal/shadow"
	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

// orders returns a JSON document of about 200 bytes per order.
func orders(n int, status string) []byte {
	var items []string
	for i := range n {
		items = append(items, fmt.Sprintf(`{"id":%d,"status":%q,"customer":{"name":"Customer %d","email":"c%d@example.com"},"lines":[{"sku":"A-%d","price":12.5},{"sku":"B-%d","price":3}],"tags":["new","paid"]}`, i, status, i, i, i, i))
	}
	return []byte(`{"orders":[` + strings.Join(items, ",") + `]}`)
}

// BenchmarkProxy measures whole requests over loopback connections, which
// includes the client and both servers. Compare the cases with each other.
func BenchmarkProxy(b *testing.B) {
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.DiscardHandler))
	body := orders(10, "open")
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(body)
	}))
	defer backend.Close()

	run := func(b *testing.B, url string) {
		client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 256}}
		defer client.CloseIdleConnections()
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				res, err := client.Get(url)
				if err != nil {
					b.Error(err)
					return
				}
				io.Copy(io.Discard, res.Body)
				res.Body.Close()
			}
		})
	}
	b.Run("direct", func(b *testing.B) { run(b, backend.URL) })
	for _, tc := range []struct {
		name              string
		shadow, recording bool
	}{{"forward", false, false}, {"shadow", true, false}, {"record", false, true}} {
		b.Run(tc.name, func(b *testing.B) {
			cfg := &config.Config{
				Timeouts:  config.Timeouts{Connect: time.Second, ResponseHeader: 10 * time.Second, Idle: time.Minute},
				Shadowing: config.Shadowing{Workers: 64, Queue: 1024, Drop: config.DropNewest, MaxMemory: 64 << 20, Timeout: time.Second},
				Recording: cassette.DefaultRecording(),
				Upstreams: []config.Upstream{{Name: "a", Targets: []string{backend.URL}}, {Name: "b", Targets: []string{backend.URL}}},
				Routes:    []config.Route{{PathPrefix: "/", Upstream: "a"}},
			}
			if tc.shadow {
				cfg.Routes[0].Shadow = &config.Shadow{Upstream: "b", SamplePercent: 100, MaxBodyBytes: 1 << 20}
			}
			cfg.Recording.Enabled, cfg.Recording.Dir = tc.recording, b.TempDir()
			h := proxy.New(b.Context(), func() *config.Config { return cfg })
			front := httptest.NewServer(h)
			defer front.Close()
			run(b, front.URL)
			if tc.shadow {
				s := h.ShadowStats()
				b.ReportMetric(float64(s.QueueFull+s.MemoryFull)/float64(b.N), "dropped/op")
			}
		})
	}
}

type discard struct{ header http.Header }

func (d discard) Header() http.Header         { return d.header }
func (d discard) Write(p []byte) (int, error) { return len(p), nil }
func (d discard) WriteHeader(int)             {}

// BenchmarkTee measures what shadowing adds to a primary request. Nothing takes
// copies off the queue, so this is also the cost during a staging outage.
func BenchmarkTee(b *testing.B) {
	payload := bytes.Repeat([]byte("x"), 16<<10)
	p := shadow.NewPool(b.Context(), config.Shadowing{Queue: 1, Drop: config.DropNewest, MaxMemory: 64 << 20})
	route := &shadow.Route{Rule: &config.Shadow{SamplePercent: 100, MaxBodyBytes: 1 << 20}, Target: http.NotFoundHandler()}
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	b.RunParallel(func(pb *testing.PB) {
		buf := make([]byte, 32<<10)
		for pb.Next() {
			r := &http.Request{Method: "POST", ContentLength: int64(len(payload)), Body: io.NopCloser(bytes.NewReader(payload))}
			c := p.Tee(r, route)
			for {
				if _, err := r.Body.Read(buf); err != nil {
					break
				}
			}
			w := c.Observe(discard{http.Header{}})
			w.WriteHeader(http.StatusOK)
			w.Write(payload)
			c.Finish()
			c.Submit()
		}
	})
}

func BenchmarkDiff(b *testing.B) {
	rules := diff.Rules{Ignore: []string{"$.orders.*.customer.email"}, Presets: []string{"uuid", "timestamp"}, Unordered: []string{"$.orders.*.tags"}}
	comparer, err := rules.Compile()
	if err != nil {
		b.Fatal(err)
	}
	header := http.Header{"Content-Type": {"application/json"}}
	primary := diff.Response{Status: 200, Header: header, Body: orders(100, "open")}
	changed := diff.Response{Status: 200, Header: header, Body: orders(100, "closed")}
	spaced := primary
	spaced.Body = bytes.ReplaceAll(primary.Body, []byte(","), []byte(", ")) // equal content, other bytes
	for name, other := range map[string]diff.Response{"identical": primary, "equal": spaced, "different": changed} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(primary.Body)))
			for b.Loop() {
				if got := comparer.Compare(primary, other); got.Match != (name != "different") {
					b.Fatalf("got %+v", got)
				}
			}
		})
	}
}

func BenchmarkCassette(b *testing.B) {
	sanitizer, err := cassette.DefaultRedact().Compile()
	if err != nil {
		b.Fatal(err)
	}
	body := orders(50, "open")
	header := http.Header{"Content-Type": {"application/json"}, "Authorization": {"Bearer secret"}}
	for _, compress := range []bool{false, true} {
		b.Run(fmt.Sprintf("compress=%v", compress), func(b *testing.B) {
			w, err := cassette.NewWriter(io.Discard, time.Now())
			if err != nil {
				b.Fatal(err)
			}
			w.Compress = compress
			var written int64
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			for b.Loop() {
				f := &api.CassetteFrame{
					Request:  api.CassetteRequest{Method: "GET", URL: "/orders?token=x", Host: "example.com", Header: header},
					Response: api.CassetteResponse{Status: 200, Header: header, Body: body},
				}
				sanitizer.Sanitize(f)
				n, err := w.Write(f)
				if err != nil {
					b.Fatal(err)
				}
				written += int64(n)
			}
			b.ReportMetric(float64(written)/float64(b.N), "disk-B/op")
		})
	}
}
