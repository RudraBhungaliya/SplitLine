// Package tui shows the live state of the proxy in the terminal.
package tui

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/RudraBhungaliya/SplitLine/internal/balancer"
	"github.com/RudraBhungaliya/SplitLine/internal/circuit"
	"github.com/RudraBhungaliya/SplitLine/internal/proxy"
	"github.com/RudraBhungaliya/SplitLine/internal/shadow"
)

const (
	refresh = time.Second
	window  = 10 * time.Second // rates and percentiles cover this much time
)

var (
	bold = lipgloss.NewStyle().Bold(true)
	dim  = lipgloss.NewStyle().Faint(true)
	bad  = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)
)

// Run shows the dashboard until the user quits, which returns nil, or ctx is
// done. queue is the capacity of the shadow queue.
func Run(ctx context.Context, p *proxy.Handler, address string, queue int, log *Log) error {
	m := &model{proxy: p, address: address, queue: queue, log: log, started: time.Now()}
	m.sample(m.started)
	_, err := tea.NewProgram(m, tea.WithContext(ctx), tea.WithoutSignalHandler()).Run()
	if ctx.Err() != nil {
		return nil
	}
	return err
}

type model struct {
	proxy         *proxy.Handler
	address       string
	queue         int
	log           *Log
	started       time.Time
	width, height int
	samples       []sample // oldest first, covering the window
}

type sample struct {
	at       time.Time
	requests int64 // of clients
	errors   int64 // of those, answered with 5xx
	stats    proxy.Stats
}

func (m *model) sample(now time.Time) {
	s := sample{at: now, stats: m.proxy.Stats()}
	count := func(statuses map[int]int64) {
		for status, n := range statuses {
			s.requests += n
			if status >= 500 {
				s.errors += n
			}
		}
	}
	count(s.stats.Rejected)
	for _, u := range s.stats.Upstreams {
		count(u.Statuses)
	}
	m.samples = append(m.samples, s)
	for now.Sub(m.samples[0].at) > window {
		m.samples = m.samples[1:]
	}
}

type tick time.Time

func nextTick() tea.Cmd { return tea.Tick(refresh, func(t time.Time) tea.Msg { return tick(t) }) }

func (m *model) Init() tea.Cmd { return nextTick() }

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tick:
		m.sample(time.Time(msg))
		return m, nextTick()
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.KeyPressMsg:
		if s := msg.String(); s == "q" || s == "ctrl+c" {
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m *model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	return v
}

func (m *model) render() string {
	first, last := m.samples[0], m.samples[len(m.samples)-1]
	seconds := max(last.at.Sub(first.at).Seconds(), 1)
	var b strings.Builder

	fmt.Fprintf(&b, "%s  %s  up %v  %s\n\n", bold.Render("SplitLine"), m.address,
		last.at.Sub(m.started).Round(time.Second), dim.Render("q stops the proxy"))
	requests, errors := last.requests-first.requests, last.errors-first.errors
	fmt.Fprintf(&b, "%.1f req/s  ", float64(requests)/seconds)
	errorRate := fmt.Sprintf("%.1f%% server errors", 100*float64(errors)/float64(max(requests, 1)))
	b.WriteString(highlight(errorRate, errors > 0) + dim.Render(fmt.Sprintf("  last %v", window)) + "\n\n")

	earlier := make(map[string]balancer.Latencies)
	for _, u := range first.stats.Upstreams {
		for _, t := range u.Targets {
			earlier[u.Name+" "+t.URL] = t.Latencies
		}
	}
	b.WriteString(bold.Render(fmt.Sprintf("%-32s %9s %9s %9s %9s  %s", "UPSTREAM", "REQ/S", "P50", "P95", "P99", "CIRCUIT")) + "\n")
	for _, u := range last.stats.Upstreams {
		var all balancer.Latencies
		var targets strings.Builder
		for _, t := range u.Targets {
			recent := t.Latencies.Since(earlier[u.Name+" "+t.URL])
			if recent.Count() < 0 { // a reload replaced the target
				recent = t.Latencies
			}
			all = all.Add(recent)
			state := highlight(t.Circuit.String(), t.Circuit != circuit.Closed)
			if !t.Healthy {
				state += " " + bad.Render("unhealthy")
			}
			targets.WriteString(row("  "+t.URL, recent, seconds) + "  " + state + "\n")
		}
		b.WriteString(row(u.Name, all, seconds) + "\n" + targets.String())
	}

	s := m.proxy.ShadowStats()
	fmt.Fprintf(&b, "\n%s  queue %s  answered %d  failed %d  matched %d  %s\n", bold.Render("SHADOW"),
		highlight(fmt.Sprintf("%d/%d", s.Queued, m.queue), s.Queued >= m.queue), s.Sent, s.Failed, s.Matched,
		highlight(fmt.Sprintf("drifted %d", s.Drifted), s.Drifted > 0))
	fmt.Fprintf(&b, "%s  too large %d  incomplete %d\n",
		highlight(fmt.Sprintf("dropped: queue full %d  memory full %d", s.QueueFull, s.MemoryFull), s.QueueFull+s.MemoryFull > 0),
		s.TooLarge, s.Incomplete)
	if r := m.proxy.Recorded(); r.Frames.Load()+r.Dropped.Load()+r.Skipped.Load() > 0 {
		fmt.Fprintf(&b, "%s  %d requests  %.1f MiB  dropped %d  skipped %d\n", bold.Render("RECORDING"),
			r.Frames.Load(), float64(r.Bytes.Load())/(1<<20), r.Dropped.Load(), r.Skipped.Load())
	}

	drifts := m.proxy.RecentDrifts()
	if len(drifts) > 0 {
		b.WriteString("\n" + bold.Render("RECENT DRIFT") + "\n")
	}
	for i := len(drifts) - 1; i >= 0; i-- {
		b.WriteString(driftLine(drifts[i]) + "\n")
	}
	if lines := m.log.tail(); len(lines) > 0 {
		b.WriteString("\n" + bold.Render("LOG") + "\n")
		for _, line := range lines {
			b.WriteString(printable(line) + "\n")
		}
	}
	// Longer lines would wrap and push the top off the screen.
	return lipgloss.NewStyle().MaxWidth(m.width).MaxHeight(m.height).Render(strings.TrimSuffix(b.String(), "\n"))
}

func row(name string, l balancer.Latencies, seconds float64) string {
	show := func(p float64) string {
		d := l.Percentile(p)
		if d == 0 {
			return "-"
		}
		return fmt.Sprintf("%.1fms", d.Seconds()*1000)
	}
	return fmt.Sprintf("%-32s %9.1f %9s %9s %9s", printable(name), float64(l.Count())/seconds, show(50), show(95), show(99))
}

func driftLine(d shadow.Drift) string {
	line := fmt.Sprintf("%s  %s %s  %s", d.Time.Format(time.TimeOnly), d.Method, d.Path, d.First)
	if d.Differences > 1 {
		line += fmt.Sprintf(" and %d more", d.Differences-1)
	}
	return printable(line + "  " + d.RequestID)
}

func highlight(s string, alert bool) string {
	if alert {
		return bad.Render(s)
	}
	return s
}

// printable keeps request data from sending control codes to the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, s)
}
