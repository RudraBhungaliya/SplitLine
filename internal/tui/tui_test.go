package tui

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/RudraBhungaliya/SplitLine/internal/config"
	"github.com/RudraBhungaliya/SplitLine/internal/proxy"
)

var style = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func screen(m *model) string { return style.ReplaceAllString(m.render(), "") }

func TestDashboard(t *testing.T) {
	answer := func(body string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	cfg := &config.Config{
		Timeouts:  config.Timeouts{Connect: time.Second, ResponseHeader: time.Second, Idle: time.Second},
		Shadowing: config.Shadowing{Workers: 1, Queue: 100, Drop: config.DropNewest, MaxMemory: 1 << 20, Timeout: time.Second},
		Upstreams: []config.Upstream{
			{Name: "production", Targets: []string{answer(`{"n":1}`)}},
			{Name: "staging", Targets: []string{answer(`{"n":2}`)}},
			{Name: "gone", Targets: []string{"http://127.0.0.1:1"}, CircuitBreaker: &config.CircuitBreaker{Failures: 1, Cooldown: time.Hour}},
		},
		Routes: []config.Route{
			{PathPrefix: "/", Upstream: "production", Shadow: &config.Shadow{Upstream: "staging", SamplePercent: 100, MaxBodyBytes: 100}},
			{PathPrefix: "/gone", Upstream: "gone"},
		},
	}
	h := proxy.New(t.Context(), func() *config.Config { return cfg })
	send := func(path string) {
		r := httptest.NewRequest("GET", "/", nil)
		r.URL.Path = path
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	start := time.Now()
	log := NewLog(nil)
	m := &model{proxy: h, address: ":8080", queue: 100, log: log, started: start}
	send("/") // before the window
	m.sample(start)
	m.Update(tea.WindowSizeMsg{Width: 200, Height: 100})
	if got := screen(m); !strings.Contains(got, "0.0 req/s  0.0% server errors") {
		t.Errorf("idle:\n%s", got)
	}

	for range 18 {
		send("/")
	}
	send("/gone")
	send("/\x1b[2J")
	for deadline := time.Now().Add(5 * time.Second); h.ShadowStats().Drifted < 20 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	fmt.Fprintln(log, "a log line")
	m.Update(tick(start.Add(2 * time.Second)))
	got := screen(m)
	for _, want := range []string{
		"up 2s", "10.0 req/s  5.0% server errors", "open", "closed", "queue 0/100  answered 20  failed 0  matched 0  drifted 20",
		"GET /?[2J  body $.n changed", "a log line",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing", want)
		}
	}
	if row := strings.Fields(got[strings.Index(got, "production"):]); row[1] != "9.5" || !strings.HasSuffix(row[2], "ms") {
		t.Errorf("production: %v", row[:5])
	}
	if t.Failed() {
		t.Logf("screen:\n%s", got)
	}

	m.Update(tea.WindowSizeMsg{Width: 40, Height: 5})
	lines := strings.Split(screen(m), "\n")
	for _, line := range lines {
		if lipgloss.Width(line) > 40 {
			t.Errorf("line of %d columns: %s", lipgloss.Width(line), line)
		}
	}
	if len(lines) != 5 {
		t.Errorf("%d lines", len(lines))
	}

	m.Update(tick(start.Add(time.Minute)))
	if len(m.samples) != 1 {
		t.Errorf("%d samples are left after the window", len(m.samples))
	}
}

func TestQuitKeys(t *testing.T) {
	for _, key := range []tea.KeyPressMsg{{Code: 'q', Text: "q"}, {Code: 'c', Mod: tea.ModCtrl}} {
		if _, cmd := new(model).Update(key); cmd == nil || cmd() != (tea.QuitMsg{}) {
			t.Errorf("%v does not quit", key)
		}
	}
	if _, cmd := new(model).Update(tea.KeyPressMsg{Code: 'x', Text: "x"}); cmd != nil {
		t.Error("x quits")
	}
}

func TestLog(t *testing.T) {
	log := NewLog(nil)
	for n := range 10 {
		fmt.Fprintln(log, n)
	}
	var out bytes.Buffer
	log.Forward(&out)
	fmt.Fprintln(log, "last")
	if got := strings.Join(log.tail(), " "); got != "3 4 5 6 7 8 9 last" || out.String() != "last\n" {
		t.Errorf("got %q and %q", got, out.String())
	}
}
