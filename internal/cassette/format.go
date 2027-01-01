// Package cassette stores recorded traffic in compact binary files.
//
// A cassette starts with a 13-byte header:
//
//	magic    4 bytes  "SLCF"
//	version  1 byte   1
//	started  8 bytes  start of the recording, Unix nanoseconds
//
// Any number of frames follow, each with a 17-byte header:
//
//	length    4 bytes  size of the payload
//	checksum  4 bytes  CRC-32C of everything after this field
//	flags     1 byte   1 if the payload is compressed with zstd, otherwise 0
//	offset    8 bytes  nanoseconds since the start of the recording
//	payload   length bytes
//
// Integers are big-endian. Inside the payload, integers are varints, and
// strings and lists are prefixed with their length.
package cassette

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

const (
	magic            = "SLCF"
	version          = 1
	fileHeaderSize   = 13
	frameHeaderSize  = 17
	checksummedFrom  = 8        // offset of the flags in the frame header
	maxPayload       = 64 << 20 // protects readers from corrupt lengths
	flagBodyOmitted1 = 1 << 0   // payload flag: request body
	flagBodyOmitted2 = 1 << 1   // payload flag: response body
)

var (
	// ErrFormat means that the file is not a cassette this version can read.
	ErrFormat = errors.New("not a readable SplitLine cassette")
	// ErrCorrupt means that a frame is damaged.
	ErrCorrupt = errors.New("corrupt cassette frame")
	// ErrTooLarge means that a frame exceeds the format's size limit.
	ErrTooLarge = errors.New("cassette frame is too large")

	castagnoli = crc32.MakeTable(crc32.Castagnoli)
)

// Writer appends frames to a cassette. It is not safe for concurrent use.
type Writer struct {
	// Compress applies zstd to every frame that gets smaller by it.
	Compress bool

	w       io.Writer
	payload []byte // both are reused between frames
	frame   []byte
}

// NewWriter writes the file header to w.
func NewWriter(w io.Writer, started time.Time) (*Writer, error) {
	header := append([]byte(magic), version)
	header = binary.BigEndian.AppendUint64(header, uint64(started.UnixNano()))
	if _, err := w.Write(header); err != nil {
		return nil, err
	}
	return &Writer{w: w}, nil
}

// Write appends one frame with a single call to the underlying writer, and
// returns its size in bytes.
func (w *Writer) Write(f *api.CassetteFrame) (int, error) {
	w.payload = appendPayload(w.payload[:0], f)
	if len(w.payload) > maxPayload {
		return 0, ErrTooLarge
	}
	frame := append(w.frame[:0], make([]byte, frameHeaderSize)...)
	if w.Compress {
		frame = compress(frame, w.payload)
		frame[8] = flagZstd
	}
	if !w.Compress || len(frame)-frameHeaderSize >= len(w.payload) {
		frame = append(frame[:frameHeaderSize], w.payload...)
		frame[8] = 0
	}
	w.frame = frame
	binary.BigEndian.PutUint32(frame, uint32(len(frame)-frameHeaderSize))
	binary.BigEndian.PutUint64(frame[9:], uint64(f.Offset))
	binary.BigEndian.PutUint32(frame[4:], crc32.Checksum(frame[checksummedFrom:], castagnoli))
	return w.w.Write(frame)
}

// Reader reads the frames of a cassette. It is not safe for concurrent use.
type Reader struct {
	// Started is when the recording began.
	Started time.Time
	r       *bufio.Reader
}

// NewReader checks the file header of r.
func NewReader(r io.Reader) (*Reader, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var header [fileHeaderSize]byte
	if _, err := io.ReadFull(br, header[:]); err != nil {
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			err = ErrFormat
		}
		return nil, err
	}
	if string(header[:4]) != magic {
		return nil, ErrFormat
	}
	if header[4] != version {
		return nil, fmt.Errorf("%w: version %d is not supported", ErrFormat, header[4])
	}
	return &Reader{r: br, Started: time.Unix(0, int64(binary.BigEndian.Uint64(header[5:])))}, nil
}

// Next returns the next frame, and io.EOF after the last one. A file that ends
// inside a frame, as after a crash, gives io.ErrUnexpectedEOF. No frame after
// an error can be read.
func (r *Reader) Next() (*api.CassetteFrame, error) {
	var header [frameHeaderSize]byte
	if _, err := io.ReadFull(r.r, header[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size > maxPayload {
		return nil, ErrCorrupt
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r.r, payload); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	sum := crc32.Update(crc32.Checksum(header[checksummedFrom:], castagnoli), castagnoli, payload)
	if sum != binary.BigEndian.Uint32(header[4:]) {
		return nil, ErrCorrupt
	}
	switch flags := header[8]; flags {
	case 0:
	case flagZstd:
		var err error
		if payload, err = decompress(payload); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w: unknown flags %#x", ErrFormat, flags)
	}
	f, err := parsePayload(payload)
	if err != nil {
		return nil, err
	}
	f.Offset = time.Duration(binary.BigEndian.Uint64(header[9:]))
	return f, nil
}

func appendPayload(b []byte, f *api.CassetteFrame) []byte {
	var flags uint64
	if f.Request.BodyOmitted {
		flags |= flagBodyOmitted1
	}
	if f.Response.BodyOmitted {
		flags |= flagBodyOmitted2
	}
	b = binary.AppendUvarint(b, flags)
	b = appendBytes(b, f.Request.Method)
	b = appendBytes(b, f.Request.URL)
	b = appendBytes(b, f.Request.Host)
	b = appendHeader(b, f.Request.Header)
	b = appendBytes(b, f.Request.Body)
	b = binary.AppendUvarint(b, uint64(f.Response.Status))
	b = appendHeader(b, f.Response.Header)
	b = appendBytes(b, f.Response.Body)
	return binary.AppendUvarint(b, uint64(f.Response.Latency))
}

func appendBytes[T string | []byte](b []byte, v T) []byte {
	return append(binary.AppendUvarint(b, uint64(len(v))), v...)
}

func appendHeader(b []byte, h http.Header) []byte {
	b = binary.AppendUvarint(b, uint64(len(h)))
	for _, name := range slices.Sorted(maps.Keys(h)) { // equal frames get equal bytes
		b = appendBytes(b, name)
		b = binary.AppendUvarint(b, uint64(len(h[name])))
		for _, value := range h[name] {
			b = appendBytes(b, value)
		}
	}
	return b
}

// parser reads a payload. After a failure it returns only zero values.
type parser struct {
	rest   []byte
	failed bool
}

func parsePayload(payload []byte) (*api.CassetteFrame, error) {
	p := &parser{rest: payload}
	f := &api.CassetteFrame{}
	flags := p.uint()
	f.Request.BodyOmitted = flags&flagBodyOmitted1 != 0
	f.Response.BodyOmitted = flags&flagBodyOmitted2 != 0
	f.Request.Method = string(p.bytes())
	f.Request.URL = string(p.bytes())
	f.Request.Host = string(p.bytes())
	f.Request.Header = p.header()
	f.Request.Body = p.bytes()
	f.Response.Status = int(p.uint())
	f.Response.Header = p.header()
	f.Response.Body = p.bytes()
	f.Response.Latency = time.Duration(p.uint())
	if p.failed || len(p.rest) > 0 {
		return nil, ErrCorrupt
	}
	return f, nil
}

func (p *parser) uint() uint64 {
	v, n := binary.Uvarint(p.rest)
	if n <= 0 {
		p.failed, p.rest = true, nil
		return 0
	}
	p.rest = p.rest[n:]
	return v
}

// count reads a length. Every counted item takes at least one byte, so a larger
// length is corrupt. This also bounds what a damaged file makes us allocate.
func (p *parser) count() int {
	n := p.uint()
	if n > uint64(len(p.rest)) {
		p.failed, p.rest = true, nil
		return 0
	}
	return int(n)
}

func (p *parser) bytes() []byte {
	n := p.count()
	if n == 0 {
		return nil
	}
	v := p.rest[:n:n]
	p.rest = p.rest[n:]
	return v
}

func (p *parser) header() http.Header {
	h := make(http.Header)
	for range p.count() {
		name := string(p.bytes())
		values := []string{}
		for range p.count() {
			values = append(values, string(p.bytes()))
		}
		h[name] = values
	}
	return h
}
