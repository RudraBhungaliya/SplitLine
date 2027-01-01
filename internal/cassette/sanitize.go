package cassette

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/RudraBhungaliya/SplitLine/internal/jsonpath"
	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

// Redacted replaces private values in recordings.
const Redacted = "[REDACTED]"

const maxInflated = 16 << 20 // bytes of a decompressed body

// Redact lists what must not reach the disk. Names ignore case.
type Redact struct {
	Headers      []string `yaml:"headers"`       // values are replaced
	StripHeaders []string `yaml:"strip_headers"` // removed entirely
	Query        []string `yaml:"query"`         // URL parameters
	Fields       []string `yaml:"fields"`        // paths in JSON and form bodies
}

// DefaultRedact covers common credentials.
func DefaultRedact() Redact {
	return Redact{
		Headers: []string{"Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie", "X-API-Key", "X-Auth-Token"},
		Query:   []string{"access_token", "api_key", "apikey", "token", "password"},
		Fields:  []string{"$.**.password", "$.**.secret", "$.**.access_token", "$.**.refresh_token"},
	}
}

// Sanitizer removes private data from frames. It is safe for concurrent use.
type Sanitizer struct {
	headers, strip, query map[string]bool // lower case
	fields                []jsonpath.Pattern
}

// Compile checks the rules and reports every problem.
func (r Redact) Compile() (*Sanitizer, error) {
	set := func(names []string) map[string]bool {
		m := make(map[string]bool)
		for _, name := range names {
			m[strings.ToLower(name)] = true
		}
		return m
	}
	s := &Sanitizer{headers: set(r.Headers), strip: set(r.StripHeaders), query: set(r.Query)}
	var errs []error
	for i, source := range r.Fields {
		p, err := jsonpath.Parse(strings.ToLower(source))
		if err != nil {
			errs = append(errs, fmt.Errorf("fields[%d]: path %q: %w", i, source, err))
		}
		s.fields = append(s.fields, p)
	}
	return s, errors.Join(errs...)
}

// Sanitize cleans f. The headers and bodies that f had before are not modified,
// because live traffic may share them.
func (s *Sanitizer) Sanitize(f *api.CassetteFrame) {
	f.Request.URL = s.cleanURL(f.Request.URL)
	s.cleanMessage(&f.Request.Header, &f.Request.Body, &f.Request.BodyOmitted)
	s.cleanMessage(&f.Response.Header, &f.Response.Body, &f.Response.BodyOmitted)
}

func (s *Sanitizer) cleanMessage(header *http.Header, body *[]byte, omitted *bool) {
	h := make(http.Header, len(*header))
	for name, values := range *header {
		lower := strings.ToLower(name)
		if s.strip[lower] {
			continue
		}
		cleaned := make([]string, len(values))
		for i, v := range values {
			switch {
			case s.headers[lower]:
				v = Redacted
			case lower == "referer" || lower == "location": // may repeat a secret query
				v = s.cleanURL(v)
			}
			cleaned[i] = v
		}
		h[name] = cleaned
	}
	*header = h
	if len(*body) == 0 {
		return
	}
	cleaned, ok := s.cleanBody(h, *body)
	if !ok {
		// Dropping a body that cannot be checked is safer than leaking it.
		*body, *omitted = nil, true
		return
	}
	*body = cleaned
	if h.Get("Content-Length") != "" {
		h.Set("Content-Length", strconv.Itoa(len(cleaned)))
	}
}

// cleanBody returns false if the body may hold fields that it cannot find.
func (s *Sanitizer) cleanBody(h http.Header, body []byte) ([]byte, bool) {
	switch strings.ToLower(h.Get("Content-Encoding")) {
	case "", "identity":
	case "gzip":
		gz, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, false
		}
		if body, err = io.ReadAll(io.LimitReader(gz, maxInflated+1)); err != nil || len(body) > maxInflated {
			return nil, false
		}
		h.Del("Content-Encoding")
	default:
		return body, len(s.fields) == 0
	}
	if len(s.fields) == 0 {
		return body, true
	}

	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err == nil && !dec.More() {
		cleaned, changed := s.cleanValue(nil, v)
		if !changed {
			return body, true // keeps the original formatting
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(cleaned); err != nil {
			return nil, false
		}
		return bytes.TrimSuffix(b.Bytes(), []byte("\n")), true
	}
	contentType := strings.ToLower(h.Get("Content-Type"))
	switch {
	case strings.Contains(contentType, "json"), strings.HasPrefix(contentType, "multipart/"):
		return nil, false
	case strings.HasPrefix(contentType, "application/x-www-form-urlencoded"):
		return []byte(cleanPairs(string(body), func(key string) bool {
			return jsonpath.MatchAny(s.fields, []string{strings.ToLower(key)})
		})), true
	}
	return body, true
}

func (s *Sanitizer) cleanValue(path []string, v any) (cleaned any, changed bool) {
	if jsonpath.MatchAny(s.fields, path) {
		return Redacted, true
	}
	child := func(key string, value any) any {
		value, c := s.cleanValue(append(path[:len(path):len(path)], strings.ToLower(key)), value)
		changed = changed || c
		return value
	}
	switch v := v.(type) {
	case map[string]any:
		for k, value := range v {
			v[k] = child(k, value)
		}
	case []any:
		for i, value := range v {
			v[i] = child(strconv.Itoa(i), value)
		}
	}
	return v, changed
}

func (s *Sanitizer) cleanURL(raw string) string {
	path, query, ok := strings.Cut(raw, "?")
	if !ok || len(s.query) == 0 {
		return raw
	}
	query, fragment, hasFragment := strings.Cut(query, "#")
	query = cleanPairs(query, func(key string) bool { return s.query[strings.ToLower(key)] })
	if hasFragment {
		query += "#" + fragment
	}
	return path + "?" + query
}

// cleanPairs redacts values in key=value&key=value text and leaves the rest as
// it is, even if it is malformed.
func cleanPairs(text string, private func(key string) bool) string {
	pairs := strings.Split(text, "&")
	for i, pair := range pairs {
		raw, _, _ := strings.Cut(pair, "=")
		key, err := url.QueryUnescape(raw)
		if err != nil {
			key = raw
		}
		if private(key) {
			pairs[i] = raw + "=" + url.QueryEscape(Redacted)
		}
	}
	return strings.Join(pairs, "&")
}
