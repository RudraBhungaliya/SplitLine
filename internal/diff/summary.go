package diff

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

const maxTracked = 1000 // distinct kinds of differences

// Summary counts which differences are common over many responses. It holds no
// values, because they may be private. It is not safe for concurrent use.
type Summary struct {
	Responses int64 // that differed
	kinds     map[string]int64
}

var arrayIndex = regexp.MustCompile(`\.\d+\b`)

// Add counts a result that did not match.
func (s *Summary) Add(result api.DiffResult) {
	if s.kinds == nil {
		s.kinds = make(map[string]int64)
	}
	s.Responses++
	seen := make(map[string]bool) // count each kind once per response
	for _, d := range result.Differences {
		if d.Part == api.PartBody {
			d.Path = arrayIndex.ReplaceAllString(d.Path, ".*")
		}
		kind := Describe(d)
		if _, known := s.kinds[kind]; !seen[kind] && (known || len(s.kinds) < maxTracked) {
			seen[kind] = true
			s.kinds[kind]++
		}
	}
}

// Top lists the n most frequent differences, such as "body $.id changed (12)".
func (s *Summary) Top(n int) []string {
	kinds := slices.SortedFunc(maps.Keys(s.kinds), func(a, b string) int {
		return cmp.Or(cmp.Compare(s.kinds[b], s.kinds[a]), cmp.Compare(a, b))
	})
	top := []string{}
	for _, kind := range kinds[:min(len(kinds), n)] {
		top = append(top, fmt.Sprintf("%s (%d)", kind, s.kinds[kind]))
	}
	return top
}

// Describe names a difference, such as "body $.id changed", without its values.
func Describe(d api.Difference) string {
	return strings.Join(strings.Fields(fmt.Sprint(d.Part, " ", d.Path, " ", d.Kind)), " ")
}
