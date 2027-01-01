package diff

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

// Headers that describe one connection or one moment, not the response. The
// body comparison already covers Content-Length.
var volatileHeaders = map[string]bool{
	"Age": true, "Connection": true, "Content-Length": true, "Date": true, "Keep-Alive": true,
	"Proxy-Authenticate": true, "Proxy-Authorization": true, "Proxy-Connection": true, "Te": true,
	"Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
}

func (r *run) compareHeaders(primary, shadow http.Header) {
	names := make(map[string]bool)
	for _, h := range []http.Header{primary, shadow} {
		for name := range h {
			if !volatileHeaders[name] && !r.ignoreHeaders[name] {
				names[name] = true
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		p, s := primary[name], shadow[name]
		d := api.Difference{Part: api.PartHeader, Path: name}
		switch {
		case s == nil:
			d.Kind, d.Primary = api.KindMissing, strings.Join(p, ", ")
		case p == nil:
			d.Kind, d.Shadow = api.KindExtra, strings.Join(s, ", ")
		case r.wildcard != "" && slices.Contains(p, r.wildcard):
			continue
		case !slices.EqualFunc(p, s, func(a, b string) bool { return r.mask(a) == r.mask(b) }):
			d.Kind, d.Primary, d.Shadow = api.KindChanged, strings.Join(p, ", "), strings.Join(s, ", ")
		default:
			continue
		}
		r.add(d)
	}
}

func (r *run) compareLatency(primary, shadow time.Duration) {
	exceeded := func(limit string) {
		r.add(api.Difference{Part: api.PartLatency, Path: limit, Kind: api.KindChanged, Primary: milliseconds(primary), Shadow: milliseconds(shadow)})
	}
	if limit := r.latency.MaxDeltaMS; limit > 0 && milliseconds(shadow-primary) > limit {
		exceeded("max_delta_ms")
	}
	if limit := r.latency.MaxRatio; limit > 0 && primary > 0 && float64(shadow)/float64(primary) > limit {
		exceeded("max_ratio")
	}
}

func milliseconds(d time.Duration) float64 {
	return float64(d.Round(time.Microsecond)) / float64(time.Millisecond)
}
