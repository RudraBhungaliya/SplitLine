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
