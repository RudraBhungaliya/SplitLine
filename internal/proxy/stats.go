package proxy

import (
	"net/http"
	"sync/atomic"

	"github.com/RudraBhungaliya/SplitLine/internal/balancer"
)

// statusHungUp counts clients that left before the answer. nginx made this
// number common.
const statusHungUp = 499

// statusCounts counts answers by status code, which net/http keeps below 1000.
type statusCounts [1000]atomic.Int64

func (c *statusCounts) snapshot() map[int]int64 {
	counts := make(map[int]int64)
	for status := range c {
		if n := c[status].Load(); n > 0 {
			counts[status] = n
		}
	}
	return counts
}

// Stats is a snapshot of the traffic since the start.
type Stats struct {
	Upstreams []UpstreamStats // in the order of the configuration
	Rejected  map[int]int64   // requests without a route, by status
}

// UpstreamStats describes one upstream. Statuses counts what clients got.
// Targets also covers retries and shadow copies.
type UpstreamStats struct {
	Name     string
	Statuses map[int]int64
	Targets  []balancer.TargetStats
}

// Stats returns the current traffic counters and target states.
func (h *Handler) Stats() Stats {
	s := Stats{Rejected: h.rejected.snapshot()}
	t := h.table.Load()
	for _, u := range t.cfg.Upstreams {
		up := t.upstreams[u.Name]
		s.Upstreams = append(s.Upstreams, UpstreamStats{Name: u.Name, Statuses: up.statuses.snapshot(), Targets: up.targets.Stats()})
	}
	return s
}

// statusWriter remembers the status and size of what the client got.
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

// Unwrap lets http.ResponseController flush and hijack.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 && status >= 200 { // 1xx announces that more will follow
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

// result returns the final status. complete tells whether the handler returned
// normally.
func (w *statusWriter) result(complete bool) int {
	switch {
	case w.status != 0:
		return w.status
	case complete: // an upgrade takes over the connection and writes its own status
		return http.StatusSwitchingProtocols
	}
	return statusHungUp
}
