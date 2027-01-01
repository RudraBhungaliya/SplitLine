package proxy

import (
	"cmp"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/cassette"
	"github.com/RudraBhungaliya/SplitLine/internal/config"
	"github.com/RudraBhungaliya/SplitLine/internal/shadow"
)

// table is the routing table compiled from one configuration.
type table struct {
	cfg       *config.Config
	upstreams map[string]*upstream
	routes    []route            // most specific first
	recorder  *cassette.Recorder // nil while recording is off
}

type route struct {
	host     string // empty matches every host
	prefix   string
	timeout  time.Duration // zero means no limit
	upstream *upstream
	shadow   *shadow.Route // nil disables shadowing
}

func newTable(cfg *config.Config, upstreams map[string]*upstream) *table {
	t := &table{cfg: cfg, upstreams: upstreams}
	comparer, _ := cfg.Diff.Compile() // config.Validate has already compiled it
	for _, r := range cfg.Routes {
		compiled := route{host: r.Host, prefix: r.PathPrefix, timeout: r.Timeout, upstream: upstreams[r.Upstream]}
		if r.Shadow != nil {
			compiled.shadow = &shadow.Route{
				Name: r.Host + r.PathPrefix, Rule: r.Shadow, Target: upstreams[r.Shadow.Upstream], Comparer: comparer,
			}
		}
		t.routes = append(t.routes, compiled)
	}
	// A route for a specific host beats any-host routes; then the longest
	// prefix wins. File order does not matter.
	slices.SortFunc(t.routes, func(a, b route) int {
		if (a.host == "") != (b.host == "") {
			return cmp.Compare(len(b.host), len(a.host))
		}
		return cmp.Compare(len(b.prefix), len(a.prefix))
	})
	return t
}

// match returns the route for a request, or nil. hostport is the Host header.
func (t *table) match(hostport, path string) *route {
	host := (&url.URL{Host: hostport}).Hostname()
	for i := range t.routes {
		r := &t.routes[i]
		if (r.host == "" || strings.EqualFold(r.host, host)) && hasPathPrefix(path, r.prefix) {
			return r
		}
	}
	return nil
}

// hasPathPrefix matches whole segments: /api covers /api and /api/x, not /apix.
func hasPathPrefix(path, prefix string) bool {
	return strings.HasPrefix(path, prefix) &&
		(len(path) == len(prefix) || strings.HasSuffix(prefix, "/") || path[len(prefix)] == '/')
}
