package cassette

import "github.com/klauspost/compress/zstd"

// flagZstd marks a frame whose payload is compressed.
const flagZstd = 1 << 0

// Both are safe for concurrent use and keep no state between calls.
var (
	encoder, _ = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest))
	// The limit stops a small damaged or hostile frame from expanding without end.
	decoder, _ = zstd.NewReader(nil, zstd.WithDecoderMaxMemory(maxPayload))
)

// compress appends the compressed payload to dst.
func compress(dst, payload []byte) []byte { return encoder.EncodeAll(payload, dst) }

func decompress(payload []byte) ([]byte, error) {
	out, err := decoder.DecodeAll(payload, nil)
	if err != nil {
		return nil, ErrCorrupt
	}
	return out, nil
}
