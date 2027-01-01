// Package capture records requests and responses while they pass through the
// proxy, within a fixed amount of memory.
package capture

import (
	"bytes"
	"sync"
	"sync/atomic"
)

// maxPooled keeps one large body from pinning its memory in the pool.
const maxPooled = 64 << 10

// Memory limits what all bodies captured through it may use together.
type Memory struct {
	max     int64
	used    atomic.Int64
	buffers sync.Pool // of *bytes.Buffer
}

// NewMemory returns a Memory for up to max bytes.
func NewMemory(max int64) *Memory {
	return &Memory{max: max, buffers: sync.Pool{New: func() any { return new(bytes.Buffer) }}}
}

// Used returns the number of bytes held right now.
func (m *Memory) Used() int64 { return m.used.Load() }

func (m *Memory) get() *bytes.Buffer { return m.buffers.Get().(*bytes.Buffer) }

// store appends data to b unless that exceeds the limit.
func (m *Memory) store(b *bytes.Buffer, data []byte) bool {
	if m.used.Add(int64(len(data))) > m.max {
		m.used.Add(-int64(len(data)))
		return false
	}
	b.Write(data)
	return true
}

// Free takes back a captured body, which must not be used afterwards. nil is
// allowed.
func (m *Memory) Free(b *bytes.Buffer) {
	if b == nil {
		return
	}
	m.used.Add(-int64(b.Len()))
	if b.Cap() <= maxPooled {
		b.Reset()
		m.buffers.Put(b)
	}
}
