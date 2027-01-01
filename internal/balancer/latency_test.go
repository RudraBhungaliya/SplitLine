package balancer

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

func newEWMA() *Balancer {
	u := twoTargets
	u.Balance = config.EWMA
	return New(u)
}

// share serves n sequential requests and returns how many went to target a.
func share(t *testing.T, b *Balancer, n int, result func(host string) (time.Duration, bool)) (a int) {
	t.Helper()
	for range n {
		target := pick(t, b)
		took, ok := result(target.URL.Host)
		time.Sleep(took)
		target.Done(took, ok)
		if target.URL.Host == "a" {
			a++
		}
	}
	return a
}

func TestEWMAPrefersTheFasterTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newEWMA()
		slow := map[string]time.Duration{"a": 100 * time.Millisecond, "b": 10 * time.Millisecond}
		if a := share(t, b, 100, func(h string) (time.Duration, bool) { return slow[h], true }); a == 0 || a > 10 {
			t.Errorf("slow target served %d of 100 requests", a)
		}
		// a recovers and b degrades: traffic must move over.
		slow["a"], slow["b"] = slow["b"], slow["a"]
		share(t, b, 1000, func(h string) (time.Duration, bool) { return slow[h], true })
		if a := share(t, b, 100, func(h string) (time.Duration, bool) { return slow[h], true }); a < 90 {
			t.Errorf("recovered target served %d of 100 requests", a)
		}
	})
}

func TestEWMADoesNotFavorFastFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := share(t, newEWMA(), 100, func(h string) (time.Duration, bool) {
			if h == "a" {
				return time.Millisecond, false
			}
			return 20 * time.Millisecond, true
		})
		if a > 10 {
			t.Errorf("failing target served %d of 100 requests", a)
		}
	})
}

func TestEWMASpreadsWaitingRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newEWMA()
		count := make(map[string]int)
		for range 10 { // none finishes, as if both targets were stalled
			count[pick(t, b).URL.Host]++
		}
		if count["a"] != 5 {
			t.Errorf("got %v", count)
		}
	})
}

func TestEWMATriesANewTargetOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newEWMA()
		warm := pick(t, b)
		warm.Done(10*time.Millisecond, true)
		trials := 0
		for range 10 {
			if target := pick(t, b); target == warm {
				target.Done(10*time.Millisecond, true)
			} else {
				trials++ // still waiting
			}
		}
		if trials != 1 {
			t.Errorf("unmeasured target got %d requests before its first response", trials)
		}
	})
}
