package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

type lockedBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}

// accessLog returns the access log lines that run causes.
func accessLog(t *testing.T, run func()) (lines []map[string]any) {
	t.Helper()
	var out lockedBuffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&out, nil)))
	defer slog.SetDefault(before)
	run()
	out.mu.Lock()
	defer out.mu.Unlock()
	for line := range strings.Lines(out.String()) {
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatal(err)
		}
		if fields["msg"] == "request" {
			lines = append(lines, fields)
		}
	}
	return lines
}

func TestAccessLog(t *testing.T) {
	backend := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/500" {
			w.WriteHeader(500)
		}
		io.WriteString(w, "12345")
	}))
	cfg := testConfig(backend.URL)
	cfg.Logging = config.Logging{Access: true, SamplePercent: 100, Headers: []string{"user-agent", "authorization", "X-Absent"}, RedactHeaders: []string{"Authorization"}}
	h := New(t.Context(), fixed(cfg))
	send := func(path string) {
		// Called directly: a server would return the answer before the log line.
		req := newRequest(t, "GET", "http://shop.example.com"+path, nil)
		req.Header = http.Header{"User-Agent": {"test"}, "Authorization": {"s3cret"}, "X-Request-Id": {"id1"},
			"Traceparent": {"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"}}
		h.ServeHTTP(discard{http.Header{}}, req)
	}

	lines := accessLog(t, func() { send("/a?token=s3cret") })
	if len(lines) != 1 {
		t.Fatalf("got %d lines", len(lines))
	}
	raw, _ := json.Marshal(lines[0])
	for _, want := range []string{`"path":"/a"`, `"status":200`, `"bytes":5`, `"host":"shop.example.com"`, `"upstream":"primary"`, `"request_id":"id1"`,
		`"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"`, `"headers":{"authorization":"[REDACTED]","user-agent":"test"}`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s is missing in %s", want, raw)
		}
	}
	if strings.Contains(string(raw), "s3cret") {
		t.Errorf("the log holds a secret: %s", raw)
	}

	cfg.Logging.SamplePercent = 0.0001
	if lines := accessLog(t, func() { send("/a"); send("/500") }); len(lines) != 1 || lines[0]["status"] != 500.0 {
		t.Errorf("sampling must keep only the error: %v", lines)
	}
	cfg.Logging.Access = false
	if lines := accessLog(t, func() { send("/500") }); lines != nil {
		t.Errorf("logged while off: %v", lines)
	}
}
