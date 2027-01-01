package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// shop answers /items/<n> and echoes posted orders. Every answer has a unique
// request_id, as real services do.
type shop struct {
	wrongPrices bool        // a regression in every fourth item
	stuck       atomic.Bool // never answer
	serial      atomic.Int64

	mu       sync.Mutex
	received []string
}

func (s *shop) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if s.stuck.Load() {
		<-r.Context().Done()
		return
	}
	s.mu.Lock()
	s.received = append(s.received, fmt.Sprintf("%s %s %s", r.Method, r.RequestURI, body))
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	id := s.serial.Add(1)
	if r.Method == "POST" {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"request_id":%d,"order":%s}`, id, body)
		return
	}
	var item, price int
	fmt.Sscanf(r.URL.Path, "/items/%d", &item)
	if price = item * 10; s.wrongPrices && item%4 == 0 {
		price++
	}
	fmt.Fprintf(w, `{"request_id":%d,"item":%d,"price":%d}`, id, item, price)
}

// takeReceived returns the sorted requests since the last call.
func (s *shop) takeReceived() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	got := s.received
	s.received = nil
	slices.Sort(got)
	return got
}

// buy sends n requests, half of them orders, over eight connections. It checks
// each answer and returns the slowest time.
func buy(t *testing.T, url string, n int) time.Duration {
	t.Helper()
	var slowest atomic.Int64
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := worker; i < n; i += 8 {
				start := time.Now()
				var res *http.Response
				var err error
				want := fmt.Sprintf(`"item":%d,"price":%d}`, i, i*10)
				if i%2 == 0 {
					res, err = http.Get(fmt.Sprintf("%s/items/%d?page=1", url, i))
				} else {
					order := fmt.Sprintf(`{"n":%d}`, i)
					res, err = http.Post(url+"/orders", "application/json", strings.NewReader(order))
					want = `"order":` + order + "}"
				}
				if err != nil {
					t.Error(err)
					return
				}
				body, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil || !strings.HasSuffix(string(body), want) {
					t.Errorf("request %d: got %s, %v", i, body, err)
				}
				took := int64(time.Since(start))
				for old := slowest.Load(); took > old && !slowest.CompareAndSwap(old, took); old = slowest.Load() {
				}
			}
		})
	}
	wg.Wait()
	return time.Duration(slowest.Load())
}

// waitMetric scrapes until the metric has the value.
func waitMetric(t *testing.T, admin, metric string, want int) {
	t.Helper()
	var line string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		res, err := http.Get("http://" + admin + "/metrics")
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		for line = range strings.Lines(string(body)) {
			if strings.HasPrefix(line, metric+" ") {
				break
			}
		}
		if line == fmt.Sprintf("%s %d\n", metric, want) {
			return
		}
	}
	t.Errorf("got %q, want %s %d", line, metric, want)
}

// The whole workflow with the real commands: shadow production traffic to a
// staging server with a bug, survive staging getting stuck, and replay the
// recording against both.
func TestEndToEnd(t *testing.T) {
	const (
		total    = 200
		wrong    = 50 // items 0, 4, 8, ... 196
		workers  = 4
		queue    = 250
		overflow = 100
	)
	production, staging := &shop{}, &shop{wrongPrices: true}
	productionServer, stagingServer := httptest.NewServer(production), httptest.NewServer(staging)
	t.Cleanup(productionServer.Close)
	t.Cleanup(stagingServer.Close)
	dir, addr, admin := t.TempDir(), freeAddress(t), freeAddress(t)
	rules := filepath.Join(dir, "rules.yaml")
	if err := os.WriteFile(rules, []byte("ignore: [$.request_id]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "splitline.yaml")
	content := fmt.Sprintf(`
listen: %s
admin: %s
upstreams:
  - {name: production, targets: [%s]}
  - {name: staging, targets: [%s]}
routes:
  - path_prefix: /
    upstream: production
    shadow: {upstream: staging, sample_percent: 100}
shadowing: {workers: %d, queue: %d, timeout: 1m}
diff: {ignore: [$.request_id]}
recording: {enabled: true, dir: '%s'}
`, addr, admin, productionServer.URL, stagingServer.URL, workers, queue, filepath.Join(dir, "captures"))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	var sent []string
	t.Run("live", func(t *testing.T) { // the proxy stops, and completes the recording, at the end of the subtest
		startUp(t, path)
		eventually(t, http.DefaultClient, "http://"+admin+"/readyz", "ok\n")
		buy(t, "http://"+addr, total)
		waitMetric(t, admin, `splitline_diff_responses_total{result="drift"}`, wrong)
		waitMetric(t, admin, `splitline_diff_responses_total{result="match"}`, total-wrong)
		sent = production.takeReceived()
		if copies := staging.takeReceived(); len(sent) != total || !slices.Equal(copies, sent) {
			t.Errorf("staging got %d requests, production %d, or they differ", len(copies), len(sent))
		}

		staging.stuck.Store(true)
		defer staging.stuck.Store(false)
		n := workers + queue + overflow
		if slowest := buy(t, "http://"+addr, n); slowest > 5*time.Second { // staging would need a minute
			t.Errorf("stuck staging delayed production by %v", slowest)
		}
		waitMetric(t, admin, `splitline_shadow_dropped_total{reason="queue_full"}`, overflow)
		sent = append(sent, production.takeReceived()...)
		slices.Sort(sent)
		waitMetric(t, admin, `splitline_cassette_requests_total{result="written"}`, total+n)
	})

	files, _ := filepath.Glob(filepath.Join(dir, "captures", "*.slc"))
	if len(files) != 1 {
		t.Fatalf("recordings: %v", files)
	}
	replay := func(target string) (string, error) {
		return run(t, "replay", "-f", files[0], "--target", target, "--rate", "burst", "--concurrency", "8", "--diff", "--rules", rules)
	}
	out, err := replay(productionServer.URL)
	if err != nil || !strings.Contains(out, fmt.Sprintf("drift     0 of %d", len(sent))) {
		t.Errorf("production changed: %v\n%s", err, out)
	}
	if got := production.takeReceived(); !slices.Equal(got, sent) {
		t.Errorf("the replay sent %d requests, the clients %d, or they differ", len(got), len(sent))
	}
	out, err = replay(stagingServer.URL)
	// Every fourth item of both rounds, 0 to 196 and 0 to 352, is wrong.
	if want := fmt.Sprintf("drift     %d of %d", wrong+89, len(sent)); !errors.Is(err, errRegression) || !strings.Contains(out, want) || !strings.Contains(out, "body $.price changed") {
		t.Errorf("want %q, got %v\n%s", want, err, out)
	}
}
