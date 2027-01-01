package main

import (
	"bytes"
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
		"up -c splitline.yaml",
		"replay -f capture.slc --target http://localhost:8081 --rate 10x",
		"diff -a primary.json -b shadow.json --rules rules.yaml",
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
