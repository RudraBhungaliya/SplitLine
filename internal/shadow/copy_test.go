package shadow

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

var everything = &config.Shadow{SamplePercent: 100, MaxBodyBytes: 10}

// onlyReader hides the length of a body, as chunked encoding does.
type onlyReader struct{ io.Reader }

func TestTeeCopiesTheBody(t *testing.T) {
	for name, body := range map[string]io.Reader{
		"none":           nil,
		"known length":   strings.NewReader("0123456789"),
		"unknown length": onlyReader{strings.NewReader("0123456789")},
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, limits, func(t *testing.T, p *Pool) {
				want := ""
				if body != nil {
					want = "0123456789"
				}
				r := httptest.NewRequest("POST", "http://shop.example.com/a%2Fb?q=1", body)
				r.Header.Set("X-A", "1")
				copied := p.Tee(r, everything, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					got := ""
					if r.Body != nil {
						b, _ := io.ReadAll(r.Body)
						got = string(b)
					}
					if got != want || r.Method != "POST" || r.Host != "shop.example.com" || r.URL.String() != "http://shop.example.com/a%2Fb?q=1" || r.Header.Get("X-A") != "1" {
						t.Errorf("got %q in %+v", got, r)
					}
				}))
				if primary, err := io.ReadAll(r.Body); string(primary) != want || err != nil {
					t.Errorf("primary read %q, %v", primary, err)
				}
				copied.Submit()
				copied.Submit() // must not send it twice
				expectStats(t, p, Stats{Sent: 1})
			})
		})
	}
}

func TestReadingExactlyTheKnownLengthIsComplete(t *testing.T) {
	inBubble(t, limits, func(t *testing.T, p *Pool) {
		r := httptest.NewRequest("POST", "/", strings.NewReader("12345"))
		copied := p.Tee(r, everything, http.NotFoundHandler())
		io.ReadFull(r.Body, make([]byte, 5)) // never sees EOF
		copied.Submit()
		expectStats(t, p, Stats{Sent: 1})
	})
}

func TestUnusableBodiesAreSkipped(t *testing.T) {
	long := strings.Repeat("x", 11)
	for name, tc := range map[string]struct {
		body io.Reader
		read int64
		want Stats
	}{
		"announced too large": {strings.NewReader(long), 11, Stats{TooLarge: 1}},
		"grows too large":     {onlyReader{strings.NewReader(long)}, 11, Stats{TooLarge: 1}},
		"not read fully":      {strings.NewReader("12345"), 3, Stats{Incomplete: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, limits, func(t *testing.T, p *Pool) {
				r := httptest.NewRequest("POST", "/", tc.body)
				copied := p.Tee(r, everything, http.NotFoundHandler())
				if n, err := io.CopyN(io.Discard, r.Body, tc.read); n != tc.read {
					t.Errorf("primary read %d bytes, %v", n, err)
				}
				copied.Submit()
				io.ReadAll(r.Body) // a late read must be harmless
				expectStats(t, p, tc.want)
			})
		})
	}
}

func TestMemoryIsBounded(t *testing.T) {
	cfg := limits
	cfg.MaxMemory = 10
	inBubble(t, cfg, func(t *testing.T, p *Pool) {
		release := make(chan struct{})
		send := func(body string) {
			r := httptest.NewRequest("POST", "/", strings.NewReader(body))
			copied := p.Tee(r, everything, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
			if got, _ := io.ReadAll(r.Body); string(got) != body {
				t.Errorf("primary read %q", got)
			}
			copied.Submit()
		}
		send("123456")
		send("12345") // 11 bytes in total
		send("1234")
		expectStats(t, p, Stats{MemoryFull: 1, BufferedBytes: 10})
		close(release)
		expectStats(t, p, Stats{Sent: 2, MemoryFull: 1}) // all memory is returned
	})
}
