package shadow

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/capture"
	"github.com/RudraBhungaliya/SplitLine/internal/diff"
	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

const (
	reportEvery = 10 * time.Second
	maxReported = 5
	maxRecent   = 10
)

// compare checks the answer of a copy against the primary's.
func (p *Pool) compare(j *job, w *capture.Response) {
	if j.primary == nil {
		return
	}
	limit := j.route.Rule.MaxBodyBytes
	result := j.route.Comparer.Compare(forDiff(j.primary, limit), forDiff(w, limit))
	if result.Match {
		p.matched.Add(1)
		return
	}
	p.drifted.Add(1)
	p.drift.add(j.route.Name, result, Drift{
		Time: time.Now(), Method: j.req.Method, Path: j.req.URL.Path, RequestID: j.req.Header.Get("X-Request-ID"),
		First: diff.Describe(result.Differences[0]), Differences: len(result.Differences),
	})
}

// Drift describes one shadow response that differed, without private values.
type Drift struct {
	Time         time.Time
	Method, Path string
	RequestID    string
	First        string // the first difference, such as "body $.id changed"
	Differences  int
}

// RecentDrifts returns the latest differing responses, oldest first.
func (p *Pool) RecentDrifts() []Drift {
	p.drift.mu.Lock()
	defer p.drift.mu.Unlock()
	return slices.Clone(p.drift.recent)
}

// drift collects differences between two log reports. Logging every difference
// would flood the log when staging misbehaves.
type drift struct {
	mu     sync.Mutex
	routes map[string]*diff.Summary
	recent []Drift
}

func (d *drift) add(route string, result api.DiffResult, latest Drift) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.recent) == maxRecent {
		d.recent = slices.Delete(d.recent, 0, 1)
	}
	d.recent = append(d.recent, latest)
	if d.routes == nil {
		d.routes = make(map[string]*diff.Summary)
	}
	if d.routes[route] == nil {
		d.routes[route] = new(diff.Summary)
	}
	d.routes[route].Add(result)
}

// report logs a summary at intervals, and a last one when ctx is done.
func (d *drift) report(ctx context.Context) {
	ticker := time.NewTicker(reportEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			d.log()
			return
		case <-ticker.C:
			d.log()
		}
	}
}

func (d *drift) log() {
	d.mu.Lock()
	routes := d.routes
	d.routes = nil
	d.mu.Unlock()
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		slog.Warn("shadow responses drifted", "route", name, "responses", routes[name].Responses, "most_common", routes[name].Top(maxReported))
	}
}
