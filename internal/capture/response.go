package capture

import (
	"bytes"
	"maps"
	"net/http"
	"time"
)

// Response records an answer. It is a ResponseWriter that sends nothing; use
// Observe to record a response on its way to a client.
type Response struct {
	Status  int           // 0 until the final status is written
	Sent    http.Header   // as of the status
	Latency time.Duration // until the status, as a slow client delays the body
	Body    *bytes.Buffer // nil if empty
	Partial bool          // the body was too large and is not in Body

	memory  *Memory
	limit   int64
	started time.Time
	header  http.Header
}

// Response starts to record an answer and its latency. Bodies over limit bytes
// are not kept.
func (m *Memory) Response(limit int64) *Response {
	return &Response{memory: m, limit: limit, started: time.Now(), header: make(http.Header)}
}

// Release returns the memory of the body.
func (r *Response) Release() {
	r.memory.Free(r.Body)
	r.Body = nil
}

func (r *Response) Header() http.Header { return r.header }

func (r *Response) WriteHeader(status int) { r.recordHeader(status, r.header) }

func (r *Response) Write(p []byte) (int, error) {
	r.recordBody(p)
	return len(p), nil
}

func (r *Response) recordHeader(status int, header http.Header) {
	if r.Status != 0 || status < 200 { // 1xx announces that more will follow
		return
	}
	r.Status, r.Latency = status, time.Since(r.started)
	r.Sent = maps.Clone(header) // trailers are added to the original later
}

func (r *Response) recordBody(p []byte) {
	if r.Partial || len(p) == 0 {
		return
	}
	if r.Body == nil {
		r.Body = r.memory.get()
	}
	if int64(r.Body.Len()+len(p)) > r.limit || !r.memory.store(r.Body, p) {
		r.Partial = true
		r.Release()
	}
}

// Observe returns a writer that passes everything on to w and records it in r.
func (r *Response) Observe(w http.ResponseWriter) http.ResponseWriter {
	return &observer{ResponseWriter: w, record: r}
}

type observer struct {
	http.ResponseWriter
	record *Response
}

// Unwrap lets http.ResponseController flush through the observer.
func (o *observer) Unwrap() http.ResponseWriter { return o.ResponseWriter }

func (o *observer) WriteHeader(status int) {
	o.record.recordHeader(status, o.Header())
	o.ResponseWriter.WriteHeader(status)
}

func (o *observer) Write(p []byte) (int, error) {
	n, err := o.ResponseWriter.Write(p)
	o.record.recordBody(p[:n])
	return n, err
}
