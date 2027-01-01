package shadow

import (
	"bytes"
	"compress/gzip"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/diff"
)

// response records an answer for the comparison. It is the ResponseWriter of a
// shadow copy, and is fed by observer for the primary.
type response struct {
	pool    *Pool
	limit   int64
	started time.Time

	header  http.Header
	status  int // 0 until the final status is written
	sent    http.Header
	latency time.Duration // until the status, as a slow client delays the body
	body    *bytes.Buffer // nil without a body
	partial bool          // the body was too large to keep
	err     error
}

func (p *Pool) newResponse(limit int64) *response {
	return &response{pool: p, limit: limit, started: time.Now(), header: make(http.Header)}
}

func (w *response) Header() http.Header { return w.header }

func (w *response) WriteHeader(status int) { w.recordHeader(status, w.header) }

func (w *response) Write(p []byte) (int, error) {
	w.recordBody(p)
	return len(p), nil
}

// ProxyError receives the error when the target did not respond at all.
func (w *response) ProxyError(err error) { w.err = err }

func (w *response) recordHeader(status int, header http.Header) {
	if w.status != 0 || status < 200 { // 1xx announces that more will follow
		return
	}
	w.status, w.latency = status, time.Since(w.started)
	w.sent = maps.Clone(header) // trailers are added to the original later
}

func (w *response) recordBody(p []byte) {
	if w.partial || len(p) == 0 {
		return
	}
	if w.body == nil {
		w.body = w.pool.buffers.Get().(*bytes.Buffer)
	}
	if int64(w.body.Len()+len(p)) > w.limit || !w.pool.store(w.body, p) {
		w.partial = true
		w.release()
	}
}

func (w *response) release() {
	w.pool.free(w.body)
	w.body = nil
}

// forDiff returns the recorded answer with its body decompressed.
func (w *response) forDiff() diff.Response {
	r := diff.Response{Status: w.status, Header: w.sent, Latency: w.latency, BodyUnknown: w.partial}
	if w.body == nil {
		return r
	}
	switch strings.ToLower(w.sent.Get("Content-Encoding")) {
	case "", "identity":
		r.Body = w.body.Bytes()
	case "gzip":
		// Equal content may be compressed into different bytes.
		gz, err := gzip.NewReader(bytes.NewReader(w.body.Bytes()))
		if err == nil {
			r.Body, err = io.ReadAll(io.LimitReader(gz, w.limit+1))
		}
		r.BodyUnknown = err != nil || int64(len(r.Body)) > w.limit
	default:
		r.BodyUnknown = true
	}
	return r
}

// observer passes the primary response on to the client and records it.
type observer struct {
	http.ResponseWriter
	record *response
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
