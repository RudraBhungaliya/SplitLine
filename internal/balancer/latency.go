package balancer

import (
	"math"
	"sync"
	"time"
)

const (
	// decay is the time after which a measurement keeps 1/e of its weight.
	decay = 10 * time.Second
	// assumedLatency stands in for each request waiting on an unmeasured target,
	// so that a new target gets one trial request instead of a flood.
	assumedLatency = time.Second
	// failurePenalty is the least latency recorded for a failure. Without it, a
	// target that fails instantly would look like the fastest one.
	failurePenalty = time.Second
)

// latency is an exponentially weighted moving average of response times.
type latency struct {
	mu    sync.Mutex
	value float64 // nanoseconds
	at    time.Time
}

func (l *latency) observe(took time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.at.IsZero() {
		l.value = float64(took)
	} else {
		keep := l.weight(now)
		l.value = l.value*keep + float64(took)*(1-keep)
	}
	l.at = now
}

// cost estimates the wait for one more request behind those already waiting. An
// unused target gets cheaper over time, so a slow one is eventually retried.
func (l *latency) cost(waiting int64) float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.at.IsZero() {
		return float64(waiting) * float64(assumedLatency)
	}
	return l.value * l.weight(time.Now()) * float64(waiting+1)
}

func (l *latency) weight(now time.Time) float64 {
	return math.Exp(-float64(now.Sub(l.at)) / float64(decay))
}
