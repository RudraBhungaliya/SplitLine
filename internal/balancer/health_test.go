package balancer

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

var everySecond = config.HealthCheck{Path: "/healthz?full=1", Interval: time.Second, Timeout: 100 * time.Millisecond}

func TestHealthChecks(t *testing.T) {
	hang := func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	answer := func(status int) roundTripFunc {
		return func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: http.NoBody}, nil
		}
	}
	for name, broken := range map[string]roundTripFunc{
		"error":    func(*http.Request) (*http.Response, error) { return nil, errors.New("refused") },
		"timeout":  hang,
		"500":      answer(500),
		"redirect": answer(302),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var aIsBroken atomic.Bool
				aIsBroken.Store(true)
				b := New(config.Upstream{Targets: []string{"http://a/base", "http://b/base"}})
				b.StartHealthChecks(ctx, everySecond, roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if got := r.URL.RequestURI(); got != "/healthz?full=1" {
						t.Errorf("checked %s", got)
					}
					if r.URL.Host == "a" && aIsBroken.Load() {
						return broken(r)
					}
					return answer(204)(r)
				}))
				a := b.targets[0]

				time.Sleep(500 * time.Millisecond)
				if !a.available() {
					t.Error("one failed check must not remove a target")
				}
				time.Sleep(time.Second)
				if a.available() || !b.targets[1].available() {
					t.Error("only the broken target must be removed")
				}
				for range 4 {
					if pick(t, b) == a {
						t.Error("picked an unhealthy target")
					}
				}
				aIsBroken.Store(false)
				time.Sleep(time.Second)
				if !a.available() {
					t.Error("recovered target is not back")
				}
			})
		})
	}
}

// synctest fails this test if a checker goroutine survives the cancellation.
func TestHealthChecksStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		b := New(twoTargets)
		b.StartHealthChecks(ctx, everySecond, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}))
		time.Sleep(time.Second) // the second check is now in progress
		cancel()
		synctest.Wait()
		for _, target := range b.targets {
			if !target.available() {
				t.Error("an interrupted check counted as a failure")
			}
		}
	})
}
