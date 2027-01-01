package circuit

import (
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func expect(t *testing.T, b *Breaker, want State) {
	t.Helper()
	if got := b.State(); got != want {
		t.Errorf("state is %v, want %v", got, want)
	}
}

func TestBreakerCycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := New(3, time.Second)
		b.Failure()
		b.Failure()
		b.Success() // only consecutive failures count
		b.Failure()
		if b.Failure() {
			t.Error("opened below the threshold")
		}
		expect(t, b, Closed)
		if !b.Failure() {
			t.Error("did not report opening")
		}
		expect(t, b, Open)
		if b.Allow() {
			t.Error("open breaker let a request through")
		}

		time.Sleep(time.Second)
		expect(t, b, HalfOpen)
		if !b.Allow() || b.Allow() {
			t.Error("half-open breaker must admit exactly one probe")
		}
		if b.Failure() {
			t.Error("a failed probe is not a new opening")
		}
		expect(t, b, Open)

		time.Sleep(time.Second)
		if !b.Allow() || !b.Success() {
			t.Error("a successful probe must close the breaker")
		}
		expect(t, b, Closed)
		if b.Failure() {
			t.Error("the failure count was not reset")
		}
	})
}

func TestLostProbeDoesNotBlockTheNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := New(1, time.Second)
		b.Failure()
		time.Sleep(time.Second)
		if !b.Allow() {
			t.Fatal("no probe admitted")
		}
		time.Sleep(time.Second) // the probe never reports back
		if !b.Allow() {
			t.Error("no second probe admitted")
		}
	})
}

func TestConcurrentUse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := New(10, time.Second)
		var opened, probes atomic.Int64
		each := func(f func()) {
			var wg sync.WaitGroup
			for range 100 {
				wg.Go(f)
			}
			wg.Wait()
		}
		each(func() {
			if b.Failure() {
				opened.Add(1)
			}
		})
		time.Sleep(time.Second)
		each(func() {
			if b.Allow() {
				probes.Add(1)
			}
		})
		if opened.Load() != 1 || probes.Load() != 1 {
			t.Errorf("opened %d times with %d probes, want 1 and 1", opened.Load(), probes.Load())
		}
	})
}
