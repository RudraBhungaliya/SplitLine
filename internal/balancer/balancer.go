// Package balancer chooses which target of an upstream serves a request.
package balancer

import (
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"sync/atomic"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/circuit"
	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

// ErrUnavailable means that no target may receive a request right now.
var ErrUnavailable = errors.New("no target is available")

// Balancer spreads requests over the targets of one upstream. It is safe for
// concurrent use.
type Balancer struct {
	targets []*Target
	ewma    bool
	next    atomic.Uint64
}

// Target is one backend server.
type Target struct {
	URL     *url.URL
	waiting atomic.Int64 // attempts without response headers yet
	latency latency
	history histogram
	breaker *circuit.Breaker // nil if not configured
	down    atomic.Bool      // set by health checks
}

// New returns a balancer for u, which must be valid.
func New(u config.Upstream) *Balancer {
	b := &Balancer{ewma: u.Balance == config.EWMA}
	for _, target := range u.Targets {
		parsed, _ := url.Parse(target) // config.Validate has already parsed it
		t := &Target{URL: parsed}
		if cb := u.CircuitBreaker; cb != nil {
			t.breaker = circuit.New(cb.Failures, cb.Cooldown)
		}
		b.targets = append(b.targets, t)
	}
	return b
}

// Pick chooses a target that is not in tried. Every picked target must be
// released with Done or Cancel.
func (b *Balancer) Pick(tried []*Target) (*Target, error) {
	for {
		t := b.best(tried)
		if t == nil {
			return nil, ErrUnavailable
		}
		// Allow fails only if another request just claimed the probe. The
		// target is then unavailable, so the next round skips it.
		if t.breaker == nil || t.breaker.Allow() {
			t.waiting.Add(1)
			return t, nil
		}
	}
}

func (b *Balancer) best(tried []*Target) *Target {
	var best *Target
	var bestCost float64
	// Starting at the next target in turn also breaks ties between equal costs.
	start := b.next.Add(1) - 1
	for i := range uint64(len(b.targets)) {
		t := b.targets[(start+i)%uint64(len(b.targets))]
		if !t.available() || slices.Contains(tried, t) {
			continue
		}
		if !b.ewma {
			return t
		}
		if cost := t.latency.cost(t.waiting.Load()); best == nil || cost < bestCost {
			best, bestCost = t, cost
		}
	}
	return best
}

func (t *Target) available() bool {
	return !t.down.Load() && (t.breaker == nil || t.breaker.State() != circuit.Open)
}

// Done releases a target after an attempt that took the given time to produce
// response headers or an error.
func (t *Target) Done(took time.Duration, ok bool) {
	t.waiting.Add(-1)
	t.history.observe(took)
	if !ok {
		took = max(took, failurePenalty)
	}
	t.latency.observe(took)
	switch {
	case t.breaker == nil:
	case ok && t.breaker.Success():
		slog.Info("circuit closed, target is back in use", "target", t.URL.Host)
	case !ok && t.breaker.Failure():
		slog.Warn("circuit opened, target is skipped", "target", t.URL.Host)
	}
}

// Cancel releases a target whose attempt says nothing about its health, such as
// one that the client abandoned.
func (t *Target) Cancel() { t.waiting.Add(-1) }

// TargetStats describes a target at one moment.
type TargetStats struct {
	URL       string
	Healthy   bool          // according to health checks, if there are any
	Circuit   circuit.State // Closed without a circuit breaker
	Latencies Latencies     // of all attempts until response headers or an error
}

// Stats returns the state of every target in the order of the configuration.
func (b *Balancer) Stats() []TargetStats {
	stats := make([]TargetStats, len(b.targets))
	for i, t := range b.targets {
		stats[i] = TargetStats{URL: t.URL.String(), Healthy: !t.down.Load(), Latencies: t.history.snapshot()}
		if t.breaker != nil {
			stats[i].Circuit = t.breaker.State()
		}
	}
	return stats
}
