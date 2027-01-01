package proxy

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/RudraBhungaliya/SplitLine/internal/cassette"
	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

// recordedURLs reads every cassette in dir.
func recordedURLs(t *testing.T, dir string) (urls []string) {
	t.Helper()
	paths, _ := filepath.Glob(filepath.Join(dir, "*.slc"))
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		r, err := cassette.NewReader(f)
		for err == nil {
			frame, nextErr := r.Next()
			if err = nextErr; err == nil {
				urls = append(urls, frame.Request.Method+" "+frame.Request.URL+" "+string(frame.Request.Body))
			}
		}
	}
	return urls
}

func TestRecordingFollowsReloads(t *testing.T) {
	backend := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/abort" {
			panic(http.ErrAbortHandler)
		}
	})).URL
	with := func(enabled bool, timeoutRoute bool) *config.Config {
		cfg := testConfig(backend)
		cfg.Recording = cassette.DefaultRecording()
		cfg.Recording.Enabled = enabled
		if timeoutRoute {
			cfg.Routes = append(cfg.Routes, config.Route{PathPrefix: "/other", Upstream: "primary"})
		}
		return cfg
	}
	dir := t.TempDir()
	var live atomic.Pointer[config.Config]
	set := func(cfg *config.Config) { cfg.Recording.Dir = dir; live.Store(cfg) }
	set(with(false, false))
	h := New(t.Context(), live.Load)
	proxy := serve(t, h)
	send := func(path string) { status(t, "POST", proxy.URL+path, strings.NewReader("body")) }

	send("/off")
	set(with(true, false))
	send("/on?a=1")
	set(with(true, true)) // an unrelated change keeps the file
	send("/still-on")
	set(with(false, true))
	send("/off-again")
	h.closing.Wait()

	if got := strings.Join(recordedURLs(t, dir), ","); got != "POST /on?a=1 body,POST /still-on body" {
		t.Errorf("recorded %s", got)
	}
	if files, _ := os.ReadDir(dir); len(files) != 1 {
		t.Errorf("%d files", len(files))
	}
}

// A recording problem must never affect the traffic.
func TestRecordingFailureKeepsServing(t *testing.T) {
	cfg := testConfig(serve(t, &counter{status: 200}).URL)
	cfg.Recording = cassette.DefaultRecording()
	cfg.Recording.Enabled, cfg.Recording.Dir = true, "/dev/null/captures"
	if got := status(t, "GET", serve(t, New(t.Context(), fixed(cfg))).URL, nil); got != 200 {
		t.Errorf("got %d", got)
	}
}
