package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/cassette"
	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

// record writes a cassette of GET requests, one for each path, all answered
// with 200 and body.
func record(t *testing.T, started time.Time, body string, paths ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "capture.slc")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w, err := cassette.NewWriter(f, started)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if _, err := w.Write(&api.CassetteFrame{
			Request: api.CassetteRequest{Method: "GET", URL: p, Header: http.Header{"Authorization": {cassette.Redacted}}},
			Response: api.CassetteResponse{Status: 200, Body: []byte(body),
				Header: http.Header{"Content-Type": {"application/json"}, "Set-Cookie": {cassette.Redacted}}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func replayTarget(t *testing.T, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "fresh=1")
		switch {
		case r.URL.Path == "/private" && r.Header.Get("Authorization") != "Bearer new":
			w.WriteHeader(401)
		case r.URL.Path == "/500":
			w.WriteHeader(500)
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestReplayVerdict(t *testing.T) {
	const recorded = `{"token":"[REDACTED]","ts":1,"n":1}`
	rules := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(rules, []byte("ignore: [$.ts]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	same, changed := `{"token":"abc","ts":2,"n":1}`, `{"token":"abc","ts":2,"n":2}`
	for _, tc := range []struct {
		name, body string
		paths      []string
		args       []string
		pass       bool
		want       string
	}{
		{"without diff", changed, []string{"/", "/a"}, nil, true, "sent      2 requests"},
		{"new server error", same, []string{"/", "/500"}, nil, false, "5xx       1 that"},
		{"equal under rules", same, []string{"/"}, []string{"--diff", "--rules", rules}, true, "drift     0 of 1"},
		{"drift", changed, []string{"/", "/a"}, []string{"--diff", "--rules", rules}, false, "drift     2 of 2 responses differ\n          body $.n changed (2)\nFAIL"},
		{"credentials", same, []string{"/private"}, []string{"--diff", "--rules", rules, "--header", "Authorization: Bearer new"}, true, "200: 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"replay", "-f", record(t, time.Now(), recorded, tc.paths...), "--target", replayTarget(t, tc.body), "--rate", "10x"}, tc.args...)
			out, err := run(t, args...)
			if (err == nil) != tc.pass || (!tc.pass && !errors.Is(err, errRegression)) || !strings.Contains(out, tc.want) {
				t.Errorf("got %v:\n%s", err, out)
			}
			out, err = run(t, append(args, "--format", "json")...)
			var v struct{ Pass bool }
			if jsonErr := json.Unmarshal([]byte(out), &v); jsonErr != nil || v.Pass != tc.pass || (err == nil) != tc.pass {
				t.Errorf("json: got %v, %v:\n%s", err, jsonErr, out)
			}
		})
	}
}

func TestReplayUnreachableTargetFails(t *testing.T) {
	out, err := run(t, "replay", "-f", record(t, time.Now(), "", "/"), "--target", "http://127.0.0.1:1")
	if !errors.Is(err, errRegression) || !strings.Contains(out, "errors    1, first: ") {
		t.Errorf("got %v:\n%s", err, out)
	}
}

func TestReplayRotatedFiles(t *testing.T) {
	now := time.Now()
	target := replayTarget(t, "")
	out, err := run(t, "replay", "-f", record(t, now.Add(100*time.Millisecond), "", "/2"), "-f", record(t, now, "", "/1"), "--target", target)
	if err != nil || !strings.Contains(out, "sent      2 requests in 1") { // at least 100ms apart
		t.Errorf("got %v:\n%s", err, out)
	}
}

func TestReplayDamagedFiles(t *testing.T) {
	target := replayTarget(t, "")
	good := record(t, time.Now(), "", "/1", "/2")
	data, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	write := func(data []byte) string {
		path := filepath.Join(t.TempDir(), "damaged.slc")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	out, err := run(t, "replay", "-f", write(data[:len(data)-1]), "--target", target)
	if err != nil || !strings.Contains(out, "warning: ") || !strings.Contains(out, "sent      1 requests") {
		t.Errorf("truncated: got %v:\n%s", err, out)
	}
	data[len(data)-1] ^= 1
	if _, err := run(t, "replay", "-f", write(data), "--target", target); !errors.Is(err, cassette.ErrCorrupt) {
		t.Errorf("corrupt: got %v", err)
	}
}

func TestReplayTrouble(t *testing.T) {
	good := record(t, time.Now(), "", "/")
	for _, args := range [][]string{
		{"--target", "http://x"},
		{"-f", good},
		{"-f", "absent.slc", "--target", "http://x"},
		{"-f", "../../go.mod", "--target", "http://x"},
		{"-f", good, "--target", "localhost:80"},
		{"-f", good, "--target", "http://x", "--rate", "fast"},
		{"-f", good, "--target", "http://x", "--rules", "r.yaml"},
		{"-f", good, "--target", "http://x", "--header", "secret"},
		{"-f", good, "--target", "http://x", "--concurrency", "0"},
		{"-f", record(t, time.Now(), ""), "--target", "http://x"},
	} {
		if _, err := run(t, append([]string{"replay"}, args...)...); err == nil || errors.Is(err, errRegression) {
			t.Errorf("%v: got %v", args, err)
		}
	}
}
