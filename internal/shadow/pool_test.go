package shadow

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

var limits = config.Shadowing{Workers: 1, Queue: 2, Drop: config.DropNewest, MaxMemory: 1 << 20, Timeout: time.Second}

// inBubble runs f with a pool on a fake clock. It fails if a worker outlives
// the pool's context.
func inBubble(t *testing.T, cfg config.Shadowing, f func(t *testing.T, p *Pool)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f(t, NewPool(ctx, cfg))
	})
}

func expectStats(t *testing.T, p *Pool, want Stats) {
	t.Helper()
	synctest.Wait()
	if got := p.Stats(); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func get(path string, target http.HandlerFunc) *job {
	return &job{route: &Route{Rule: everything, Target: target}, req: httptest.NewRequest("GET", path, nil)}
}

func TestWorkerSendsTheCopy(t *testing.T) {
	inBubble(t, limits, func(t *testing.T, p *Pool) {
		j := get("/x", func(w http.ResponseWriter, r *http.Request) {
			if body, _ := io.ReadAll(r.Body); string(body) != "data" || r.ContentLength != 4 || r.URL.Path != "/x" {
				t.Errorf("got %q, length %d, path %s", body, r.ContentLength, r.URL.Path)
			}
			w.WriteHeader(500) // still an answer
		})
		upload := httptest.NewRequest("POST", "/", strings.NewReader("data"))
		body := p.memory.Request(upload, 10)
		io.ReadAll(upload.Body)
		j.body, _ = body.Take()
		p.submit(j)
		expectStats(t, p, Stats{Sent: 1})
	})
}

func TestFullQueue(t *testing.T) {
	for drop, want := range map[string]string{config.DropNewest: "/1/2/3", config.DropOldest: "/1/4/5"} {
		t.Run(drop, func(t *testing.T) { testFullQueue(t, drop, want) })
	}
}

func testFullQueue(t *testing.T, drop, want string) {
	cfg := limits
	cfg.Drop = drop
	inBubble(t, cfg, func(t *testing.T, p *Pool) {
		var served []string
		target := func(_ http.ResponseWriter, r *http.Request) {
			time.Sleep(time.Millisecond)
			served = append(served, r.URL.Path)
		}
		for _, path := range []string{"/1", "/2", "/3", "/4", "/5"} {
			p.submit(get(path, target))
			synctest.Wait() // the worker holds /1, the queue /2 and /3
		}
		time.Sleep(time.Second)
		expectStats(t, p, Stats{Sent: 3, QueueFull: 2})
		if got := strings.Join(served, ""); got != want {
			t.Errorf("served %s, want %s", got, want)
		}
	})
}

func TestFailuresDoNotStopTheWorker(t *testing.T) {
	inBubble(t, limits, func(t *testing.T, p *Pool) {
		for _, target := range []http.HandlerFunc{
			func(http.ResponseWriter, *http.Request) { panic("bug") },
			func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
			func(w http.ResponseWriter, _ *http.Request) { w.(*response).ProxyError(errors.New("refused")) },
		} {
			p.submit(get("/", target))
			synctest.Wait()
		}
		p.submit(get("/", func(http.ResponseWriter, *http.Request) {}))
		expectStats(t, p, Stats{Sent: 1, Failed: 3})
	})
}

func TestTimeoutFreesTheWorker(t *testing.T) {
	inBubble(t, limits, func(t *testing.T, p *Pool) {
		p.submit(get("/", func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
			w.(*response).ProxyError(r.Context().Err())
		}))
		p.submit(get("/", func(http.ResponseWriter, *http.Request) {}))
		expectStats(t, p, Stats{Queued: 1})
		time.Sleep(time.Second)
		expectStats(t, p, Stats{Sent: 1, Failed: 1})
	})
}

func TestBodyIsUnreadableAfterClose(t *testing.T) {
	b := &sharedBody{data: bytes.NewReader([]byte("x"))}
	b.Close()
	if n, err := b.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Errorf("got %d, %v", n, err)
	}
}
