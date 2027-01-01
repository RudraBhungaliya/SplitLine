package proxy

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// discard is a ResponseWriter that, unlike a recorder, does not buffer.
type discard struct{ header http.Header }

func (d discard) Header() http.Header         { return d.header }
func (d discard) Write(p []byte) (int, error) { return len(p), nil }
func (d discard) WriteHeader(int)             {}

// BenchmarkForward measures the proxy's own cost per request, without network.
func BenchmarkForward(b *testing.B) {
	payload := bytes.Repeat([]byte("x"), 64<<10)
	upstream := newUpstream(b.Context(), testConfig("http://upstream").Upstreams[0],
		roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        http.Header{},
				ContentLength: int64(len(payload)),
				// Hides WriterTo, as a real network body has none.
				Body: io.NopCloser(io.MultiReader(bytes.NewReader(payload))),
			}, nil
		}))
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			upstream.ServeHTTP(discard{http.Header{}}, httptest.NewRequest("GET", "/", nil))
		}
	})
}
