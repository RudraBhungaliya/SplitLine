// Package diff finds meaningful differences between two responses.
package diff

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/jsonpath"
	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

const (
	maxDifferences = 100 // beyond this, the responses are simply different
	maxExcerpt     = 200 // bytes of a non-JSON body shown in a difference
)

// Response is one side of a comparison.
type Response struct {
	Status  int
	Header  http.Header
	Body    []byte
	Latency time.Duration
	// BodyUnknown excludes the bodies, for example if one was too large to keep.
	BodyUnknown bool
}

// Comparer compares responses, leaving out what its rules expect. The zero value
// reports every difference. It is safe for concurrent use.
type Comparer struct {
	ignore    []jsonpath.Pattern
	unordered []jsonpath.Pattern
	masks     []*regexp.Regexp

	ignoreHeaders map[string]bool // canonical names
	latency       Latency
	wildcard      string // empty disables it
}

// WithWildcard returns a comparer for which a primary value of exactly this text
// equals anything. Recordings use it for values that were redacted.
func (c *Comparer) WithWildcard(text string) *Comparer {
	with := *c
	with.wildcard = text
	return &with
}

// Compare reports how shadow deviates from primary.
func (c *Comparer) Compare(primary, shadow Response) api.DiffResult {
	r := &run{Comparer: c, result: api.DiffResult{Differences: []api.Difference{}}}
	if primary.Status != shadow.Status {
		r.add(api.Difference{Part: api.PartStatus, Kind: api.KindChanged, Primary: primary.Status, Shadow: shadow.Status})
	}
	r.compareHeaders(primary.Header, shadow.Header)
	if !primary.BodyUnknown && !shadow.BodyUnknown {
		r.compareBodies(primary.Body, shadow.Body)
	}
	r.compareLatency(primary.Latency, shadow.Latency)
	r.result.Match = len(r.result.Differences) == 0
	return r.result
}

// run is the state of one comparison.
type run struct {
	*Comparer
	result api.DiffResult
}

func (r *run) add(d api.Difference) {
	if len(r.result.Differences) == maxDifferences {
		r.result.Truncated = true
		return
	}
	r.result.Differences = append(r.result.Differences, d)
}

func (r *run) addBody(path []string, kind api.Kind, primary, shadow any) {
	r.add(api.Difference{Part: api.PartBody, Path: jsonpath.Format(path), Kind: kind, Primary: primary, Shadow: shadow})
}

// compareBodies compares JSON by structure and anything else byte by byte.
func (r *run) compareBodies(primary, shadow []byte) {
	if bytes.Equal(primary, shadow) {
		return
	}
	p, pErr := parseJSON(primary)
	s, sErr := parseJSON(shadow)
	switch {
	case pErr == nil && sErr == nil:
		r.compareOptional(nil, p, s, true, true)
	case pErr != nil && sErr != nil:
		if r.mask(string(primary)) != r.mask(string(shadow)) {
			r.addBody(nil, api.KindChanged, excerpt(primary), excerpt(shadow))
		}
	default: // only one side is JSON
		r.addBody(nil, api.KindType, excerpt(primary), excerpt(shadow))
	}
}

func (r *run) compareValues(path []string, primary, shadow any) {
	if typeName(primary) != typeName(shadow) {
		r.addBody(path, api.KindType, primary, shadow)
		return
	}
	switch p := primary.(type) {
	case map[string]any:
		r.compareObjects(path, p, shadow.(map[string]any))
	case []any:
		if jsonpath.MatchAny(r.unordered, path) {
			r.compareUnordered(path, p, shadow.([]any))
		} else {
			r.compareArrays(path, p, shadow.([]any))
		}
	default:
		// Masking is slow, and most values are identical.
		if primary != shadow && r.scalar(primary) != r.scalar(shadow) {
			r.addBody(path, api.KindChanged, primary, shadow)
		}
	}
}

func (r *run) compareObjects(path []string, primary, shadow map[string]any) {
	keys := make(map[string]bool, len(primary))
	for k := range primary {
		keys[k] = true
	}
	for k := range shadow {
		keys[k] = true
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		p, inPrimary := primary[k]
		s, inShadow := shadow[k]
		r.compareOptional(child(path, k), p, s, inPrimary, inShadow)
	}
}

func (r *run) compareArrays(path []string, primary, shadow []any) {
	for i := range max(len(primary), len(shadow)) {
		var p, s any
		if i < len(primary) {
			p = primary[i]
		}
		if i < len(shadow) {
			s = shadow[i]
		}
		r.compareOptional(child(path, strconv.Itoa(i)), p, s, i < len(primary), i < len(shadow))
	}
}

// compareUnordered pairs equal elements first. What remains is paired in order,
// so that one changed element is reported as a change inside it.
func (r *run) compareUnordered(path []string, primary, shadow []any) {
	byForm := make(map[string][]int) // indexes of unpaired shadow elements
	for i, s := range shadow {
		form := r.canonical(child(path, strconv.Itoa(i)), s)
		byForm[form] = append(byForm[form], i)
	}
	var left []int
	for i, p := range primary {
		form := r.canonical(child(path, strconv.Itoa(i)), p)
		if same := byForm[form]; len(same) > 0 {
			byForm[form] = same[1:]
		} else {
			left = append(left, i)
		}
	}
	var right []int
	for _, indexes := range byForm {
		right = append(right, indexes...)
	}
	slices.Sort(right)
	for n := range max(len(left), len(right)) {
		switch {
		case n >= len(right):
			r.compareOptional(child(path, strconv.Itoa(left[n])), primary[left[n]], nil, true, false)
		case n >= len(left):
			r.compareOptional(child(path, strconv.Itoa(right[n])), nil, shadow[right[n]], false, true)
		default:
			r.compareOptional(child(path, strconv.Itoa(left[n])), primary[left[n]], shadow[right[n]], true, true)
		}
	}
}

// canonical renders v so that two values have the same form exactly when
// comparing them finds no difference.
func (c *Comparer) canonical(path []string, v any) string {
	switch v := v.(type) {
	case map[string]any:
		var b strings.Builder
		b.WriteByte('{')
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if at := child(path, k); !jsonpath.MatchAny(c.ignore, at) {
				b.WriteString(strconv.Quote(k) + ":" + c.canonical(at, v[k]) + ",")
			}
		}
		return b.String() + "}"
	case []any:
		var items []string
		for i, item := range v {
			if at := child(path, strconv.Itoa(i)); !jsonpath.MatchAny(c.ignore, at) {
				items = append(items, c.canonical(at, item))
			}
		}
		if jsonpath.MatchAny(c.unordered, path) {
			slices.Sort(items)
		}
		return "[" + strings.Join(items, ",") + "]"
	}
	return c.scalar(v)
}

// scalar renders a string, number, boolean or null after masking.
func (c *Comparer) scalar(v any) string {
	switch v := v.(type) {
	case string:
		return strconv.Quote(c.mask(v))
	case json.Number:
		if masked := c.mask(string(v)); masked != string(v) {
			return "number " + masked
		}
		return canonicalNumber(v)
	case bool:
		return strconv.FormatBool(v)
	}
	return "null"
}

func (r *run) compareOptional(path []string, primary, shadow any, inPrimary, inShadow bool) {
	switch {
	case jsonpath.MatchAny(r.ignore, path):
	case !inShadow:
		r.addBody(path, api.KindMissing, primary, nil)
	case !inPrimary:
		r.addBody(path, api.KindExtra, nil, shadow)
	case r.wildcard != "" && primary == any(r.wildcard):
	default:
		r.compareValues(path, primary, shadow)
	}
}

// child appends without sharing memory between siblings.
func child(path []string, key string) []string {
	return append(slices.Clip(path), key)
}

func typeName(v any) string {
	switch v.(type) {
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case json.Number:
		return "number"
	case bool:
		return "boolean"
	}
	return "null"
}

func parseJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber() // float64 would hide differences in large integers
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("data after the JSON value")
	}
	return v, nil
}

// canonicalNumber gives equal numbers the same form, so that 1, 1.0 and 10e-1
// match, without the rounding of float64.
func canonicalNumber(n json.Number) string {
	mantissa, exponent, _ := strings.Cut(strings.ToLower(string(n)), "e")
	exp, err := strconv.Atoi(exponent)
	if exponent != "" && err != nil {
		return string(n) // absurdly large exponent
	}
	sign := ""
	if mantissa[0] == '-' {
		sign, mantissa = "-", mantissa[1:]
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	trimmed := strings.TrimRight(digits, "0")
	if trimmed == "" {
		return "0"
	}
	return sign + trimmed + "e" + strconv.Itoa(exp-len(fraction)+len(digits)-len(trimmed))
}

func excerpt(body []byte) string {
	if len(body) > maxExcerpt {
		return strings.ToValidUTF8(string(body[:maxExcerpt]), "\uFFFD") + "…"
	}
	return strings.ToValidUTF8(string(body), "\uFFFD")
}
