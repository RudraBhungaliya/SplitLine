package config

import (
	"strings"
	"testing"
)

// invalid loads the sample, breaks it with mutate and expects every want
// string in the resulting error.
func invalid(t *testing.T, name string, mutate func(*Config), want ...string) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Helper()
		cfg, err := Load(sample)
		if err != nil {
			t.Fatal(err)
		}
		mutate(cfg)
		err = cfg.Validate()
		if err == nil {
			t.Fatal("expected an error")
		}
		for _, w := range want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("error %q does not mention %q", err, w)
			}
		}
	})
}

func TestValidateSample(t *testing.T) {
	cfg, err := Load(sample)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Error(err)
	}
}

func TestValidateListen(t *testing.T) {
	for _, listen := range []string{"", "8080", ":http", ":70000", "::1:80"} {
		invalid(t, listen, func(c *Config) { c.Listen = listen }, "listen: ")
	}
}

func TestValidateUpstreams(t *testing.T) {
	invalid(t, "none", func(c *Config) { c.Upstreams = nil }, "upstreams: at least one")
	invalid(t, "no name", func(c *Config) { c.Upstreams[0].Name = "" }, "upstreams[0]: name is required")
	invalid(t, "duplicate", func(c *Config) { c.Upstreams[1].Name = "production" }, `upstreams[1]: duplicate name "production"`)
	invalid(t, "no targets", func(c *Config) { c.Upstreams[0].Targets = nil }, "upstreams[0]: at least one target")
	for _, target := range []string{"", "127.0.0.1:80", "localhost:80", "ftp://host", "http://", "http://:80", "http://a b"} {
		invalid(t, "target "+target, func(c *Config) { c.Upstreams[0].Targets[1] = target }, "upstreams[0].targets[1]: ")
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	invalid(t, "all", func(c *Config) {
		c.Listen = ""
		c.Upstreams[0].Targets = nil
		c.Upstreams[1].Name = ""
	}, "listen: ", "upstreams[0]", "upstreams[1]")
}
