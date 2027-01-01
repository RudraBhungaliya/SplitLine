package shadow

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/capture"
	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

const (
	reportEvery = 10 * time.Second
	maxTracked  = 1000 // distinct differences per report
	maxReported = 5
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
	p.drift.add(j.route.Name, result)
}

// drift collects differences between two log reports. Logging every difference
// would flood the log when staging misbehaves.
type drift struct {
	mu     sync.Mutex
	routes map[string]*routeDrift
}

type routeDrift struct {
	responses int64
	kinds     map[string]int64 // by description, without values: they may be private
}

var arrayIndex = regexp.MustCompile(`\.\d+\b`)

func (d *drift) add(route string, result api.DiffResult) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.routes == nil {
		d.routes = make(map[string]*routeDrift)
	}
	r := d.routes[route]
	if r == nil {
		r = &routeDrift{kinds: make(map[string]int64)}
		d.routes[route] = r
	}
	r.responses++
	seen := make(map[string]bool) // count each kind once per response
	for _, diff := range result.Differences {
		path := diff.Path
		if diff.Part == api.PartBody {
			path = arrayIndex.ReplaceAllString(path, ".*")
		}
		kind := string(diff.Part) + " " + string(diff.Kind)
		if path != "" {
			kind = string(diff.Part) + " " + path + " " + string(diff.Kind)
		}
		if _, known := r.kinds[kind]; !seen[kind] && (known || len(r.kinds) < maxTracked) {
			seen[kind] = true
			r.kinds[kind]++
		}
	}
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
		slog.Warn("shadow responses drifted", "route", name, "responses", routes[name].responses, "most_common", routes[name].top())
	}
}

// top lists the most frequent differences, such as "body $.id changed (12)".
func (r *routeDrift) top() []string {
	kinds := slices.SortedFunc(maps.Keys(r.kinds), func(a, b string) int {
		return cmp.Or(cmp.Compare(r.kinds[b], r.kinds[a]), cmp.Compare(a, b))
	})
	var top []string
	for _, kind := range kinds[:min(len(kinds), maxReported)] {
		top = append(top, fmt.Sprintf("%s (%d)", kind, r.kinds[kind]))
	}
	return top
}
