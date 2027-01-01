// Package replay sends recorded requests to a target again.
package replay

import (
	"bytes"
	"container/heap"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/cassette"
	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

// window is how many frames are read ahead to sort them. A recorder writes a
// request when it is finished, so a slow one comes after faster, later ones.
const window = 1024

// Source yields frames until io.EOF. cassette.Reader is one.
type Source interface {
	Next() (*api.CassetteFrame, error)
}

// Options configure Run.
type Options struct {
	Target      *url.URL
	Rate        Rate
	Concurrency int           // requests in flight; at least 1
	Timeout     time.Duration // for one request, including its response
	Header      http.Header   // replaces recorded headers, for example credentials
	MaxBody     int64         // bytes of a response body passed to OnResult

	// OnResult, if set, receives every result. Calls may be concurrent.
	OnResult func(*api.CassetteFrame, Result)
}

// Result is the outcome of one request.
type Result struct {
	Err       error // no complete response
	Status    int
	Header    http.Header
	Body      []byte
	Truncated bool          // the body exceeded MaxBody
	Latency   time.Duration // until the response headers
}

// Report summarizes a replay. Percentiles cover completed requests.
type Report struct {
	Sent     int           `json:"sent"`
	Errors   int           `json:"errors"`
	Skipped  int           `json:"skipped"` // not replayable, as the recording lacks the body
	Statuses map[int]int   `json:"statuses"`
	P50      time.Duration `json:"p50_ns"`
	P95      time.Duration `json:"p95_ns"`
	P99      time.Duration `json:"p99_ns"`
	Duration time.Duration `json:"duration_ns"`
	// MaxLag is how late the latest request was sent. A large value means that
	// the target or the concurrency limit could not keep up with the rate.
	MaxLag time.Duration `json:"max_lag_ns"`
}

// Run replays src. It returns the report also together with an error, which
// means that ctx ended or that src broke off.
func Run(ctx context.Context, src Source, opt Options) (Report, error) {
	transport := &http.Transport{
		MaxIdleConnsPerHost: opt.Concurrency,
		DisableCompression:  true,
		ForceAttemptHTTP2:   true,
	}
	defer transport.CloseIdleConnections()

	var (
		report    = Report{Statuses: make(map[int]int)}
		latencies []time.Duration
		mu        sync.Mutex // guards both while requests run
		wg        sync.WaitGroup
		slots     = make(chan struct{}, max(opt.Concurrency, 1))
		sorted    = &sorter{src: src}
		start     = time.Now()
		first     time.Duration
		err       error
	)
	for {
		var f *api.CassetteFrame
		if f, err = sorted.next(); err != nil {
			break
		}
		if f.Request.BodyOmitted || !strings.HasPrefix(f.Request.URL, "/") {
			report.Skipped++
			continue
		}
		if report.Sent == 0 {
			first = f.Offset
		}
		due := opt.Rate.due(report.Sent, f.Offset-first)
		if err = sleep(ctx, due-time.Since(start)); err != nil {
			break
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			err = ctx.Err()
		}
		if err != nil {
			break
		}
		if opt.Rate != (Rate{}) { // a burst has no schedule to fall behind
			report.MaxLag = max(report.MaxLag, time.Since(start)-due)
		}
		report.Sent++
		wg.Go(func() {
			defer func() { <-slots }()
			result := send(ctx, transport, f, opt)
			if opt.OnResult != nil {
				opt.OnResult(f, result)
			}
			mu.Lock()
			defer mu.Unlock()
			if result.Err != nil {
				report.Errors++
				return
			}
			report.Statuses[result.Status]++
			latencies = append(latencies, result.Latency)
		})
	}
	wg.Wait()
	report.Duration = time.Since(start)
	slices.Sort(latencies)
	report.P50, report.P95, report.P99 = percentile(latencies, 50), percentile(latencies, 95), percentile(latencies, 99)
	if err == io.EOF {
		err = nil
	}
	return report, err
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// percentile uses the nearest rank in sorted values.
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[int(math.Ceil(p/100*float64(len(sorted))))-1]
}

// Headers of the recorded connection, not of the request.
var connectionHeaders = []string{
	"Connection", "Content-Length", "Keep-Alive", "Proxy-Authorization", "Proxy-Connection",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade", "Expect",
}

func newRequest(ctx context.Context, f *api.CassetteFrame, opt Options) (*http.Request, error) {
	target := opt.Target.Scheme + "://" + opt.Target.Host + strings.TrimSuffix(opt.Target.EscapedPath(), "/") + f.Request.URL
	req, err := http.NewRequestWithContext(ctx, f.Request.Method, target, bytes.NewReader(f.Request.Body))
	if err != nil {
		return nil, err
	}
	req.Host = f.Request.Host
	for name, values := range f.Request.Header {
		// A redacted credential is useless, and confusing in the target's logs.
		if !slices.Contains(values, cassette.Redacted) {
			req.Header[name] = values
		}
	}
	for _, name := range connectionHeaders {
		req.Header.Del(name)
	}
	// Recordings hold uncompressed bodies, so ask for the same.
	req.Header.Set("Accept-Encoding", "identity")
	for name, values := range opt.Header {
		req.Header[name] = values
	}
	if _, ok := req.Header["User-Agent"]; !ok {
		req.Header.Set("User-Agent", "") // keeps Go from adding its own
	}
	return req, nil
}

func send(ctx context.Context, transport http.RoundTripper, f *api.CassetteFrame, opt Options) Result {
	if opt.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opt.Timeout)
		defer cancel()
	}
	req, err := newRequest(ctx, f, opt)
	if err != nil {
		return Result{Err: err}
	}
	start := time.Now()
	res, err := transport.RoundTrip(req) // redirects are results, not followed
	if err != nil {
		return Result{Err: err}
	}
	defer res.Body.Close()
	r := Result{Status: res.StatusCode, Header: res.Header, Latency: time.Since(start)}
	r.Body, err = io.ReadAll(io.LimitReader(res.Body, opt.MaxBody))
	if err == nil {
		var rest int64
		rest, err = io.Copy(io.Discard, res.Body)
		r.Truncated = rest > 0
	}
	if err != nil {
		r.Err = fmt.Errorf("response broke off: %w", err)
	}
	return r
}

// sorter returns the frames of src ordered by offset within the window.
type sorter struct {
	src  Source
	heap frameHeap
	err  error // the end of src
}

func (s *sorter) next() (*api.CassetteFrame, error) {
	for s.err == nil && len(s.heap.frames) < window {
		var f *api.CassetteFrame
		if f, s.err = s.src.Next(); s.err == nil {
			s.heap.read++
			heap.Push(&s.heap, orderedFrame{f, s.heap.read})
		}
	}
	if len(s.heap.frames) == 0 {
		if errors.Is(s.err, io.EOF) {
			return nil, io.EOF
		}
		return nil, fmt.Errorf("read recording: %w", s.err)
	}
	return heap.Pop(&s.heap).(orderedFrame).CassetteFrame, nil
}

type orderedFrame struct {
	*api.CassetteFrame
	position int // keeps equal offsets in file order
}

type frameHeap struct {
	frames []orderedFrame
	read   int
}

func (h *frameHeap) Len() int { return len(h.frames) }
func (h *frameHeap) Less(i, j int) bool {
	a, b := h.frames[i], h.frames[j]
	return a.Offset < b.Offset || (a.Offset == b.Offset && a.position < b.position)
}
func (h *frameHeap) Swap(i, j int) { h.frames[i], h.frames[j] = h.frames[j], h.frames[i] }
func (h *frameHeap) Push(f any)    { h.frames = append(h.frames, f.(orderedFrame)) }
func (h *frameHeap) Pop() any {
	last := h.frames[len(h.frames)-1]
	h.frames[len(h.frames)-1] = orderedFrame{} // lets the frame be collected
	h.frames = h.frames[:len(h.frames)-1]
	return last
}
