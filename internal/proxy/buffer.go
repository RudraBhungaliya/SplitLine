package proxy

import "sync"

const bufferSize = 32 << 10

// bufferPool reuses the buffers that copy response bodies. It stores array
// pointers, because putting a slice into a sync.Pool allocates its header.
type bufferPool struct{ pool sync.Pool }

var copyBuffers = &bufferPool{sync.Pool{New: func() any { return new([bufferSize]byte) }}}

func (b *bufferPool) Get() []byte  { return b.pool.Get().(*[bufferSize]byte)[:] }
func (b *bufferPool) Put(p []byte) { b.pool.Put((*[bufferSize]byte)(p)) }
