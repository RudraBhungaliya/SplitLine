package shadow

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

// BenchmarkTee measures what shadowing adds to a primary request. Nothing takes
// copies off the queue, so this is also the cost during a staging outage.
func BenchmarkTee(b *testing.B) {
	payload := bytes.Repeat([]byte("x"), 16<<10)
	p := NewPool(b.Context(), config.Shadowing{Queue: 1, Drop: config.DropNewest, MaxMemory: 64 << 20})
	rule := &config.Shadow{SamplePercent: 100, MaxBodyBytes: 1 << 20}
	target := http.NotFoundHandler()
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	b.RunParallel(func(pb *testing.PB) {
		buf := make([]byte, 32<<10)
		for pb.Next() {
			r := &http.Request{Method: "POST", ContentLength: int64(len(payload)), Body: io.NopCloser(bytes.NewReader(payload))}
			c := p.Tee(r, rule, target)
			for {
				if _, err := r.Body.Read(buf); err != nil {
					break
				}
			}
			c.Submit()
		}
	})
}
