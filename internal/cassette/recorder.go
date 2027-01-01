package cassette

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/capture"
	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

const (
	queueSize  = 1024
	flushEvery = time.Second // at most this much is lost in a crash
)

// Recording configures a Recorder.
type Recording struct {
	Enabled       bool    `yaml:"enabled"`
	Dir           string  `yaml:"dir"`
	SamplePercent float64 `yaml:"sample_percent"`
	Compress      bool    `yaml:"compress"`
	MaxBodyBytes  int64   `yaml:"max_body_bytes"`   // larger requests are skipped, larger responses lose their body
	MaxMemory     int64   `yaml:"max_memory_bytes"` // for bodies waiting to be written
	MaxFileBytes  int64   `yaml:"max_file_bytes"`   // a file that reaches it is followed by a new one
	MaxFiles      int     `yaml:"max_files"`        // recording stops when the last one is full
	Redact        Redact  `yaml:"redact"`
}

// DefaultRecording returns the settings that apply to omitted fields.
func DefaultRecording() Recording {
	return Recording{
		Dir:           "captures",
		SamplePercent: 100,
		Compress:      true,
		MaxBodyBytes:  1 << 20,
		MaxMemory:     64 << 20,
		MaxFileBytes:  100 << 20,
		MaxFiles:      10,
		Redact:        DefaultRedact(),
	}
}

// Validate reports every problem.
func (c Recording) Validate() error {
	var errs []error
	if c.Dir == "" {
		errs = append(errs, errors.New("dir is required"))
	}
	if p := c.SamplePercent; !(p > 0 && p <= 100) {
		errs = append(errs, fmt.Errorf("sample_percent %v must be above 0 and at most 100", p))
	}
	if c.MaxBodyBytes < 1 || c.MaxMemory < 1 || c.MaxFileBytes < 1 || c.MaxFiles < 1 {
		errs = append(errs, errors.New("max_body_bytes, max_memory_bytes, max_file_bytes and max_files must be at least 1"))
	}
	// A request and a response must fit into one frame together.
	if c.MaxBodyBytes > maxPayload/4 {
		errs = append(errs, fmt.Errorf("max_body_bytes must be at most %d", maxPayload/4))
	}
	if _, err := c.Redact.Compile(); err != nil {
		errs = append(errs, fmt.Errorf("redact: %w", err))
	}
	return errors.Join(errs...)
}

// Counters count recording results. Several recorders may share them.
type Counters struct {
	Frames  atomic.Int64 // written
	Bytes   atomic.Int64 // written, without buffered data that a crash would lose
	Dropped atomic.Int64 // the disk could not keep up, or memory was full
	Skipped atomic.Int64 // too large or aborted
}

// Recorder writes live traffic to rotating cassettes in the background.
type Recorder struct {
	cfg       Recording
	counters  *Counters
	memory    *capture.Memory
	sanitizer *Sanitizer
	started   time.Time
	done      chan struct{} // closed when the last file is closed

	mu     sync.RWMutex // held for writing only by Close
	closed bool
	queue  chan *Exchange

	// Used only by the writing goroutine.
	file    *os.File
	out     *bufio.Writer
	frames  *Writer
	size    int64
	files   int
	stopped bool // after an error or the last file
}

// NewRecorder creates the directory and the first file.
func NewRecorder(cfg Recording, counters *Counters) (*Recorder, error) {
	sanitizer, err := cfg.Redact.Compile()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	r := &Recorder{
		cfg: cfg, counters: counters, memory: capture.NewMemory(cfg.MaxMemory), sanitizer: sanitizer,
		started: time.Now(), done: make(chan struct{}), queue: make(chan *Exchange, queueSize),
	}
	if err := r.openFile(); err != nil {
		return nil, err
	}
	slog.Info("recording started", "file", r.file.Name())
	go r.run()
	return r, nil
}

// Exchange is one request on its way through the proxy. Its methods accept nil,
// which stands for a request that is not recorded.
type Exchange struct {
	recorder *Recorder
	frame    api.CassetteFrame
	request  *capture.Body
	response *capture.Response

	requestBody *bytes.Buffer
}

// Capture starts to record r, unless sampling skips it. r.Body is replaced.
func (r *Recorder) Capture(req *http.Request) *Exchange {
	if r == nil || req.Header.Get("Upgrade") != "" || rand.Float64()*100 >= r.cfg.SamplePercent {
		return nil
	}
	return &Exchange{
		recorder: r,
		frame: api.CassetteFrame{Offset: time.Since(r.started), Request: api.CassetteRequest{
			Method: req.Method, URL: req.URL.RequestURI(), Host: req.Host, Header: req.Header,
		}},
		request:  r.memory.Request(req, r.cfg.MaxBodyBytes),
		response: r.memory.Response(r.cfg.MaxBodyBytes),
	}
}

// Observe returns a writer that records the response on its way to w.
func (e *Exchange) Observe(w http.ResponseWriter) http.ResponseWriter {
	if e == nil {
		return w
	}
	return e.response.Observe(w)
}

// Submit queues the exchange without blocking. complete tells whether the
// response was sent to the end.
func (e *Exchange) Submit(complete bool) {
	if e == nil {
		return
	}
	r := e.recorder
	body, outcome := e.request.Take()
	e.requestBody = body
	switch {
	case outcome == capture.MemoryFull:
		r.counters.Dropped.Add(1)
	case outcome != capture.Complete || !complete || e.response.Status == 0:
		r.counters.Skipped.Add(1)
	default:
		if r.enqueue(e) {
			return
		}
		r.counters.Dropped.Add(1)
	}
	e.release()
}

func (e *Exchange) release() {
	e.recorder.memory.Free(e.requestBody)
	e.requestBody = nil
	e.response.Release()
}

func (r *Recorder) enqueue(e *Exchange) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return false
	}
	select {
	case r.queue <- e:
		return true
	default:
		return false
	}
}

// Close writes everything that is queued and closes the file. nil is allowed.
func (r *Recorder) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		close(r.queue)
	}
	r.mu.Unlock()
	<-r.done
}

func (r *Recorder) run() {
	defer close(r.done)
	ticker := time.NewTicker(flushEvery)
	defer ticker.Stop()
	for {
		select {
		case e, open := <-r.queue:
			if !open {
				if !r.stopped {
					r.check(r.closeFile())
				}
				return
			}
			r.write(e)
			e.release()
		case <-ticker.C:
			if !r.stopped {
				r.check(r.out.Flush())
			}
		}
	}
}

func (r *Recorder) write(e *Exchange) {
	if r.stopped {
		r.counters.Dropped.Add(1)
		return
	}
	f := &e.frame
	if e.requestBody != nil {
		f.Request.Body = e.requestBody.Bytes()
	}
	f.Response = api.CassetteResponse{
		Status: e.response.Status, Header: e.response.Sent, Latency: e.response.Latency, BodyOmitted: e.response.Partial,
	}
	if e.response.Body != nil {
		f.Response.Body = e.response.Body.Bytes()
	}
	r.sanitizer.Sanitize(f)
	n, err := r.frames.Write(f)
	if errors.Is(err, ErrTooLarge) {
		r.counters.Skipped.Add(1)
		return
	}
	if !r.check(err) {
		r.counters.Dropped.Add(1)
		return
	}
	r.counters.Frames.Add(1)
	r.counters.Bytes.Add(int64(n))
	if r.size += int64(n); r.size < r.cfg.MaxFileBytes {
		return
	}
	if !r.check(r.closeFile()) {
		return
	}
	if r.files == r.cfg.MaxFiles {
		r.stopped = true
		slog.Warn("recording stopped, because max_files is reached", "dir", r.cfg.Dir, "files", r.files)
		return
	}
	r.check(r.openFile())
}

// check stops the recording at the first error, for example on a full disk. The
// proxy keeps serving.
func (r *Recorder) check(err error) bool {
	if err != nil && !r.stopped {
		r.stopped = true
		r.file.Close()
		slog.Error("recording stopped", "error", err)
	}
	return err == nil
}

func (r *Recorder) openFile() error {
	name := fmt.Sprintf("splitline-%s-%03d.slc", r.started.UTC().Format("20060102T150405.000000"), r.files+1)
	// Only the owner may read recordings: redaction cannot know every secret.
	f, err := os.OpenFile(filepath.Join(r.cfg.Dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	out := bufio.NewWriterSize(f, 64<<10)
	// All files of a recording share its start, so their offsets line up.
	frames, err := NewWriter(out, r.started)
	if err == nil {
		err = out.Flush() // the file is a valid cassette from the start
	}
	if err != nil {
		f.Close()
		return err
	}
	frames.Compress = r.cfg.Compress
	r.file, r.out, r.frames, r.size = f, out, frames, 0
	r.files++
	return nil
}

func (r *Recorder) closeFile() error {
	return errors.Join(r.out.Flush(), r.file.Close())
}
