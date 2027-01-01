// Package metrics serves Prometheus metrics and health endpoints for operators.
package metrics

import (
	"io"
	"net/http"
	"strconv"

	"github.com/RudraBhungaliya/SplitLine/internal/circuit"
	"github.com/RudraBhungaliya/SplitLine/internal/proxy"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// NewHandler serves /metrics, /healthz and /readyz for p. ready reports whether
// new traffic is welcome. Failing upstreams do not count: if they did, one
// broken backend would take every instance of the proxy out of rotation.
func NewHandler(p *proxy.Handler, ready func() bool) http.Handler {
	registry := prometheus.NewRegistry()
	registry.MustRegister(collector{p}, collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready() {
			http.Error(w, "shutting down", http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "ok\n")
	})
	return mux
}

func desc(name, help string, labels ...string) *prometheus.Desc {
	return prometheus.NewDesc("splitline_"+name, help, labels, nil)
}

var (
	requests = desc("requests_total", "Client requests by upstream and status. 499 means that the client hung up; requests without a route have no upstream.", "upstream", "code")
	latency  = desc("upstream_latency_seconds", "Time until response headers or an error, for every attempt including retries and shadow copies.", "upstream", "target")
	open     = desc("circuit_open", "1 while a circuit breaker holds requests back from a target.", "upstream", "target")
	healthy  = desc("target_healthy", "0 while health checks of a target fail.", "upstream", "target")

	shadowRequests = desc("shadow_requests_total", "Shadow copies sent, by result: answered or failed.", "result")
	shadowDropped  = desc("shadow_dropped_total", "Shadow copies not sent, by reason.", "reason")
	shadowQueue    = desc("shadow_queue_length", "Shadow copies waiting for a worker.")
	shadowBuffered = desc("shadow_buffered_bytes", "Memory that bodies of shadow copies and their responses use.")
	diffs          = desc("diff_responses_total", "Shadow responses compared with the primary, by result: match or drift.", "result")

	cassetteBytes    = desc("cassette_written_bytes_total", "Bytes recorded to cassettes.")
	cassetteRequests = desc("cassette_requests_total", "Requests by recording result: written, dropped for lack of memory or disk speed, or skipped as too large or aborted.", "result")
)

// collector reads the proxy's own counters whenever Prometheus asks, so the
// request path does no extra work.
type collector struct{ proxy *proxy.Handler }

func (c collector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{requests, latency, open, healthy, shadowRequests, shadowDropped,
		shadowQueue, shadowBuffered, diffs, cassetteBytes, cassetteRequests} {
		ch <- d
	}
}

func (c collector) Collect(ch chan<- prometheus.Metric) {
	counter := func(d *prometheus.Desc, v int64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.CounterValue, float64(v), labels...)
	}
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	flag := func(d *prometheus.Desc, on bool, labels ...string) {
		if on {
			gauge(d, 1, labels...)
		} else {
			gauge(d, 0, labels...)
		}
	}

	stats := c.proxy.Stats()
	for status, n := range stats.Rejected {
		counter(requests, n, "", strconv.Itoa(status))
	}
	for _, u := range stats.Upstreams {
		for status, n := range u.Statuses {
			counter(requests, n, u.Name, strconv.Itoa(status))
		}
		for _, t := range u.Targets {
			ch <- prometheus.MustNewConstHistogram(latency, uint64(t.Latencies.Count()), t.Latencies.Sum.Seconds(),
				t.Latencies.Cumulative(), u.Name, t.URL)
			flag(open, t.Circuit != circuit.Closed, u.Name, t.URL)
			flag(healthy, t.Healthy, u.Name, t.URL)
		}
	}

	s := c.proxy.ShadowStats()
	counter(shadowRequests, s.Sent, "answered")
	counter(shadowRequests, s.Failed, "failed")
	counter(shadowDropped, s.QueueFull, "queue_full")
	counter(shadowDropped, s.MemoryFull, "memory_full")
	counter(shadowDropped, s.TooLarge, "too_large")
	counter(shadowDropped, s.Incomplete, "incomplete")
	gauge(shadowQueue, float64(s.Queued))
	gauge(shadowBuffered, float64(s.BufferedBytes))
	counter(diffs, s.Matched, "match")
	counter(diffs, s.Drifted, "drift")

	r := c.proxy.Recorded()
	counter(cassetteBytes, r.Bytes.Load())
	counter(cassetteRequests, r.Frames.Load(), "written")
	counter(cassetteRequests, r.Dropped.Load(), "dropped")
	counter(cassetteRequests, r.Skipped.Load(), "skipped")
}
