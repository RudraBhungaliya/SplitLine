package balancer

import (
	"testing"
	"time"
)

func TestHistogram(t *testing.T) {
	var h histogram
	if got := h.snapshot().Percentile(99); got != 0 {
		t.Errorf("empty: got %v", got)
	}
	for n := range 1000 {
		h.observe(time.Duration(n+1) * time.Millisecond)
	}
	before := h.snapshot()
	for p, exact := range map[float64]time.Duration{50: 500 * time.Millisecond, 95: 950 * time.Millisecond, 99: 990 * time.Millisecond} {
		if got := before.Percentile(p); got < exact || got > exact*119/100 {
			t.Errorf("p%v: got %v, want about %v", p, got, exact)
		}
	}
	// 100µs * 2^10 = 102.4ms
	if got := before.Cumulative()[0.1024]; got != 102 || before.Count() != 1000 || before.Sum != 500500*time.Millisecond {
		t.Errorf("got %d below 102.4ms, count %d, sum %v", got, before.Count(), before.Sum)
	}
	h.observe(0)
	h.observe(time.Hour)
	recent := h.snapshot().Since(before)
	if recent.Count() != 2 || recent.Percentile(50) != firstBound || recent.Percentile(99) < 100*time.Second {
		t.Errorf("got %d, %v, %v", recent.Count(), recent.Percentile(50), recent.Percentile(99))
	}
	if got := recent.Add(before); got != h.snapshot() {
		t.Error("Add does not undo Since")
	}
}
