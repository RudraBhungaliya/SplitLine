package cassette

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"testing"

	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

func TestCompressedRoundTrip(t *testing.T) {
	big := sampleFrames()[0]
	big.Response.Body = bytes.Repeat([]byte(`{"name":"value"},`), 10_000)
	frames := append(sampleFrames(), big)
	var b bytes.Buffer
	w, err := NewWriter(&b, started)
	if err != nil {
		t.Fatal(err)
	}
	w.Compress = true
	for _, f := range frames {
		if _, err := w.Write(f); err != nil {
			t.Fatal(err)
		}
	}
	got, err := decode(b.Bytes())
	if err != io.EOF || !reflect.DeepEqual(got, frames) {
		t.Errorf("round trip failed: %v", err)
	}
	if plain := len(encode(t, frames...)); b.Len() > plain/20 {
		t.Errorf("compressed to %d of %d bytes", b.Len(), plain)
	}
	// The tiny middle frames do not shrink, so they must be stored as they are.
	if small := encode(t, frames[1]); !bytes.Contains(b.Bytes(), small[fileHeaderSize:]) {
		t.Error("a frame that does not shrink was compressed anyway")
	}
}

func TestDecompressionIsBounded(t *testing.T) {
	bomb := compress(nil, make([]byte, maxPayload+1))
	if len(bomb) > 1<<20 {
		t.Fatalf("the bomb has %d bytes", len(bomb))
	}
	if _, err := decompress(bomb); !errors.Is(err, ErrCorrupt) {
		t.Errorf("got %v", err)
	}
	if _, err := decompress([]byte("not zstd")); !errors.Is(err, ErrCorrupt) {
		t.Errorf("got %v", err)
	}
	if _, err := decompress(compress(nil, appendPayload(nil, &api.CassetteFrame{}))); err != nil {
		t.Error(err)
	}
}
