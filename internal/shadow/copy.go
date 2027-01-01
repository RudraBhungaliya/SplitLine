package shadow

import (
	"math/rand/v2"
	"net/http"
	"slices"

	"github.com/RudraBhungaliya/SplitLine/internal/capture"
	"github.com/RudraBhungaliya/SplitLine/internal/config"
	"github.com/RudraBhungaliya/SplitLine/internal/diff"
)

// Route is where and how the requests of one route are copied.
type Route struct {
	Name     string // for reports
	Rule     *config.Shadow
	Target   http.Handler
	Comparer *diff.Comparer
}

// Copy collects a request while the primary upstream reads its body. Its
// methods accept nil, which stands for a request that is not copied.
type Copy struct {
	pool    *Pool
	job     *job // nil once submitted
	body    *capture.Body
	primary *capture.Response // recorded by Observe
}

// selected reports whether rule applies to r, taking its random sample.
func selected(r *http.Request, rule *config.Shadow) bool {
	if r.Header.Get("Upgrade") != "" {
		return false // a WebSocket is a conversation, which a copy cannot hold
	}
	for name, value := range rule.MatchHeaders {
		if !slices.Contains(r.Header.Values(name), value) {
			return false
		}
	}
	return rand.Float64()*100 < rule.SamplePercent
}

// Tee prepares a copy of r, if the route's rule selects it. Reading r.Body then
// also records it. Call Submit when the primary is done with r.
func (p *Pool) Tee(r *http.Request, route *Route) *Copy {
	if !selected(r, route.Rule) {
		return nil
	}
	return &Copy{pool: p, body: p.memory.Request(r, route.Rule.MaxBodyBytes), job: &job{
		route: route,
		// Only what the copy needs: r itself would keep its connection's
		// buffers alive while queued.
		req: &http.Request{
			Method: r.Method, URL: r.URL, Header: r.Header, Host: r.Host,
			Proto: r.Proto, ProtoMajor: r.ProtoMajor, ProtoMinor: r.ProtoMinor,
			RemoteAddr: r.RemoteAddr, TLS: r.TLS, RequestURI: r.RequestURI,
		},
	}}
}

// Observe returns a writer that records the primary response on its way to w.
func (c *Copy) Observe(w http.ResponseWriter) http.ResponseWriter {
	if c == nil {
		return w
	}
	c.primary = c.pool.memory.Response(c.job.route.Rule.MaxBodyBytes)
	return c.primary.Observe(w)
}

// Finish marks the observed response as complete. Without it, the copy is still
// sent, but not compared.
func (c *Copy) Finish() {
	if c != nil && c.primary.Status != 0 {
		c.job.primary, c.primary = c.primary, nil
	}
}

// Submit queues the copy without blocking. A request whose body was not read to
// the end is not sent, because the shadow would see different data.
func (c *Copy) Submit() {
	if c == nil || c.job == nil {
		return
	}
	if c.primary != nil {
		c.primary.Release() // never finished
	}
	j := c.job
	c.job = nil
	body, outcome := c.body.Take()
	j.body = body
	switch outcome {
	case capture.Complete:
		c.pool.submit(j)
		return
	case capture.TooLarge:
		c.pool.tooLarge.Add(1)
	case capture.MemoryFull:
		c.pool.memoryFull.Add(1)
	case capture.Incomplete:
		c.pool.incomplete.Add(1)
	}
	c.pool.release(j)
}
