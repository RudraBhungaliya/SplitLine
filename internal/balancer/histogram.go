package balancer

import (
	"math"
	"sync/atomic"
	"time"
)

const (
	// Bucket i counts latencies up to firstBound * 2^(i/perDoubling), which
	// keeps percentiles within 19% from 100µs to 105s.
	firstBound  = 100 * time.Microsecond
	perDoubling = 4
	doublings   = 20
	buckets     = doublings*perDoubling + 2 // the last one has no upper bound
)

// histogram counts latencies without locking.
type histogram struct {
	counts [buckets]atomic.Int64
	sum    atomic.Int64 // nanoseconds
}

func (h *histogram) observe(d time.Duration) {
	i := 0
	if d > firstBound {
		i = min(int(math.Ceil(perDoubling*math.Log2(float64(d)/float64(firstBound)))), buckets-1)
	}
	h.counts[i].Add(1)
	h.sum.Add(int64(d))
}

func (h *histogram) snapshot() (l Latencies) {
	for i := range h.counts {
		l.counts[i] = h.counts[i].Load()
	}
	l.Sum = time.Duration(h.sum.Load())
	return l
}

// Latencies is the distribution of response times at one moment.
type Latencies struct {
	Sum    time.Duration
	counts [buckets]int64
}

// Count returns the number of measurements.
func (l Latencies) Count() (n int64) {
	for _, c := range l.counts {
		n += c
	}
	return n
}

// Add returns the distribution of l and other together.
func (l Latencies) Add(other Latencies) Latencies {
	l.Sum += other.Sum
	for i, c := range other.counts {
		l.counts[i] += c
	}
	return l
}

// Since returns what was measured after earlier, a snapshot of the same target.
func (l Latencies) Since(earlier Latencies) Latencies {
	l.Sum -= earlier.Sum
	for i, c := range earlier.counts {
		l.counts[i] -= c
	}
	return l
}

// Percentile returns an upper bound for the fastest p percent, or 0 without
// measurements.
func (l Latencies) Percentile(p float64) time.Duration {
	rank := int64(math.Ceil(p / 100 * float64(l.Count())))
	if rank <= 0 {
		return 0
	}
	i := 0
	for ; i < buckets-2; i++ {
		if rank -= l.counts[i]; rank <= 0 {
			break
		}
	}
	return time.Duration(float64(firstBound) * math.Pow(2, float64(i)/perDoubling))
}

// Cumulative returns how many measurements are at most as long as each bound, in
// seconds. It merges buckets, so that an export stays small.
func (l Latencies) Cumulative() map[float64]uint64 {
	total, result := int64(0), make(map[float64]uint64, doublings+1)
	for i, c := range l.counts[:buckets-1] {
		total += c
		if i%perDoubling == 0 {
			result[(firstBound << (i / perDoubling)).Seconds()] = uint64(total)
		}
	}
	return result
}
