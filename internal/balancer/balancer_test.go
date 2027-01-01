package balancer

import (
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

var twoTargets = config.Upstream{Name: "test", Targets: []string{"http://a", "http://b"}}

func pick(t *testing.T, b *Balancer, tried ...*Target) *Target {
	t.Helper()
	target, err := b.Pick(tried)
	if err != nil {
		t.Fatal(err)
	}
	return target
}

func expectUnavailable(t *testing.T, b *Balancer, tried ...*Target) {
	t.Helper()
	if target, err := b.Pick(tried); !errors.Is(err, ErrUnavailable) {
		t.Errorf("got %v, %v", target, err)
	}
}

func TestRoundRobin(t *testing.T) {
	b := New(twoTargets)
	var got string
	for range 4 {
		got += pick(t, b).URL.Host
	}
	if got != "abab" {
		t.Errorf("got %s", got)
	}
}

func TestPickSkipsTriedTargets(t *testing.T) {
	b := New(twoTargets)
	first := pick(t, b)
	second := pick(t, b, first)
	if first == second {
		t.Error("a tried target was picked again")
	}
	expectUnavailable(t, b, first, second)
}

func TestOpenCircuitSkipsTheTarget(t *testing.T) {
	for _, balance := range []string{config.RoundRobin, config.EWMA} {
		synctest.Test(t, func(t *testing.T) {
			u := twoTargets
			u.Balance = balance
			u.CircuitBreaker = &config.CircuitBreaker{Failures: 1, Cooldown: time.Second}
			b := New(u)
			broken := pick(t, b)
			broken.Done(0, false)
			for range 10 {
				target := pick(t, b)
				if target == broken {
					t.Fatalf("%s: picked a target with an open circuit", balance)
				}
				target.Done(time.Millisecond, true)
			}
			working := pick(t, b)
			working.Done(0, false)
			expectUnavailable(t, b)

			// After the cooldown each target gets exactly one probe.
			time.Sleep(time.Second)
			probes := []*Target{pick(t, b), pick(t, b)}
			expectUnavailable(t, b)
			if probes[0] == probes[1] {
				t.Errorf("%s: one target got both probes", balance)
			}
			probes[0].Done(0, true)
			if pick(t, b) != probes[0] {
				t.Errorf("%s: recovered target is not in use", balance)
			}
		})
	}
}

func TestConcurrentPicks(t *testing.T) {
	for _, balance := range []string{config.RoundRobin, config.EWMA} {
		u := twoTargets
		u.Balance = balance
		u.CircuitBreaker = &config.CircuitBreaker{Failures: 2, Cooldown: time.Microsecond}
		b := New(u)
		var wg sync.WaitGroup
		for worker := range 8 {
			wg.Go(func() {
				for n := range 500 {
					target, err := b.Pick(nil)
					if err != nil {
						continue // both circuits are open for a moment
					}
					if n%10 == 0 {
						target.Cancel()
					} else {
						target.Done(time.Duration(n), (n+worker)%3 != 0)
					}
				}
			})
		}
		wg.Wait()
		for _, target := range b.targets {
			if n := target.waiting.Load(); n != 0 {
				t.Errorf("%s: %d attempts were never released", balance, n)
			}
		}
	}
}
