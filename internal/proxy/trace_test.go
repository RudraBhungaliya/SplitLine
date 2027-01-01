package proxy

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestPrimaryAndShadowShareIDs(t *testing.T) {
	const parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	received := make(chan http.Header, 2)
	record := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { received <- r.Header })
	proxy := serve(t, New(t.Context(), fixed(shadowConfig(serve(t, record).URL, serve(t, record).URL))))
	for name, tc := range map[string]struct {
		sent []string
		kept bool
	}{
		"missing":  {nil, false},
		"valid":    {[]string{"abc-123"}, true},
		"empty":    {[]string{""}, false},
		"spaces":   {[]string{"a b"}, false},
		"too long": {[]string{strings.Repeat("x", 129)}, false},
		"two":      {[]string{"a", "b"}, false},
	} {
		req := newRequest(t, "GET", proxy.URL, nil)
		req.Header["X-Request-Id"] = tc.sent
		req.Header.Set("Traceparent", parent)
		do(t, req)
		var got [2]http.Header
		for i := range got {
			select {
			case got[i] = <-received:
			case <-time.After(5 * time.Second):
				t.Fatal("a request is missing")
			}
		}
		ids := got[0]["X-Request-Id"]
		if len(ids) != 1 || ids[0] == "" || (ids[0] == strings.Join(tc.sent, "")) != tc.kept || got[1].Get("X-Request-Id") != ids[0] {
			t.Errorf("%s: primary and shadow got %q and %q", name, ids, got[1]["X-Request-Id"])
		}
		if got[0].Get("Traceparent") != parent || got[1].Get("Traceparent") != parent {
			t.Errorf("%s: traceparent changed", name)
		}
	}
}

func TestTraceparentIsNotInvented(t *testing.T) {
	proxy := startProxy(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header["Traceparent"] != nil {
			w.WriteHeader(http.StatusTeapot)
		}
	})
	if got := status(t, "GET", proxy.URL, nil); got != 200 {
		t.Error("the upstream got a traceparent that the client did not send")
	}
}
