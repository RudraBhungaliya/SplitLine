// Package balancer chooses which target of an upstream serves a request.
package balancer

import (
	"errors"
	"net/url"
	"slices"
	"sync/atomic"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

// ErrUnavailable means that no target may receive a request right now.
var ErrUnavailable = errors.New("no target is available")

// Balancer spreads requests over the targets of one upstream. It is safe for
// concurrent use.
type Balancer struct {
	targets []*Target
	next    atomic.Uint64
}

// Target is one backend server.
type Target struct {
	URL *url.URL
}

// New returns a balancer for u, which must be valid.
func New(u config.Upstream) *Balancer {
	b := &Balancer{}
	for _, target := range u.Targets {
		parsed, _ := url.Parse(target) // config.Validate has already parsed it
		b.targets = append(b.targets, &Target{URL: parsed})
	}
	return b
}

// Pick chooses a target that is not in tried.
func (b *Balancer) Pick(tried []*Target) (*Target, error) {
	start := b.next.Add(1) - 1
	for i := range uint64(len(b.targets)) {
		t := b.targets[(start+i)%uint64(len(b.targets))]
		if !slices.Contains(tried, t) {
			return t, nil
		}
	}
	return nil, ErrUnavailable
}
