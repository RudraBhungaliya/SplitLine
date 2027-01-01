// Package jsonpath locates values inside JSON documents.
package jsonpath

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Pattern is a compiled path such as $.items.*.id. A * stands for one key or
// index, or part of a key; ** stands for any number of them.
type Pattern []segment

type segment struct {
	anyDepth bool           // **
	glob     *regexp.Regexp // nil compares literal
	literal  string
}

// Parse accepts the paths that Format returns, and also
// the JSONPath forms $.items[0] and $.items[*].
func Parse(source string) (Pattern, error) {
	rest, ok := strings.CutPrefix(source, "$")
	if !ok {
		return nil, errors.New("must start with $")
	}
	var p Pattern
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

// Match reports whether the pattern covers exactly this path.
func (p Pattern) Match(path []string) bool {
	for i, s := range p {
		if s.anyDepth {
			for skip := range len(path) + 1 {
				if p[i+1:].Match(path[skip:]) {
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

// MatchAny reports whether any pattern covers path.
func MatchAny(patterns []Pattern, path []string) bool {
	for _, p := range patterns {
		if p.Match(path) {
			return true
		}
	}
	return false
}

var plainKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Format writes a path so that Parse reads it back.
func Format(path []string) string {
	var b strings.Builder
	b.WriteByte('$')
	for _, key := range path {
		if plainKey.MatchString(key) {
			b.WriteString("." + key)
		} else {
			quoted, _ := json.Marshal(key) // a string always encodes
			b.WriteString("[" + string(quoted) + "]")
		}
	}
	return b.String()
}
