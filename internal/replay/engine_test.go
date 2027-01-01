package replay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/cassette"
	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

// frames is a Source that ends with err, or io.EOF.
type frames struct {
	list []*api.CassetteFrame
	err  error
}

func (s *frames) Next() (*api.CassetteFrame, error) {
	if len(s.list) == 0 {
		if s.err != nil {
			return nil, s.err
		}
		return nil, io.EOF
	}
	f := s.list[0]
	s.list = s.list[1:]
	return f, nil
}

func at(offset time.Duration, path string) *api.CassetteFrame {
	return &api.CassetteFrame{Offset: offset, Request: api.CassetteRequest{Method: "GET", URL: path}}
}

func serve(t *testing.T, h http.HandlerFunc) *url.URL {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestParseRate(t *testing.T) {
	for s, want := range map[string]Rate{"1x": {Speed: 1}, "0.5x": {Speed: 0.5}, "200rps": {RPS: 200}, "burst": {}} {
		if got, err := ParseRate(s); err != nil || got != want {
			t.Errorf("%s: got %+v, %v", s, got, err)
		}
	}
	for _, s := range []string{"", "x", "10", "0x", "-1x", "NaNx", "Infrps", "1e99x", "fast"} {
		if _, err := ParseRate(s); err == nil {
			t.Errorf("%q was accepted", s)
		}
	}
}

// The schedule is checked on a fake clock, without a network.
func TestSchedule(t *testing.T) {
	// Recorded as the requests finished, so not in order.
	recorded := []*api.CassetteFrame{at(12*time.Second, "/c"), at(10*time.Second, "/a"), at(11*time.Second, "/b")}
	for rate, want := range map[string]string{
		"1x":    "/a@0s /b@1s /c@2s",
		"10x":   "/a@0s /b@100ms /c@200ms",
		"0.5x":  "/a@0s /b@2s /c@4s",
		"4rps":  "/a@0s /b@250ms /c@500ms",
		"burst": "/a@0s /b@0s /c@0s",
	} {
		synctest.Test(t, func(t *testing.T) {
			parsed, err := ParseRate(rate)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			var mu sync.Mutex
			var got []string
			unreachable, _ := url.Parse("http://invalid.invalid")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			report, err := Run(ctx, &frames{list: slices.Clone(recorded)}, Options{
				Target: unreachable, Rate: parsed, Concurrency: 1,
				Header: http.Header{"Bad\n": {""}}, // fails each request before it is sent
				OnResult: func(f *api.CassetteFrame, _ Result) {
					mu.Lock()
					defer mu.Unlock()
					got = append(got, fmt.Sprintf("%s@%v", f.Request.URL, time.Since(start)))
				},
			})
			if s := strings.Join(got, " "); s != want || err != nil || report.Errors != 3 || report.MaxLag != 0 {
				t.Errorf("%s: got %s, %+v, %v", rate, s, report, err)
			}
		})
	}
}

func TestRequestIsRestored(t *testing.T) {
	target := serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(http.StatusFound)
		fmt.Fprintf(w, "%s %s %s %s|%s|%s|%s|%s|%s", r.Method, r.Host, r.RequestURI, body, r.Header.Get("X-Kept"),
			r.Header.Get("Cookie"), r.Header.Get("Authorization"), r.Header.Get("Accept-Encoding"), r.Header.Get("User-Agent"))
	})
	target.Path = "/base/"
	f := &api.CassetteFrame{Request: api.CassetteRequest{
		Method: "PUT", URL: "/a%2Fb?x=1;y", Host: "shop.example.com", Body: []byte("data"),
		Header: http.Header{"X-Kept": {"1"}, "Cookie": {cassette.Redacted}, "Authorization": {cassette.Redacted}, "Content-Length": {"999"}, "Accept-Encoding": {"br"}},
	}}
	var got Result
	report, err := Run(t.Context(), &frames{list: []*api.CassetteFrame{f}}, Options{
		Target: target, Concurrency: 1, MaxBody: 1000, Header: http.Header{"Authorization": {"new"}},
		OnResult: func(_ *api.CassetteFrame, r Result) { got = r },
	})
	if err != nil || report.Statuses[http.StatusFound] != 1 {
		t.Fatalf("got %+v, %v", report, err)
	}
	if want := "PUT shop.example.com /base/a%2Fb?x=1;y data|1||new|identity|"; string(got.Body) != want || got.Truncated {
		t.Errorf("got  %s\nwant %s", got.Body, want)
	}
}

func TestReport(t *testing.T) {
	target := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/500":
			w.WriteHeader(500)
		case "/broken":
			w.Header().Set("Content-Length", "100")
			io.WriteString(w, "partial")
		case "/slow":
			<-r.Context().Done()
		case "/long":
			io.WriteString(w, strings.Repeat("x", 100))
		}
	})
	omitted := at(0, "/")
	omitted.Request.BodyOmitted = true
	list := []*api.CassetteFrame{at(0, "/"), at(0, "/"), at(0, "/500"), at(0, "/broken"), at(0, "/slow"), at(0, "/long"), omitted, at(0, "@evil.example/")}
	var truncated atomic.Int64
	report, err := Run(t.Context(), &frames{list: list}, Options{
		Target: target, Concurrency: 4, Timeout: 200 * time.Millisecond, MaxBody: 10,
		OnResult: func(_ *api.CassetteFrame, r Result) {
			if r.Truncated && len(r.Body) == 10 {
				truncated.Add(1)
			}
		},
	})
	if err != nil || report.Sent != 6 || report.Errors != 2 || report.Skipped != 2 || report.Statuses[200] != 3 || report.Statuses[500] != 1 || truncated.Load() != 1 {
		t.Errorf("got %+v, truncated %d, %v", report, truncated.Load(), err)
	}
	if report.P50 <= 0 || report.P50 > report.P95 || report.P95 > report.P99 {
		t.Errorf("percentiles %v %v %v", report.P50, report.P95, report.P99)
	}
}

func TestConcurrencyIsBounded(t *testing.T) {
	var running, peak atomic.Int64
	target := serve(t, func(http.ResponseWriter, *http.Request) {
		now := running.Add(1)
		for old := peak.Load(); now > old && !peak.CompareAndSwap(old, now); old = peak.Load() {
		}
		time.Sleep(5 * time.Millisecond)
		running.Add(-1)
	})
	var list []*api.CassetteFrame
	for range 60 {
		list = append(list, at(0, "/"))
	}
	report, err := Run(t.Context(), &frames{list: list}, Options{Target: target, Rate: Rate{RPS: 1e6}, Concurrency: 3})
	if err != nil || report.Sent != 60 || peak.Load() != 3 {
		t.Errorf("sent %d with %d at once, %v", report.Sent, peak.Load(), err)
	}
	if report.MaxLag < 50*time.Millisecond { // 20 rounds of at least 5ms
		t.Errorf("the backlog is not reported: %v", report.MaxLag)
	}
}

func TestEarlyEnd(t *testing.T) {
	target := serve(t, func(http.ResponseWriter, *http.Request) {})
	report, err := Run(t.Context(), &frames{list: []*api.CassetteFrame{at(0, "/")}, err: cassette.ErrCorrupt}, Options{Target: target, Concurrency: 1})
	if !errors.Is(err, cassette.ErrCorrupt) || report.Sent != 1 {
		t.Errorf("damaged file: got %+v, %v", report, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	report, err = Run(ctx, &frames{list: []*api.CassetteFrame{at(0, "/"), at(time.Hour, "/")}}, Options{Target: target, Rate: Rate{Speed: 1}, Concurrency: 1})
	if !errors.Is(err, context.DeadlineExceeded) || report.Sent != 1 {
		t.Errorf("canceled: got %+v, %v", report, err)
	}
}

func TestPercentile(t *testing.T) {
	var values []time.Duration
	for n := range 100 {
		values = append(values, time.Duration(n+1))
	}
	for p, want := range map[float64]time.Duration{50: 50, 95: 95, 99: 99} {
		if got := percentile(values, p); got != want {
			t.Errorf("p%v: got %d", p, got)
		}
	}
	if got := percentile(values[:1], 99); got != 1 {
		t.Errorf("single value: got %d", got)
	}
}
