package diff

import (
	"bytes"
	"errors"
	"flag"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// TestGolden compares primary.json and shadow.json in each fixture directory
// under its optional rules.yaml, and checks every output format.
func TestGolden(t *testing.T) {
	dirs, err := filepath.Glob("../../testdata/diff/*")
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	// Status, headers and latency do not fit into a body file.
	meta := map[string][2]Response{
		"everything": {
			{Status: 200, Header: http.Header{"Content-Type": {"application/json"}, "X-Cache": {"hit"}}, Latency: 12 * time.Millisecond},
			{Status: 500, Header: http.Header{"Content-Type": {"text/json"}, "X-Debug": {"1"}}, Latency: 95500 * time.Microsecond},
		},
	}
	for _, dir := range dirs {
		name := filepath.Base(dir)
		t.Run(name, func(t *testing.T) {
			read := func(file string) []byte {
				data, err := os.ReadFile(filepath.Join(dir, file))
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			c, err := LoadRules(filepath.Join(dir, "rules.yaml"))
			if errors.Is(err, fs.ErrNotExist) {
				c = new(Comparer)
			} else if err != nil {
				t.Fatal(err)
			}
			sides := meta[name]
			sides[0].Body, sides[1].Body = read("primary.json"), read("shadow.json")
			result := c.Compare(sides[0], sides[1])

			var asJSON, plain, color bytes.Buffer
			if err := errors.Join(WriteJSON(&asJSON, result), WriteHuman(&plain, result, false), WriteHuman(&color, result, true)); err != nil {
				t.Fatal(err)
			}
			for file, got := range map[string][]byte{"want.json": asJSON.Bytes(), "want.txt": plain.Bytes(), "want.color.txt": color.Bytes()} {
				if *update {
					if err := os.WriteFile(filepath.Join(dir, file), got, 0o644); err != nil {
						t.Fatal(err)
					}
				} else if want := read(file); !bytes.Equal(got, want) {
					t.Errorf("%s: got:\n%s\nwant:\n%s", file, got, want)
				}
			}
		})
	}
}

func TestHumanOutputIsSafeAndShort(t *testing.T) {
	var b bytes.Buffer
	WriteHuman(&b, api.DiffResult{Truncated: true, Differences: []api.Difference{
		{Part: api.PartBody, Path: "$", Kind: api.KindChanged, Primary: "\x1b[2J\u009b2J", Shadow: strings.Repeat("x", 1000)},
	}}, false)
	got := b.String()
	if strings.ContainsAny(got, "\x1b\u009b") {
		t.Errorf("control characters reached the terminal: %q", got)
	}
	if len(got) > 300 || !strings.Contains(got, "…") || !strings.HasPrefix(got, "more than 1 differences") {
		t.Errorf("got %q", got)
	}
}
