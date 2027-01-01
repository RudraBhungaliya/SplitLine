package cassette

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

var started = time.Date(2027, 1, 1, 12, 0, 0, 123, time.UTC)

func sampleFrames() []*api.CassetteFrame {
	return []*api.CassetteFrame{
		{
			Offset: 1500 * time.Millisecond,
			Request: api.CassetteRequest{
				Method: "POST", URL: "/a%2Fb?q=ü", Host: "shop.example.com",
				Header: http.Header{"Accept": {"a", "b"}, "X-Empty": {""}}, Body: []byte("{\"a\":1}\x00\xff"),
			},
			Response: api.CassetteResponse{
				Status: 201, Header: http.Header{"Content-Type": {"application/json"}}, Body: bytes.Repeat([]byte("x"), 300),
				Latency: 12 * time.Millisecond,
			},
		},
		{Request: api.CassetteRequest{Header: http.Header{}, BodyOmitted: true}, Response: api.CassetteResponse{Header: http.Header{}}},
		{Request: api.CassetteRequest{Header: http.Header{}}, Response: api.CassetteResponse{Header: http.Header{}, BodyOmitted: true}},
	}
}

func encode(t testing.TB, frames ...*api.CassetteFrame) []byte {
	t.Helper()
	var b bytes.Buffer
	w, err := NewWriter(&b, started)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range frames {
		before := b.Len()
		if n, err := w.Write(f); err != nil || n != b.Len()-before {
			t.Fatalf("wrote %d of %d bytes, %v", n, b.Len()-before, err)
		}
	}
	return b.Bytes()
}

// decode reads frames until the first error.
func decode(data []byte) (frames []*api.CassetteFrame, err error) {
	r, err := NewReader(bytes.NewReader(data))
	for err == nil {
		var f *api.CassetteFrame
		if f, err = r.Next(); err == nil {
			frames = append(frames, f)
		}
	}
	return frames, err
}

func TestRoundTrip(t *testing.T) {
	data := encode(t, sampleFrames()...)
	frames, err := decode(data)
	if err != io.EOF || !reflect.DeepEqual(frames, sampleFrames()) {
		t.Errorf("got %+v, %v", frames, err)
	}
	r, _ := NewReader(bytes.NewReader(data))
	if !r.Started.Equal(started) {
		t.Errorf("started %v", r.Started)
	}
	if !bytes.Equal(data, encode(t, sampleFrames()...)) {
		t.Error("encoding is not deterministic")
	}
}

func TestEveryFlippedBitIsDetected(t *testing.T) {
	data := encode(t, sampleFrames()[0])
	for i := fileHeaderSize; i < len(data); i++ {
		for bit := range 8 {
			damaged := bytes.Clone(data)
			damaged[i] ^= 1 << bit
			if frames, err := decode(damaged); err == io.EOF || len(frames) != 0 {
				t.Fatalf("byte %d, bit %d: damage was not detected: %v", i, bit, err)
			}
		}
	}
}

func TestTruncatedFile(t *testing.T) {
	first := len(encode(t, sampleFrames()[0]))
	data := encode(t, sampleFrames()[:2]...)
	for n := first + 1; n < len(data); n++ {
		if frames, err := decode(data[:n]); len(frames) != 1 || err != io.ErrUnexpectedEOF {
			t.Fatalf("cut at %d: got %d frames, %v", n, len(frames), err)
		}
	}
}

func TestForeignFiles(t *testing.T) {
	newer := encode(t)
	newer[4] = 2
	for name, data := range map[string][]byte{"empty": nil, "short": []byte("SLC"), "other": []byte("PK\x03\x04 a zip archive"), "newer": newer} {
		if _, err := NewReader(bytes.NewReader(data)); !errors.Is(err, ErrFormat) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestFrameSizeLimit(t *testing.T) {
	w, err := NewWriter(io.Discard, started)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(&api.CassetteFrame{Request: api.CassetteRequest{Body: make([]byte, maxPayload)}}); err != ErrTooLarge {
		t.Errorf("got %v", err)
	}
}

// FuzzPayload gives the parser damaged payloads that have a valid checksum.
func FuzzPayload(f *testing.F) {
	for _, frame := range sampleFrames() {
		f.Add(appendPayload(nil, frame))
	}
	f.Fuzz(func(t *testing.T, payload []byte) {
		data := encode(t)
		data = binary.BigEndian.AppendUint32(data, uint32(len(payload)))
		rest := append(make([]byte, 9), payload...)
		data = binary.BigEndian.AppendUint32(data, crc32.Checksum(rest, castagnoli))
		frames, err := decode(append(data, rest...))
		if len(frames) == 0 {
			if !errors.Is(err, ErrCorrupt) {
				t.Errorf("got %v", err)
			}
			return
		}
		if again, err := decode(encode(t, frames[0])); err != io.EOF || !reflect.DeepEqual(again, frames) {
			t.Errorf("a parsed frame does not survive a round trip: %v", err)
		}
	})
}
