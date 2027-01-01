// Package circuit implements a lock-free circuit breaker.
package circuit

import (
	"sync/atomic"
	"time"
)

// State is the condition of a Breaker.
type State int

const (
	Closed   State = iota // requests flow
	Open                  // requests are refused
	HalfOpen              // the next request is let through as a probe
)

func (s State) String() string { return [...]string{"closed", "open", "half-open"}[s] }

// Breaker opens after a number of consecutive failures. When the cooldown ends
// it admits one probe: success closes it, failure opens it again. It is safe
// for concurrent use.
type Breaker struct {
	threshold int64
	cooldown  time.Duration
	created   time.Time // base for the monotonic clock

	failures  atomic.Int64 // consecutive
	openUntil atomic.Int64 // nanoseconds since created; 0 means closed
}

// New returns a closed breaker. Both arguments must be positive.
func New(failures int, cooldown time.Duration) *Breaker {
	return &Breaker{threshold: int64(failures), cooldown: cooldown, created: time.Now()}
}

func (b *Breaker) now() int64 { return int64(time.Since(b.created)) }

// State returns the current state without claiming the probe.
func (b *Breaker) State() State {
	switch until := b.openUntil.Load(); {
	case until == 0:
		return Closed
	case b.now() < until:
		return Open
	default:
		return HalfOpen
	}
}

// Allow reports whether a request may proceed. In the half-open state only one
// caller gets true. Claiming the probe starts a new cooldown, so a probe whose
// result never arrives delays the next one but cannot block it.
func (b *Breaker) Allow() bool {
	until := b.openUntil.Load()
	if until == 0 {
		return true
	}
	now := b.now()
	return now >= until && b.openUntil.CompareAndSwap(until, now+int64(b.cooldown))
}

// Success records a working request and reports whether it closed the breaker.
// A late success from before the breaker opened counts too: it is equally good
// evidence that the target responds.
func (b *Breaker) Success() (closed bool) {
	// Loading first keeps the usual case from contending on a shared write.
	if b.failures.Load() != 0 {
		b.failures.Store(0)
	}
	return b.openUntil.Load() != 0 && b.openUntil.Swap(0) != 0
}

// Failure records a failed request and reports whether it opened a closed
// breaker.
func (b *Breaker) Failure() (opened bool) {
	return b.failures.Add(1) >= b.threshold && b.openUntil.Swap(b.now()+int64(b.cooldown)) == 0
}
