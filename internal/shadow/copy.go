package shadow

import (
	"bytes"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
	"github.com/RudraBhungaliya/SplitLine/internal/diff"
)

// Copy collects a request while the primary upstream reads its body.
type Copy struct {
	pool  *Pool
	limit int64 // body bytes

	mu       sync.Mutex // the transport may still read the body during Submit
	job      *job       // nil once submitted or given up
	complete bool       // the whole body was seen

	primary *response // recorded by Observe
}

// Route is where and how the requests of one route are copied.
type Route struct {
	Name     string // for reports
	Rule     *config.Shadow
	Target   http.Handler
	Comparer *diff.Comparer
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

// Tee prepares a copy of r, if the route's rule selects it. It replaces r.Body, so that reading the
// body also records it. Call Submit when the primary is done with r. The result
// is nil, which Submit accepts, if the request is not copied.
func (p *Pool) Tee(r *http.Request, route *Route) *Copy {
	rule := route.Rule
	if !selected(r, rule) {
		return nil
	}
	if r.ContentLength > rule.MaxBodyBytes {
		p.tooLarge.Add(1)
		return nil
	}
	c := &Copy{pool: p, limit: rule.MaxBodyBytes, job: &job{
		route: route,
		// Only what the copy needs: r itself would keep its connection's
		// buffers alive while queued.
		req: &http.Request{
			Method: r.Method, URL: r.URL, Header: r.Header, Host: r.Host,
			Proto: r.Proto, ProtoMajor: r.ProtoMajor, ProtoMinor: r.ProtoMinor,
			RemoteAddr: r.RemoteAddr, TLS: r.TLS, RequestURI: r.RequestURI,
		},
	}}
	if r.ContentLength == 0 || r.Body == nil || r.Body == http.NoBody {
		c.complete = true
		return c
	}
	c.job.body = p.buffers.Get().(*bytes.Buffer)
	r.Body = &tee{ReadCloser: r.Body, copy: c, size: r.ContentLength}
	return c
}

// tee is a request body that records what is read from it.
type tee struct {
	io.ReadCloser
	copy *Copy
	size int64 // -1 if unknown
}

func (t *tee) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	t.copy.record(p[:n], err == io.EOF, t.size)
	return n, err
}

func (c *Copy) record(p []byte, eof bool, size int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.job == nil {
		return
	}
	if int64(c.job.body.Len()+len(p)) > c.limit {
		c.pool.tooLarge.Add(1)
		c.giveUp()
		return
	}
	if !c.pool.store(c.job.body, p) {
		c.pool.memoryFull.Add(1)
		c.giveUp()
		return
	}
	// A reader that knows the size may stop there without reading up to EOF.
	c.complete = eof || int64(c.job.body.Len()) == size
}

func (c *Copy) giveUp() {
	c.pool.release(c.job)
	c.job = nil
}

// Observe returns a writer that records the primary response on its way to w.
func (c *Copy) Observe(w http.ResponseWriter) http.ResponseWriter {
	if c == nil {
		return w
	}
	c.primary = c.pool.newResponse(c.limit)
	return &observer{ResponseWriter: w, record: c.primary}
}

// Finish marks the observed response as complete. Without it, the copy is still
// sent, but not compared.
func (c *Copy) Finish() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.job != nil && c.primary.status != 0 {
		c.job.primary, c.primary = c.primary, nil
	}
}

// Submit queues the copy without blocking. A request whose body was not read to
// the end is not sent, because the shadow would see different data.
func (c *Copy) Submit() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.primary != nil {
		c.primary.release() // never finished, or the copy was given up
		c.primary = nil
	}
	if c.job == nil {
		return
	}
	if !c.complete {
		c.pool.incomplete.Add(1)
		c.giveUp()
		return
	}
	c.pool.submit(c.job)
	c.job = nil
}
