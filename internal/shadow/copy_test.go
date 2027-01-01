package shadow

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
	"github.com/RudraBhungaliya/SplitLine/internal/diff"
)

var everything = &config.Shadow{SamplePercent: 100, MaxBodyBytes: 10}

func teeTo(p *Pool, r *http.Request, rule *config.Shadow, target http.Handler) *Copy {
	return p.Tee(r, &Route{Name: "/", Rule: rule, Target: target, Comparer: new(diff.Comparer)})
}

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
				copied := teeTo(p, r, everything, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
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
		copied := teeTo(p, r, everything, http.NotFoundHandler())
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
				copied := teeTo(p, r, everything, http.NotFoundHandler())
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
			copied := teeTo(p, r, everything, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
			if got, _ := io.ReadAll(r.Body); string(got) != body {
				t.Errorf("primary read %q", got)
			}
			copied.Submit()
		}
		send("123456")
		send("12345") // 11 bytes in total
		send("1234")
		expectStats(t, p, Stats{MemoryFull: 1, Queued: 1, BufferedBytes: 10})
		close(release)
		expectStats(t, p, Stats{Sent: 2, MemoryFull: 1}) // all memory is returned
	})
}

func TestSelection(t *testing.T) {
	canary := &config.Shadow{SamplePercent: 100, MatchHeaders: map[string]string{"x-canary": "yes"}}
	for _, tc := range []struct {
		name   string
		rule   *config.Shadow
		header http.Header
		want   bool
	}{
		{"everything", everything, nil, true},
		{"upgrade", everything, http.Header{"Upgrade": {"websocket"}}, false},
		{"header missing", canary, nil, false},
		{"header differs", canary, http.Header{"X-Canary": {"no"}}, false},
		{"header matches", canary, http.Header{"X-Canary": {"no", "yes"}}, true},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header = tc.header
		if got := selected(r, tc.rule); got != tc.want {
			t.Errorf("%s: got %v", tc.name, got)
		}
	}
}

func TestSampling(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	hits := 0
	for range 100_000 {
		if selected(r, &config.Shadow{SamplePercent: 25}) {
			hits++
		}
	}
	if hits < 24_000 || hits > 26_000 { // over 7 standard deviations
		t.Errorf("selected %d of 100000 at 25%%", hits)
	}
}

func TestSetHeadersOnlyOnTheCopy(t *testing.T) {
	inBubble(t, limits, func(t *testing.T, p *Pool) {
		rule := *everything
		rule.SetHeaders = map[string]string{"x-shadow": "1", "X-Env": "staging"}
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("X-Env", "production")
		teeTo(p, r, &rule, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Shadow") != "1" || r.Header.Get("X-Env") != "staging" {
				t.Errorf("copy has %v", r.Header)
			}
		})).Submit()
		expectStats(t, p, Stats{Sent: 1})
		if len(r.Header) != 1 || r.Header.Get("X-Env") != "production" {
			t.Errorf("original has %v", r.Header)
		}
	})
}
