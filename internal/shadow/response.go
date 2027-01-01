package shadow

import (
	"bytes"
	"compress/gzip"
	"io"
	"strings"

	"github.com/RudraBhungaliya/SplitLine/internal/capture"
	"github.com/RudraBhungaliya/SplitLine/internal/diff"
)

// response is the ResponseWriter of a shadow copy.
type response struct {
	*capture.Response
	err error
}

// ProxyError receives the error when the target did not respond at all.
func (w *response) ProxyError(err error) { w.err = err }

// forDiff returns a recorded answer with its body decompressed.
func forDiff(w *capture.Response, limit int64) diff.Response {
	r := diff.Response{Status: w.Status, Header: w.Sent, Latency: w.Latency, BodyUnknown: w.Partial}
	if w.Body == nil {
		return r
	}
	switch strings.ToLower(w.Sent.Get("Content-Encoding")) {
	case "", "identity":
		r.Body = w.Body.Bytes()
	case "gzip":
		// Equal content may be compressed into different bytes.
		gz, err := gzip.NewReader(bytes.NewReader(w.Body.Bytes()))
		if err == nil {
			r.Body, err = io.ReadAll(io.LimitReader(gz, limit+1))
		}
		r.BodyUnknown = err != nil || int64(len(r.Body)) > limit
	default:
		r.BodyUnknown = true
	}
	return r
}
