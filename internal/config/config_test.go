package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sample = "../../testdata/splitline.yaml"

func TestLoadSample(t *testing.T) {
	cfg, err := Load(sample)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":8080" || len(cfg.Upstreams) != 2 || len(cfg.Routes) != 2 || len(cfg.Diff.Ignore) != 2 {
		t.Errorf("unexpected config: %+v", cfg)
	}
	if s := cfg.Routes[0].Shadow; s == nil || s.Upstream != "staging" || s.SamplePercent != 25 || s.MaxBodyBytes != defaultMaxBodyBytes {
		t.Errorf("unexpected shadow: %+v", s)
	}
	if u := cfg.Upstreams[0]; u.Balance != EWMA || u.Retries != 1 || *u.CircuitBreaker != (CircuitBreaker{5, 10 * time.Second}) ||
		*u.HealthCheck != (HealthCheck{"/healthz", 5 * time.Second, time.Second}) {
		t.Errorf("unexpected upstream: %+v", u)
	}
	if cfg.Routes[1].Shadow != nil {
		t.Error("route without a shadow block must not shadow")
	}
}

func TestLoadErrors(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"empty":            {"", "empty"},
		"comments only":    {"# nothing\n", "empty"},
		"unknown field":    {"listne: ':80'\n", "listne"},
		"wrong type":       {"routes: 3\n", "line 1"},
		"fails validation": {"listen: ':80'\n", "upstreams: at least one"},
		"two documents":    {"listen: ':80'\n---\nlisten: ':81'\n", "only one YAML document"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "c.yaml")
			if err := os.WriteFile(path, []byte(tc.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), path) {
				t.Errorf("got %v, want the path and %q", err, tc.want)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "absent.yaml")); !os.IsNotExist(err) {
		t.Errorf("got %v", err)
	}
}

func TestTimeoutDefaults(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml    string
		connect time.Duration
	}{
		"omitted":    {"", defaultTimeouts.Connect},
		"empty":      {"timeouts:\n", defaultTimeouts.Connect},
		"overridden": {"timeouts: {connect: 250ms}\n", 250 * time.Millisecond},
	} {
		cfg, err := parse([]byte(yamlListening("8001") + tc.yaml))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		want := defaultTimeouts
		want.Connect = tc.connect
		if cfg.Timeouts != want {
			t.Errorf("%s: got %+v, want %+v", name, cfg.Timeouts, want)
		}
	}
}
