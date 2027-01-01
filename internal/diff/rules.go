package diff

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Rules describe expected differences, which a comparison then leaves out.
type Rules struct {
	// Ignore skips values by path, including everything below them. A * stands
	// for one key or index, or part of a key; ** stands for any number of them.
	Ignore []string `yaml:"ignore"`
	// Mask blanks out the parts of strings and numbers that match a regular
	// expression before they are compared.
	Mask []string `yaml:"mask"`
	// Presets are named masks: uuid and timestamp.
	Presets []string `yaml:"presets"`
	// Unordered lists the paths of arrays whose order does not matter.
	Unordered []string `yaml:"unordered"`
	// IgnoreHeaders adds to the headers that are never compared.
	IgnoreHeaders []string `yaml:"ignore_headers"`
	Latency       Latency  `yaml:"latency"`
}

// Latency limits how much slower the shadow may be. Exceeding either limit is a
// difference. Zero disables a limit.
type Latency struct {
	MaxDeltaMS float64 `yaml:"max_delta_ms"` // shadow minus primary
	MaxRatio   float64 `yaml:"max_ratio"`    // shadow divided by primary
}

var presets = map[string]*regexp.Regexp{
	"uuid": regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`),
	// ISO 8601 with a time. A plain date is more likely data than noise.
	"timestamp": regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[Tt ]\d{2}:\d{2}(:\d{2}([.,]\d+)?)?([Zz]|[+-]\d{2}:?\d{2})?$`),
}

// LoadRules reads and compiles a YAML rules file.
func LoadRules(path string) (*Comparer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true) // a misspelled key must not silently disable a rule
	var rules Rules
	if err := dec.Decode(&rules); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c, err := rules.Compile()
	if err != nil {
		return nil, fmt.Errorf("%s: invalid rules:\n%w", path, err)
	}
	return c, nil
}

// Compile checks the rules and reports every problem.
func (r Rules) Compile() (*Comparer, error) {
	c := &Comparer{latency: r.Latency, ignoreHeaders: make(map[string]bool)}
	var errs []error
	for _, name := range r.IgnoreHeaders {
		c.ignoreHeaders[http.CanonicalHeaderKey(name)] = true
	}
	// Written as negations so that NaN is rejected too.
	if d := r.Latency.MaxDeltaMS; !(d >= 0) {
		errs = append(errs, fmt.Errorf("latency: max_delta_ms %v must not be negative", d))
	}
	if q := r.Latency.MaxRatio; q != 0 && !(q >= 1) {
		errs = append(errs, fmt.Errorf("latency: max_ratio %v must be at least 1", q))
	}
	patterns := func(field string, sources []string) (compiled []pattern) {
		for i, source := range sources {
			p, err := parsePattern(source)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s[%d]: path %q: %w", field, i, source, err))
			}
			compiled = append(compiled, p)
		}
		return compiled
	}
	c.ignore = patterns("ignore", r.Ignore)
	c.unordered = patterns("unordered", r.Unordered)
	for i, source := range r.Mask {
		re, err := regexp.Compile(source)
		if err != nil {
			errs = append(errs, fmt.Errorf("mask[%d]: %w", i, err))
		}
		c.masks = append(c.masks, re)
	}
	for i, name := range r.Presets {
		re := presets[name]
		if re == nil {
			errs = append(errs, fmt.Errorf("presets[%d]: %q must be uuid or timestamp", i, name))
		}
		c.masks = append(c.masks, re)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return c, nil
}

// pattern is a compiled path such as $.items.*.id.
type pattern []segment

type segment struct {
	anyDepth bool           // **
	glob     *regexp.Regexp // nil compares literal
	literal  string
}

// parsePattern accepts the paths that differences are reported with, and also
// the JSONPath forms $.items[0] and $.items[*].
func parsePattern(source string) (pattern, error) {
	rest, ok := strings.CutPrefix(source, "$")
	if !ok {
		return nil, errors.New("must start with $")
	}
	var p pattern
	for rest != "" {
		var key string
		switch {
		case strings.HasPrefix(rest, `["`):
			dec := json.NewDecoder(strings.NewReader(rest[1:]))
			if err := dec.Decode(&key); err != nil {
				return nil, err
			}
			rest = rest[1+dec.InputOffset():]
			if !strings.HasPrefix(rest, "]") {
				return nil, errors.New("missing ]")
			}
			rest = rest[1:]
			p = append(p, segment{literal: key}) // a quoted * is no wildcard
			continue
		case rest[0] == '[':
			if key, rest, ok = strings.Cut(rest[1:], "]"); !ok {
				return nil, errors.New("missing ]")
			}
		case rest[0] == '.':
			rest = rest[1:]
			end := strings.IndexAny(rest, ".[")
			if end < 0 {
				end = len(rest)
			}
			key, rest = rest[:end], rest[end:]
		default:
			return nil, fmt.Errorf("expected . or [ before %q", rest)
		}
		switch {
		case key == "":
			return nil, errors.New("contains an empty key; use ** to match any depth")
		case key == "**":
			p = append(p, segment{anyDepth: true})
		case strings.Contains(key, "*"):
			glob := "(?s)^" + strings.ReplaceAll(regexp.QuoteMeta(key), `\*`, ".*") + "$"
			p = append(p, segment{glob: regexp.MustCompile(glob)})
		default:
			p = append(p, segment{literal: key})
		}
	}
	return p, nil
}

func (p pattern) match(path []string) bool {
	for i, s := range p {
		if s.anyDepth {
			for skip := range len(path) + 1 {
				if p[i+1:].match(path[skip:]) {
					return true
				}
			}
			return false
		}
		if len(path) == 0 || (s.glob == nil && s.literal != path[0]) || (s.glob != nil && !s.glob.MatchString(path[0])) {
			return false
		}
		path = path[1:]
	}
	return len(path) == 0
}

func matchAny(patterns []pattern, path []string) bool {
	for _, p := range patterns {
		if p.match(path) {
			return true
		}
	}
	return false
}

// mask replaces every masked part with a marker that names the rule, so that
// text matched by different rules still differs.
func (c *Comparer) mask(text string) string {
	for i, re := range c.masks {
		text = re.ReplaceAllLiteralString(text, fmt.Sprintf("\x00mask%d\x00", i))
	}
	return text
}
