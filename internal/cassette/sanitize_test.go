package cassette

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"strings"
	"testing"

	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

func sanitizer(t *testing.T, r Redact) *Sanitizer {
	t.Helper()
	s, err := r.Compile()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func gzipBytes(s string) string {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	gz.Write([]byte(s))
	gz.Close()
	return b.String()
}

// The defaults must keep a secret out of the file wherever clients put it.
func TestDefaultsKeepSecretsOffDisk(t *testing.T) {
	const secret = "hunter2"
	const jsonType = "application/json"
	header := func(name, value string) http.Header { return http.Header{name: {value}} }
	for name, req := range map[string]api.CassetteRequest{
		"authorization":  {Header: header("Authorization", "Bearer "+secret)},
		"cookie":         {Header: header("Cookie", "session="+secret)},
		"api key":        {Header: header("X-Api-Key", secret)},
		"query":          {URL: "/a?q=1&Access_Token=" + secret + "&z=2"},
		"escaped query":  {URL: "/a?%74oken=" + secret},
		"referer":        {Header: header("Referer", "https://x/?token="+secret+"#top")},
		"json":           {Header: header("Content-Type", jsonType), Body: []byte(`{"user":{"password":"` + secret + `"}}`)},
		"json array":     {Body: []byte(`[{"password":{"old":"` + secret + `"}}]`)},
		"json case":      {Body: []byte(`{"Password":"` + secret + `"}`)},
		"form case":      {Header: header("Content-Type", "application/x-www-form-urlencoded"), Body: []byte("PASSWORD=" + secret)},
		"form":           {Header: header("Content-Type", "application/x-www-form-urlencoded; charset=utf-8"), Body: []byte("user=a&password=" + secret)},
		"gzip":           {Header: header("Content-Encoding", "gzip"), Body: []byte(gzipBytes(`{"password":"` + secret + `"}`))},
		"malformed json": {Header: header("Content-Type", jsonType), Body: []byte(`{"password":"` + secret)},
		"multipart":      {Header: header("Content-Type", "multipart/form-data; boundary=x"), Body: []byte("--x\r\n\r\n" + secret)},
		"brotli":         {Header: header("Content-Encoding", "br"), Body: []byte(secret)},
	} {
		f := &api.CassetteFrame{Request: req, Response: api.CassetteResponse{Header: req.Header, Body: req.Body}}
		sanitizer(t, DefaultRedact()).Sanitize(f)
		if data := encode(t, f); bytes.Contains(data, []byte(secret)) {
			t.Errorf("%s: the secret was recorded", name)
		}
	}
}

func TestSanitizeKeepsTheRest(t *testing.T) {
	for name, tc := range map[string]struct{ contentType, body, want string }{
		"field":            {"application/json", `{"b":12345678901234567890,"a":{"password":1,"x":"<"}}`, `{"a":{"password":"[REDACTED]","x":"<"},"b":12345678901234567890}`},
		"nothing to clean": {"application/json", `{ "b": 1, "a": 2 }`, `{ "b": 1, "a": 2 }`},
		"form":             {"application/x-www-form-urlencoded", "a=%zz&password=x&b", "a=%zz&password=%5BREDACTED%5D&b"},
		"html":             {"text/html", "<p>password</p>", "<p>password</p>"},
	} {
		original := http.Header{"Content-Type": {tc.contentType}, "Content-Length": {"999"}, "Authorization": {"x"}}
		f := &api.CassetteFrame{Request: api.CassetteRequest{URL: "/p?a=1;b&c", Header: original, Body: []byte(tc.body)}}
		sanitizer(t, DefaultRedact()).Sanitize(f)
		if got := string(f.Request.Body); got != tc.want || f.Request.BodyOmitted || f.Request.URL != "/p?a=1;b&c" {
			t.Errorf("%s: got %q %+v", name, got, f.Request)
		}
		if original.Get("Authorization") != "x" || f.Request.Header.Get("Authorization") != Redacted {
			t.Errorf("%s: the live header was modified or the copy was not", name)
		}
	}
}

func TestStripAndCustomRules(t *testing.T) {
	f := &api.CassetteFrame{
		Request:  api.CassetteRequest{Header: http.Header{"X-Internal": {"1"}, "Authorization": {"kept"}}},
		Response: api.CassetteResponse{Header: http.Header{"Content-Encoding": {"gzip"}, "Content-Length": {"5"}}, Body: []byte(gzipBytes(`{"items":[{"ssn":1,"n":2}]}`))},
	}
	sanitizer(t, Redact{StripHeaders: []string{"x-internal"}, Fields: []string{"$.items.*.ssn"}}).Sanitize(f)
	if _, ok := f.Request.Header["X-Internal"]; ok || f.Request.Header.Get("Authorization") != "kept" {
		t.Errorf("got %v", f.Request.Header)
	}
	want := `{"items":[{"n":2,"ssn":"[REDACTED]"}]}`
	if h := f.Response.Header; string(f.Response.Body) != want || h.Get("Content-Encoding") != "" || h.Get("Content-Length") != "38" {
		t.Errorf("got %s %v", f.Response.Body, h)
	}
	if _, err := (Redact{Fields: []string{"ssn"}}).Compile(); err == nil || !strings.Contains(err.Error(), "fields[0]") {
		t.Errorf("got %v", err)
	}
}
