package diff

import (
	"fmt"
	"strings"
	"testing"

	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

// summary renders differences as "kind path" lines.
func summary(r api.DiffResult) string {
	var lines []string
	for _, d := range r.Differences {
		lines = append(lines, strings.TrimSpace(fmt.Sprintf("%s %s", d.Kind, d.Path)))
	}
	return strings.Join(lines, "\n")
}

func TestCompareBodies(t *testing.T) {
	for _, tc := range []struct{ name, primary, shadow, want string }{
		{"identical", `{"a":1}`, `{"a":1}`, ""},
		{"key order and spacing", `{"a":1,"b":2}`, `{ "b":2, "a":1 }`, ""},
		{"nested", `{"a":{"b":[{"c":1}]}}`, `{"a":{"b":[{"c":2}]}}`, "changed $.a.b.0.c"},
		{"missing and extra", `{"a":1,"b":2}`, `{"b":2,"c":3}`, "missing $.a\nextra $.c"},
		{"null is not missing", `{"a":null}`, `{}`, "missing $.a"},
		{"null to value", `{"a":null}`, `{"a":1}`, "type $.a"},
		{"types", `{"a":1,"b":[],"c":true}`, `{"a":"1","b":{},"c":true}`, "type $.a\ntype $.b"},
		{"array order", `[1,2]`, `[2,1]`, "changed $.0\nchanged $.1"},
		{"array length", `[1,2,3]`, `[1]`, "missing $.1\nmissing $.2"},
		{"scalars", `true`, `false`, "changed $"},
		{"equal numbers", `[1,1.0,100,0,-0.0,1.5e3]`, `[1.0,10e-1,1e2,0.0,0,1500]`, ""},
		{"large integers", `9007199254740993`, `9007199254740992`, "changed $"},
		{"huge exponents", `1e99999999999999999999`, `2e99999999999999999999`, "changed $"},
		{"sign", `-1`, `1`, "changed $"},
		{"odd keys", `{"a.b":1,"":2}`, `{"a.b":2,"":3}`, "changed $[\"\"]\nchanged $[\"a.b\"]"},

		{"both malformed, equal", `{"a":`, `{"a":`, ""},
		{"both malformed", `{"a":`, `{"b":`, "changed $"},
		{"shadow malformed", `{"a":1}`, `<html>`, "type $"},
		{"trailing data is malformed", `{"a":1}`, `{"a":1} x`, "type $"},
		{"shadow empty", `{"a":1}`, ``, "type $"},
		{"plain text", `hello`, `world`, "changed $"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := new(Comparer).Compare(Response{Body: []byte(tc.primary)}, Response{Body: []byte(tc.shadow)})
			if summary(got) != tc.want || got.Match != (tc.want == "") {
				t.Errorf("match %v, got:\n%s\nwant:\n%s", got.Match, summary(got), tc.want)
			}
		})
	}
}

func TestCompareStatus(t *testing.T) {
	got := new(Comparer).Compare(Response{Status: 200}, Response{Status: 500})
	if got.Match || len(got.Differences) != 1 || got.Differences[0] != (api.Difference{Part: api.PartStatus, Kind: api.KindChanged, Primary: 200, Shadow: 500}) {
		t.Errorf("got %+v", got)
	}
}

func TestOutputIsBounded(t *testing.T) {
	primary, shadow := strings.Repeat("1,", 500)+"1", strings.Repeat("2,", 500)+"2"
	got := new(Comparer).Compare(Response{Body: []byte("[" + primary + "]")}, Response{Body: []byte("[" + shadow + "]")})
	if len(got.Differences) != maxDifferences || !got.Truncated {
		t.Errorf("got %d differences, truncated %v", len(got.Differences), got.Truncated)
	}
	got = new(Comparer).Compare(Response{Body: []byte(strings.Repeat("a", 1000))}, Response{})
	if n := len(got.Differences[0].Primary.(string)); n > maxExcerpt+len("…") {
		t.Errorf("excerpt has %d bytes", n)
	}
}

func FuzzCompare(f *testing.F) {
	f.Add(`{"a":[1,-0.5e-3,null]}`, `{"a":[1.0,"x",true]}`)
	f.Fuzz(func(t *testing.T, a, b string) {
		c := new(Comparer)
		if !c.Compare(Response{Body: []byte(a)}, Response{Body: []byte(a)}).Match {
			t.Error("a body differs from itself")
		}
		if c.Compare(Response{Body: []byte(a)}, Response{Body: []byte(b)}).Match !=
			c.Compare(Response{Body: []byte(b)}, Response{Body: []byte(a)}).Match {
			t.Error("the comparison is not symmetric")
		}
	})
}
