package diff

import (
	"bytes"
	"slices"
	"testing"

	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

func TestSummary(t *testing.T) {
	var s Summary
	body := func(path string) api.Difference {
		return api.Difference{Part: api.PartBody, Path: path, Kind: api.KindChanged, Primary: "secret"}
	}
	s.Add(api.DiffResult{Differences: []api.Difference{body("$.items.0.id"), body("$.items.1.id"), body("$.a")}})
	s.Add(api.DiffResult{Differences: []api.Difference{body("$.items.7.id"), {Part: api.PartStatus, Kind: api.KindChanged}}})
	if want := []string{"body $.items.*.id changed (2)", "body $.a changed (1)", "status changed (1)"}; s.Responses != 2 || !slices.Equal(s.Top(5), want) {
		t.Errorf("got %d %q, want %q", s.Responses, s.Top(5), want)
	}
	var b bytes.Buffer
	for range 2 * maxTracked {
		b.WriteByte('x')
		s.Add(api.DiffResult{Differences: []api.Difference{body("$." + b.String())}})
	}
	if n := len(s.kinds); n != maxTracked {
		t.Errorf("tracks %d kinds", n)
	}
}
