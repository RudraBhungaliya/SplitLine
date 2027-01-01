// Package shadow sends copies of live requests to a second upstream without
// ever making the primary request wait.
package shadow

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

// Pool is a fixed set of workers behind a bounded queue.
type Pool struct {
	cfg   config.Shadowing
	queue chan *job

	buffers sync.Pool // of *bytes.Buffer

	buffered atomic.Int64 // body bytes held by all copies

	sent, failed, queueFull, memoryFull, tooLarge, incomplete atomic.Int64
	matched, drifted                                          atomic.Int64

	drift   drift
	running sync.WaitGroup
}

// maxPooledBuffer keeps one large upload from pinning its memory in the pool.
const maxPooledBuffer = 64 << 10

// Stats counts what happened to the copies since the start.
type Stats struct {
	Sent       int64 // answered, with any status
	Failed     int64 // no complete response
	QueueFull  int64 // dropped because the workers could not keep up
	MemoryFull int64 // dropped because all copies together exceeded max_memory_bytes
	TooLarge   int64 // skipped for exceeding max_body_bytes
	Incomplete int64 // skipped because the primary did not read the whole body

	Matched int64 // compared with the primary response and equal under the rules
	Drifted int64 // compared and different

	BufferedBytes int64 // request and response bodies held right now
}

// job is one request copy that is ready to send.
type job struct {
	route   *Route
	req     *http.Request
	body    *bytes.Buffer // nil without a body
	primary *response     // nil if the primary response was not recorded completely
}

// NewPool starts the workers, which run until ctx is done. Copies still queued
// then are discarded.
func NewPool(ctx context.Context, cfg config.Shadowing) *Pool {
	p := &Pool{cfg: cfg, queue: make(chan *job, cfg.Queue)}
	p.buffers.New = func() any { return new(bytes.Buffer) }
	for range cfg.Workers {
		p.running.Go(func() { p.work(ctx) })
	}
	p.running.Go(func() { p.drift.report(ctx) })
	return p
}

// Wait returns once everything has stopped after the end of NewPool's ctx.
func (p *Pool) Wait() { p.running.Wait() }

// Stats returns the current counts.
func (p *Pool) Stats() Stats {
	return Stats{
		Sent:       p.sent.Load(),
		Failed:     p.failed.Load(),
		QueueFull:  p.queueFull.Load(),
		MemoryFull: p.memoryFull.Load(),
		TooLarge:   p.tooLarge.Load(),
		Incomplete: p.incomplete.Load(),

		Matched: p.matched.Load(),
		Drifted: p.drifted.Load(),

		BufferedBytes: p.buffered.Load(),
	}
}

// store appends data to b unless that exceeds the memory limit.
func (p *Pool) store(b *bytes.Buffer, data []byte) bool {
	if p.buffered.Add(int64(len(data))) > p.cfg.MaxMemory {
		p.buffered.Add(-int64(len(data)))
		return false
	}
	b.Write(data)
	return true
}

// free returns a buffer that store filled. nil is allowed.
func (p *Pool) free(b *bytes.Buffer) {
	if b == nil {
		return
	}
	p.buffered.Add(-int64(b.Len()))
	if b.Cap() <= maxPooledBuffer {
		b.Reset()
		p.buffers.Put(b)
	}
}

// release returns the memory of a finished or dropped job.
func (p *Pool) release(j *job) {
	p.free(j.body)
	j.body = nil
	if j.primary != nil {
		j.primary.release()
	}
}

// submit queues j. If the queue is full, it drops either j or the oldest queued
// copy. It never blocks.
func (p *Pool) submit(j *job) {
	for {
		select {
		case p.queue <- j:
			return
		default:
		}
		if p.cfg.Drop == config.DropNewest {
			p.queueFull.Add(1)
			p.release(j)
			return
		}
		select {
		case oldest := <-p.queue:
			p.queueFull.Add(1)
			p.release(oldest)
		default: // a worker just made room
		}
	}
}

func (p *Pool) work(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-p.queue:
			w := p.newResponse(j.route.Rule.MaxBodyBytes)
			if p.send(ctx, j, w) {
				p.compare(j, w)
				p.sent.Add(1)
			} else {
				p.failed.Add(1)
			}
			w.release()
			p.release(j)
		}
	}
}

// send reports whether the target answered completely.
func (p *Pool) send(ctx context.Context, j *job, w *response) (ok bool) {
	ctx, cancel := context.WithTimeout(ctx, p.cfg.Timeout)
	defer cancel()
	// httputil.ReverseProxy reports a response that breaks off midway by
	// panicking, but only if it believes that it runs inside a server.
	ctx = context.WithValue(ctx, http.ServerContextKey, &http.Server{})

	req := j.req.WithContext(ctx)
	if j.body != nil {
		body := &sharedBody{data: bytes.NewReader(j.body.Bytes())}
		defer body.Close()
		req.Body, req.ContentLength = body, int64(j.body.Len())
	}

	if len(j.route.Rule.SetHeaders) > 0 {
		req.Header = req.Header.Clone() // the original belongs to the primary
		for name, value := range j.route.Rule.SetHeaders {
			req.Header.Set(name, value)
		}
	}

	defer func() {
		// A panic here would take down the whole process, primary traffic
		// included.
		if v := recover(); v != nil {
			ok = false
			if v != http.ErrAbortHandler {
				slog.Error("panic while sending a shadow request", "panic", v)
			}
		}
	}()
	j.route.Target.ServeHTTP(w, req)
	return w.err == nil
}

// sharedBody guards a buffer that is reused later: after Close returns, no read
// touches it, even from a transport goroutine that outlives the request.
type sharedBody struct {
	mu   sync.Mutex
	data *bytes.Reader // nil when closed
}

func (b *sharedBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.data == nil {
		return 0, http.ErrBodyReadAfterClose
	}
	return b.data.Read(p)
}

func (b *sharedBody) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = nil
	return nil
}
