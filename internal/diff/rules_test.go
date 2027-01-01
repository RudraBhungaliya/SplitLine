package diff

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRules(t *testing.T) {
	const (
		idA, idB     = `"6f1c2a34-0000-4000-8000-000000000001"`, `"6F1C2A34-0000-4000-8000-000000000002"`
		timeA, timeB = `"2027-01-01T10:00:00Z"`, `"2027-01-01 10:00:01.5+05:30"`
	)
	for _, tc := range []struct {
		name            string
		rules           Rules
		primary, shadow string
		want            string
	}{
		{"exact path", Rules{Ignore: []string{"$.meta.timestamp"}}, `{"meta":{"timestamp":1,"v":1}}`, `{"meta":{"timestamp":2,"v":2}}`, "changed $.meta.v"},
		{"any index", Rules{Ignore: []string{"$.items.*.id"}}, `{"items":[{"id":1,"n":1},{"id":2}]}`, `{"items":[{"id":3,"n":1},{}]}`, ""},
		{"brackets", Rules{Ignore: []string{"$.items[*].id", "$.list[0]"}}, `{"items":[{"id":1}],"list":[1,1]}`, `{"items":[{"id":2}],"list":[2,2]}`, "changed $.list.1"},
		{"part of a key", Rules{Ignore: []string{"$.*_at"}}, `{"created_at":1,"at":1}`, `{"created_at":2,"at":2}`, "changed $.at"},
		{"any depth", Rules{Ignore: []string{"$.**.etag"}}, `{"etag":1,"a":{"b":[{"etag":1}]}}`, `{"etag":2,"a":{"b":[{"etag":2}]}}`, ""},
		{"whole subtree", Rules{Ignore: []string{"$.meta"}}, `{"meta":{"a":{"b":1}}}`, `{}`, ""},
		{"one level only", Rules{Ignore: []string{"$.*"}}, `[1]`, `[2]`, ""},
		{"everything", Rules{Ignore: []string{"$"}}, `1`, `"x"`, ""},
		{"quoted key", Rules{Ignore: []string{`$["a.b"]["*"]`}}, `{"a.b":{"*":1,"c":1}}`, `{"a.b":{"*":2,"c":2}}`, `changed $["a.b"].c`},

		{"mask", Rules{Mask: []string{`req-\d+`}}, `["req-1 ok","req-1 ok"]`, `["req-22 ok","req-22 bad"]`, "changed $.1"},
		{"mask numbers", Rules{Mask: []string{`^17\d{8}$`}}, `[1700000000,5]`, `[1799999999,6]`, "changed $.1"},
		{"mask plain text", Rules{Mask: []string{`\d+ms`}}, `took 5ms`, `took 12ms`, ""},
		{"mask keeps the type", Rules{Mask: []string{`.*`}}, `1`, `"1"`, "type $"},
		{"presets", Rules{Presets: []string{"uuid", "timestamp"}}, `[` + idA + `,` + timeA + `]`, `[` + idB + `,` + timeB + `]`, ""},
		{"presets differ from each other", Rules{Presets: []string{"uuid", "timestamp"}}, idA, timeA, "changed $"},
		{"preset against other text", Rules{Presets: []string{"uuid"}}, idA, `"none"`, "changed $"},
		{"dates are data", Rules{Presets: []string{"timestamp"}}, `"2027-01-01"`, `"2027-01-02"`, "changed $"},

		{"unordered", Rules{Unordered: []string{"$.tags"}}, `{"tags":["a","b","b"]}`, `{"tags":["b","a","b"]}`, ""},
		{"unordered counts duplicates", Rules{Unordered: []string{"$"}}, `["a","b","b"]`, `["a","a","b"]`, "changed $.2"},
		{"unordered change inside", Rules{Unordered: []string{"$"}}, `[{"id":1,"n":1},{"id":2,"n":2}]`, `[{"id":2,"n":9},{"id":1,"n":1}]`, "changed $.1.n"},
		{"unordered lengths", Rules{Unordered: []string{"$"}}, `[1,2]`, `[3,2,1,4]`, "extra $.0\nextra $.3"},
		{"unordered with other rules", Rules{Unordered: []string{"$", "$.*.tags"}, Ignore: []string{"$.*.id"}, Presets: []string{"uuid"}},
			`[{"id":1,"u":` + idA + `,"tags":[1,2]},{"id":2}]`, `[{"id":3},{"id":4,"u":` + idB + `,"tags":[2,1.0]}]`, ""},
		{"other arrays stay ordered", Rules{Unordered: []string{"$.tags"}}, `{"list":[1,2]}`, `{"list":[2,1]}`, "changed $.list.0\nchanged $.list.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := tc.rules.Compile()
			if err != nil {
				t.Fatal(err)
			}
			if got := summary(c.Compare(Response{Body: []byte(tc.primary)}, Response{Body: []byte(tc.shadow)})); got != tc.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

func TestInvalidRules(t *testing.T) {
	_, err := Rules{
		Ignore:    []string{"meta.id", "$..id", "$.a[0", `$["a"x`, "$x"},
		Unordered: []string{"/tags"},
		Mask:      []string{"("},
		Presets:   []string{"email"},
	}.Compile()
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"ignore[0]", "ignore[1]", "ignore[2]", "ignore[3]", "ignore[4]", "unordered[0]", "mask[0]", "presets[0]"} {
		if !strings.Contains(err.Error(), want+": ") {
			t.Errorf("%s is not reported in: %v", want, err)
		}
	}
}

func TestLoadRules(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"valid":   {"ignore: [$.meta.timestamp]\nmask: ['^a$']\npresets: [uuid, timestamp]\nunordered: [$.tags]\n", ""},
		"empty":   {"", ""},
		"unknown": {"ignored: [$.a]\n", "ignored"},
		"invalid": {"presets: [nope]\n", "presets[0]"},
	} {
		path := filepath.Join(t.TempDir(), "rules.yaml")
		if err := os.WriteFile(path, []byte(tc.yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := LoadRules(path)
		if tc.want == "" && (err != nil || c == nil) {
			t.Errorf("%s: %v", name, err)
		}
		if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), path)) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// Every reported path must work as an ignore rule for that difference.
func FuzzReportedPathsAreValidRules(f *testing.F) {
	f.Add(`{"a.b":{"*":[1]},"]\"":1}`, `{"a.b":{"*":[2]},"]\"":2}`)
	f.Fuzz(func(t *testing.T, a, b string) {
		p, s := Response{Body: []byte(a)}, Response{Body: []byte(b)}
		first := new(Comparer).Compare(p, s)
		var rules Rules
		for _, d := range first.Differences {
			rules.Ignore = append(rules.Ignore, d.Path)
		}
		c, err := rules.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if got := c.Compare(p, s); !first.Truncated && !got.Match && len(got.Differences) > 0 && jsonBodies(a, b) {
			t.Errorf("still reported: %s", summary(got))
		}
	})
}

func jsonBodies(bodies ...string) bool {
	for _, b := range bodies {
		if _, err := parseJSON([]byte(b)); err != nil {
			return false
		}
	}
	return true
}

func TestWildcard(t *testing.T) {
	c := new(Comparer).WithWildcard("***")
	primary := Response{Header: http.Header{"Set-Cookie": {"***"}}, Body: []byte(`{"token":"***","gone":"***","n":1}`)}
	shadow := Response{Header: http.Header{"Set-Cookie": {"a=1"}}, Body: []byte(`{"token":{"v":1},"n":"***"}`)}
	if got := summary(c.Compare(primary, shadow)); got != "missing $.gone\ntype $.n" {
		t.Errorf("got:\n%s", got)
	}
}
