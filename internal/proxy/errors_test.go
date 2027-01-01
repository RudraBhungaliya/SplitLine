package proxy

import (
	"io"
	"net/http"
	"testing"
	"time"
)

func TestUpstreamDown(t *testing.T) {
	dead := serve(t, http.NotFoundHandler())
	dead.Close()
	proxy := serve(t, New(t.Context(), fixed(testConfig(dead.URL))))
	if res, _ := do(t, newRequest(t, "GET", proxy.URL, nil)); res.StatusCode != http.StatusBadGateway {
		t.Errorf("got %d", res.StatusCode)
	}
}

// hang never responds, until the proxy gives up on it.
func hang(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

func TestResponseHeaderTimeout(t *testing.T) {
	cfg := testConfig(serve(t, http.HandlerFunc(hang)).URL)
	cfg.Timeouts.ResponseHeader = 50 * time.Millisecond
	proxy := serve(t, New(t.Context(), fixed(cfg)))
	if res, _ := do(t, newRequest(t, "GET", proxy.URL, nil)); res.StatusCode != http.StatusGatewayTimeout {
		t.Errorf("got %d", res.StatusCode)
	}
}

func TestRouteTimeout(t *testing.T) {
	cfg := testConfig(serve(t, http.HandlerFunc(hang)).URL)
	cfg.Routes[0].Timeout = 50 * time.Millisecond
	proxy := serve(t, New(t.Context(), fixed(cfg)))
	if res, _ := do(t, newRequest(t, "GET", proxy.URL, nil)); res.StatusCode != http.StatusGatewayTimeout {
		t.Errorf("got %d", res.StatusCode)
	}
}

// Once the status is sent, the only honest signal left is a broken connection:
// a clean end would make a truncated body look complete.
func TestRouteTimeoutDuringBodyAbortsTheResponse(t *testing.T) {
	cfg := testConfig(serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "partial")
		http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})).URL)
	cfg.Routes[0].Timeout = 200 * time.Millisecond
	proxy := serve(t, New(t.Context(), fixed(cfg)))
	res, err := http.DefaultClient.Do(newRequest(t, "GET", proxy.URL, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if body, err := io.ReadAll(res.Body); err == nil {
		t.Errorf("truncated body %q ended cleanly", body)
	}
}
