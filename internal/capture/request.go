package capture

import (
	"bytes"
	"io"
	"net/http"
	"sync"
)

// Outcome tells whether a request body was captured.
type Outcome int

const (
	Complete   Outcome = iota
	Incomplete         // the body was not read to the end
	TooLarge           // the body exceeds the limit for one body
	MemoryFull         // all bodies together exceed the memory limit
)

// Body records a request body while something else reads it.
type Body struct {
	memory *Memory
	limit  int64
	size   int64 // -1 if unknown

	mu      sync.Mutex    // a transport may still read the body during Take
	buf     *bytes.Buffer // nil without a body, and once taken or given up
	outcome Outcome
}

// Request replaces r.Body, so that reading the body also records it. Bodies over
// limit bytes are not captured.
func (m *Memory) Request(r *http.Request, limit int64) *Body {
	b := &Body{memory: m, limit: limit, size: r.ContentLength}
	switch {
	case r.ContentLength > limit:
		b.outcome = TooLarge
	case r.ContentLength != 0 && r.Body != nil && r.Body != http.NoBody:
		b.outcome, b.buf = Incomplete, m.get()
		r.Body = &tee{ReadCloser: r.Body, to: b}
	}
	return b
}

type tee struct {
	io.ReadCloser
	to *Body
}

func (t *tee) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	t.to.record(p[:n], err == io.EOF)
	return n, err
}

func (b *Body) record(p []byte, eof bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf == nil {
		return
	}
	switch {
	case int64(b.buf.Len()+len(p)) > b.limit:
		b.giveUp(TooLarge)
	case !b.memory.store(b.buf, p):
		b.giveUp(MemoryFull)
	case eof || int64(b.buf.Len()) == b.size:
		// A reader that knows the size may stop there without seeing EOF.
		b.outcome = Complete
	}
}

func (b *Body) giveUp(why Outcome) {
	b.memory.Free(b.buf)
	b.buf, b.outcome = nil, why
}

// Take ends the capture. If the outcome is Complete, the caller owns the
// returned buffer, which is nil for a request without a body, and must Free it.
func (b *Body) Take() (*bytes.Buffer, Outcome) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.outcome != Complete && b.buf != nil {
		b.giveUp(b.outcome)
	}
	buf := b.buf
	b.buf = nil
	return buf, b.outcome
}
