package balancer

import (
	"errors"
	"testing"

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
