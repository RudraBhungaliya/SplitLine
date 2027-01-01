package cassette

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

func testRecording(t *testing.T) Recording {
	cfg := DefaultRecording()
	cfg.Enabled = true
	cfg.Dir = filepath.Join(t.TempDir(), "new", "captures")
	return cfg
}

func newRecorder(t *testing.T, cfg Recording) (*Recorder, *Counters) {
	t.Helper()
	counters := new(Counters)
	r, err := NewRecorder(cfg, counters)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r, counters
}

// exchange passes one request through the recorder as the proxy does.
func exchange(r *Recorder, path, reqBody, resBody string) {
	req := httptest.NewRequest("POST", path, strings.NewReader(reqBody))
	req.Header.Set("Authorization", "secret")
	e := r.Capture(req)
	w := e.Observe(httptest.NewRecorder())
	io.Copy(io.Discard, req.Body)
	w.Header().Set("X-Answer", "1")
	w.WriteHeader(http.StatusCreated)
	io.WriteString(w, resBody)
	e.Submit(true)
}

// readDir returns the frames of each file in order.
func readDir(t *testing.T, dir string) (files [][]*api.CassetteFrame) {
	t.Helper()
	paths, _ := filepath.Glob(filepath.Join(dir, "*.slc"))
	slices.Sort(paths)
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is readable by others: %v, %v", path, info.Mode(), err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		frames, err := decode(data)
		if err != io.EOF {
			t.Errorf("%s: %v", path, err)
		}
		files = append(files, frames)
	}
	return files
}

func TestRecorderWritesSanitizedTraffic(t *testing.T) {
	cfg := testRecording(t)
	r, counters := newRecorder(t, cfg)
	exchange(r, "/a?token=x", `{"password":"x"}`, "answer")
	r.Close()
	files := readDir(t, cfg.Dir)
	if len(files) != 1 || len(files[0]) != 1 {
		t.Fatalf("got %v", files)
	}
	f := files[0][0]
	if f.Request.URL != "/a?token=%5BREDACTED%5D" || f.Request.Header.Get("Authorization") != Redacted || string(f.Request.Body) != `{"password":"[REDACTED]"}` ||
		f.Response.Status != 201 || f.Response.Header.Get("X-Answer") != "1" || string(f.Response.Body) != "answer" {
		t.Errorf("got %+v", f)
	}
	if counters.Frames.Load() != 1 || counters.Bytes.Load() == 0 || r.memory.Used() != 0 {
		t.Errorf("frames %d, bytes %d, memory %d", counters.Frames.Load(), counters.Bytes.Load(), r.memory.Used())
	}
	exchange(r, "/late", "", "") // must neither panic nor block
	if counters.Dropped.Load() != 1 {
		t.Errorf("dropped %d", counters.Dropped.Load())
	}
}

func TestRotationAndFileLimit(t *testing.T) {
	cfg := testRecording(t)
	cfg.MaxFileBytes, cfg.MaxFiles = 1, 3 // every frame fills a file
	r, counters := newRecorder(t, cfg)
	for n := range 5 {
		exchange(r, fmt.Sprintf("/%d", n), "", "")
	}
	r.Close()
	var got []string
	for _, frames := range readDir(t, cfg.Dir) {
		for _, f := range frames {
			got = append(got, f.Request.URL)
		}
		got = append(got, "|")
	}
	if strings.Join(got, "") != "/0|/1|/2|" || counters.Dropped.Load() != 2 {
		t.Errorf("got %v, dropped %d", got, counters.Dropped.Load())
	}
}

func TestDataReachesTheDiskWhileRecording(t *testing.T) {
	cfg := testRecording(t)
	r, _ := newRecorder(t, cfg)
	exchange(r, "/", "", "")
	for deadline := time.Now().Add(5 * time.Second); len(readDir(t, cfg.Dir)[0]) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("nothing was flushed")
		}
	}
}

func TestUnusableExchangesAreSkipped(t *testing.T) {
	cfg := testRecording(t)
	cfg.MaxBodyBytes = 10
	r, counters := newRecorder(t, cfg)
	exchange(r, "/", strings.Repeat("x", 11), "") // request too large
	exchange(r, "/kept", "", strings.Repeat("x", 11))
	aborted := r.Capture(httptest.NewRequest("GET", "/", nil))
	aborted.Submit(false)
	r.Close()
	frames := readDir(t, cfg.Dir)[0]
	if len(frames) != 1 || !frames[0].Response.BodyOmitted || counters.Skipped.Load() != 2 {
		t.Errorf("got %d frames, skipped %d", len(frames), counters.Skipped.Load())
	}
}

func TestConcurrentRecording(t *testing.T) {
	cfg := testRecording(t)
	cfg.MaxFileBytes, cfg.MaxFiles = 5_000, 1000
	r, counters := newRecorder(t, cfg)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				exchange(r, "/", "request", "response")
			}
		})
	}
	time.AfterFunc(10*time.Millisecond, r.Close) // closing races with traffic
	wg.Wait()
	r.Close()
	total := 0
	for _, frames := range readDir(t, cfg.Dir) {
		total += len(frames)
	}
	if written := counters.Frames.Load(); int64(total) != written || written+counters.Dropped.Load() != 800 {
		t.Errorf("%d frames on disk, %d counted, %d dropped", total, written, counters.Dropped.Load())
	}
	if used := r.memory.Used(); used != 0 {
		t.Errorf("%d bytes were never returned", used)
	}
}

func TestRecorderStartErrors(t *testing.T) {
	cfg := testRecording(t)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Dir = filepath.Join(blocker, "captures")
	if _, err := NewRecorder(cfg, new(Counters)); err == nil {
		t.Error("expected an error")
	}
	if err := (Recording{MaxBodyBytes: maxPayload, Redact: Redact{Fields: []string{"x"}}}).Validate(); err == nil ||
		strings.Count(err.Error(), "\n") != 4 {
		t.Errorf("got %v", err)
	}
}
