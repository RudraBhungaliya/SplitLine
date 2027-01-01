package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	root := newRootCmd()
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func TestVersion(t *testing.T) {
	out, err := run(t, "version")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "splitline ") {
		t.Errorf("got %q", out)
	}
}

func TestValidate(t *testing.T) {
	out, err := run(t, "validate", "-c", "../../testdata/splitline.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if want := "../../testdata/splitline.yaml: valid (2 upstreams, 2 routes, 2 ignore rules)\n"; out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestValidateRejectsBadConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(path, []byte("listen: nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "validate", "-c", path); err == nil || !strings.Contains(err.Error(), "listen: ") {
		t.Errorf("got %v", err)
	}
}

// The exact command lines listed in CLAUDE.md must parse, and must not report
// success before they do anything.
func TestPlannedCommands(t *testing.T) {
	for _, line := range []string{
		"replay -f capture.slc --target http://localhost:8081 --rate 10x",
	} {
		if _, err := run(t, strings.Fields(line)...); err == nil || !strings.Contains(err.Error(), "not implemented yet") {
			t.Errorf("%s: got %v", line, err)
		}
	}
}

func TestCAInit(t *testing.T) {
	dir := t.TempDir()
	if out, err := run(t, "ca", "init", "--dir", dir); err != nil || !strings.Contains(out, filepath.Join(dir, "ca.pem")) {
		t.Fatalf("got %q, %v", out, err)
	}
	if _, err := run(t, "ca", "init", "--dir", dir); err == nil {
		t.Error("a second run must not replace the CA")
	}
}

func TestDiff(t *testing.T) {
	dir := "../../testdata/diff/filtered/"
	args := []string{"diff", "-a", dir + "primary.json", "-b", dir + "shadow.json"}
	out, err := run(t, append(args, "--rules", dir+"rules.yaml")...)
	if !errors.Is(err, errRegression) || out != "1 difference\n~ body $.total: 2 → 3\n" {
		t.Errorf("got %q, %v", out, err)
	}
	if out, err = run(t, append(args, "--format", "json")...); !errors.Is(err, errRegression) || !strings.HasPrefix(out, "{") {
		t.Errorf("got %q, %v", out, err)
	}
	if out, err = run(t, "diff", "-a", dir+"primary.json", "-b", dir+"primary.json"); err != nil || out != "responses match\n" {
		t.Errorf("got %q, %v", out, err)
	}
}

func TestDiffTrouble(t *testing.T) {
	good := "../../testdata/diff/match/primary.json"
	for _, args := range [][]string{
		{"diff", "-a", good},
		{"diff", "-a", good, "-b", "absent.json"},
		{"diff", "-a", good, "-b", good, "--rules", "absent.yaml"},
		{"diff", "-a", good, "-b", good, "--format", "xml"},
	} {
		if _, err := run(t, args...); err == nil || errors.Is(err, errRegression) {
			t.Errorf("%v: got %v", args, err)
		}
	}
}
