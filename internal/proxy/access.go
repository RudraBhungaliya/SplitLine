package proxy

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/cassette"
	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

// logAccess writes one line for a finished request. Server errors are never
// left out by sampling.
//
// shortcut: the line is written before the response ends, so a blocked log
// output delays clients; write in the background if that happens in practice.
func logAccess(cfg *config.Logging, r *http.Request, answer *statusWriter, upstream string, complete bool, took time.Duration) {
	status := answer.result(complete)
	if !cfg.Access || (status < 500 && rand.Float64()*100 >= cfg.SamplePercent) {
		return
	}
	attrs := []slog.Attr{
		slog.String("method", r.Method),
		slog.String("host", r.Host),
		slog.String("path", r.URL.Path), // the query may hold secrets
		slog.String("protocol", r.Proto),
		slog.Int("status", status),
		slog.Int64("bytes", answer.bytes),
		slog.Float64("duration_ms", float64(took.Microseconds())/1000),
		slog.String("client", r.RemoteAddr),
		slog.String("upstream", upstream),
		slog.String("request_id", r.Header.Get(requestIDHeader)),
	}
	if id := traceID(r); id != "" {
		attrs = append(attrs, slog.String("trace_id", id))
	}
	if !complete {
		attrs = append(attrs, slog.Bool("aborted", true))
	}
	var headers []any
	for _, name := range cfg.Headers {
		if values := r.Header.Values(name); len(values) > 0 {
			value := strings.Join(values, ", ")
			if slices.ContainsFunc(cfg.RedactHeaders, func(s string) bool { return strings.EqualFold(s, name) }) {
				value = cassette.Redacted
			}
			headers = append(headers, slog.String(name, value))
		}
	}
	if headers != nil {
		attrs = append(attrs, slog.Group("headers", headers...))
	}
	slog.LogAttrs(context.Background(), slog.LevelInfo, "request", attrs...)
}
