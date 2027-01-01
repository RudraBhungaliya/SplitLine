package proxy

import (
	"crypto/rand"
	"net/http"
	"regexp"
)

const requestIDHeader = "X-Request-Id" // canonical form

var (
	validRequestID = regexp.MustCompile(`^[!-~]{1,128}$`)
	traceparent    = regexp.MustCompile(`^[0-9a-f]{2}-([0-9a-f]{32})-[0-9a-f]{16}-[0-9a-f]{2}`)
)

// identify gives r an X-Request-ID unless the client sent a usable one. The
// primary, the shadow copy and the logs then share it.
//
// A traceparent header is passed on, but never invented. It would have to say
// whether the trace is sampled, and so switch tracing off or force it in every
// service behind the proxy.
func identify(r *http.Request) {
	if ids := r.Header[requestIDHeader]; len(ids) != 1 || !validRequestID.MatchString(ids[0]) {
		r.Header[requestIDHeader] = []string{rand.Text()}
	}
}

// traceID returns the W3C trace ID of r, or "".
func traceID(r *http.Request) string {
	if m := traceparent.FindStringSubmatch(r.Header.Get("Traceparent")); m != nil {
		return m[1]
	}
	return ""
}
