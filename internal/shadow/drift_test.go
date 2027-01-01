package shadow

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
	"github.com/RudraBhungaliya/SplitLine/internal/diff"
	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

// client receives the primary response. httptest.ResponseRecorder does not fit,
// because it takes a 1xx status for the final one.
type client struct {
	bytes.Buffer
	header http.Header
}

func (c *client) WriteHeader(int) {}
func (c *client) Header() http.Header {
	if c.header == nil {
		c.header = make(http.Header)
	}
	return c.header
}

func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints) // must not count as the status
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

func gzipped(level int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		gz, _ := gzip.NewWriterLevel(w, level)
		io.WriteString(gz, body)
		gz.Close()
	}
}

func TestCompareWithPrimary(t *testing.T) {
	comparer, err := diff.Rules{Ignore: []string{"$.ts"}}.Compile()
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", 200)
	for name, tc := range map[string]struct {
		primary, shadow http.HandlerFunc
		want            Stats
	}{
		"equal":           {answer(200, `{"a":1,"ts":1}`), answer(200, `{"ts":2,"a":1}`), Stats{Sent: 1, Matched: 1}},
		"body":            {answer(200, `{"a":1}`), answer(200, `{"a":2}`), Stats{Sent: 1, Drifted: 1}},
		"status":          {answer(200, ``), answer(500, ``), Stats{Sent: 1, Drifted: 1}},
		"too large":       {answer(200, long), answer(200, long+"y"), Stats{Sent: 1, Matched: 1}},
		"large, status":   {answer(200, long), answer(404, long), Stats{Sent: 1, Drifted: 1}},
		"gzip levels":     {gzipped(1, `{"a": 1, "ts": 1}`), gzipped(9, `{"a": 1, "ts": 2}`), Stats{Sent: 1, Matched: 1}},
		"gzip difference": {gzipped(1, `{"a": 1}`), gzipped(1, `{"a": 2}`), Stats{Sent: 1, Drifted: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, limits, func(t *testing.T, p *Pool) {
				primary := func(w http.ResponseWriter, r *http.Request) {
					tc.primary(implicitOK{w}, r)
				}
				r := httptest.NewRequest("GET", "/", nil)
				c := p.Tee(r, &Route{Name: "/", Rule: &config.Shadow{SamplePercent: 100, MaxBodyBytes: 100}, Target: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					tc.shadow(implicitOK{w}, r)
				}), Comparer: comparer})
				client := &client{}
				primary(c.Observe(client), r)
				c.Finish()
				c.Submit()
				expectStats(t, p, tc.want) // also checks that all memory is returned
				if client.Len() == 0 && name != "status" {
					t.Error("the client got no body")
				}
			})
		})
	}
}

// implicitOK sends the status explicitly before the body, as ReverseProxy does.
type implicitOK struct{ http.ResponseWriter }

func (w implicitOK) Write(p []byte) (int, error) {
	w.ResponseWriter.WriteHeader(200)
	return w.ResponseWriter.Write(p)
}

func TestAbortedPrimaryIsNotCompared(t *testing.T) {
	inBubble(t, limits, func(t *testing.T, p *Pool) {
		c := teeTo(p, httptest.NewRequest("GET", "/", nil), everything, answer(200, "other"))
		answer(200, "partial")(c.Observe(&client{}), nil)
		c.Submit() // without Finish
		expectStats(t, p, Stats{Sent: 1})
	})
}

func TestDriftSummary(t *testing.T) {
	var d drift
	body := func(path string) api.Difference {
		return api.Difference{Part: api.PartBody, Path: path, Kind: api.KindChanged, Primary: "secret"}
	}
	d.add("/", api.DiffResult{Differences: []api.Difference{body("$.items.0.id"), body("$.items.1.id"), body("$.a")}})
	d.add("/", api.DiffResult{Differences: []api.Difference{body("$.items.7.id"), {Part: api.PartStatus, Kind: api.KindChanged}}})
	got := d.routes["/"]
	if want := []string{"body $.items.*.id changed (2)", "body $.a changed (1)", "status changed (1)"}; got.responses != 2 || !slices.Equal(got.top(), want) {
		t.Errorf("got %d %q, want %q", got.responses, got.top(), want)
	}
	var b bytes.Buffer
	for range 2 * maxTracked {
		b.WriteByte('x')
		d.add("/", api.DiffResult{Differences: []api.Difference{body("$." + b.String())}})
	}
	if n := len(got.kinds); n != maxTracked {
		t.Errorf("tracks %d kinds", n)
	}
}
