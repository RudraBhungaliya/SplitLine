package config

import (
	"math"
	"strings"
	"testing"
	"time"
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

func TestValidateTLS(t *testing.T) {
	invalid(t, "no key", func(c *Config) { c.TLS = &TLS{CACert: "ca.pem"} }, "tls: ")
	invalid(t, "no cert", func(c *Config) { c.TLS = &TLS{CAKey: "ca.key"} }, "tls: ")
}

func TestValidateTimeouts(t *testing.T) {
	invalid(t, "zero", func(c *Config) { c.Timeouts.Idle = 0 }, "timeouts.idle: ")
	invalid(t, "negative", func(c *Config) { c.Timeouts.Connect = -time.Second }, "timeouts.connect: ")
}

func TestValidateUpstreams(t *testing.T) {
	invalid(t, "none", func(c *Config) { c.Upstreams = nil }, "upstreams: at least one")
	invalid(t, "no name", func(c *Config) { c.Upstreams[0].Name = "" }, "upstreams[0]: name is required")
	invalid(t, "duplicate", func(c *Config) { c.Upstreams[1].Name = "production" }, `upstreams[1]: duplicate name "production"`)
	invalid(t, "no targets", func(c *Config) { c.Upstreams[0].Targets = nil }, "upstreams[0]: at least one target")
	for _, target := range []string{"", "127.0.0.1:80", "localhost:80", "ftp://host", "http://", "http://:80", "http://a b", "http://user:pw@host"} {
		invalid(t, "target "+target, func(c *Config) { c.Upstreams[0].Targets[1] = target }, "upstreams[0].targets[1]: ")
	}
}

func TestValidateRoutes(t *testing.T) {
	invalid(t, "none", func(c *Config) { c.Routes = nil }, "routes: at least one")
	invalid(t, "relative prefix", func(c *Config) { c.Routes[0].PathPrefix = "api" }, "routes[0]: path_prefix")
	invalid(t, "unknown upstream", func(c *Config) { c.Routes[1].Upstream = "nope" }, `routes[1]: unknown upstream "nope"`)
	invalid(t, "duplicate", func(c *Config) {
		c.Routes[0].Host, c.Routes[1].Host = "Example.com", "example.com"
		c.Routes[1].PathPrefix = c.Routes[0].PathPrefix
	}, "routes[1]: duplicate")
}

func TestValidateRouteHostAndTimeout(t *testing.T) {
	for _, host := range []string{"example.com:80", "http://example.com", "*.example.com"} {
		invalid(t, host, func(c *Config) { c.Routes[0].Host = host }, "routes[0]: host")
	}
	for _, d := range []time.Duration{-time.Second, -1} {
		invalid(t, d.String(), func(c *Config) { c.Routes[0].Timeout = d }, "routes[0].timeout: ")
	}
}

func TestValidateShadow(t *testing.T) {
	invalid(t, "unknown upstream", func(c *Config) { c.Routes[0].Shadow.Upstream = "nope" }, `routes[0].shadow: unknown upstream "nope"`)
	invalid(t, "same as primary", func(c *Config) { c.Routes[0].Shadow.Upstream = "production" }, "must differ from the primary")
	for _, p := range []float64{-1, 0, 100.5, math.NaN()} {
		invalid(t, "sample", func(c *Config) { c.Routes[0].Shadow.SamplePercent = p }, "routes[0].shadow: sample_percent")
	}
}

func TestValidateDiffRules(t *testing.T) {
	invalid(t, "path", func(c *Config) { c.Diff.Ignore[1] = "/meta/id" }, "diff:\nignore[1]: ")
}

func TestValidateBalance(t *testing.T) {
	invalid(t, "unknown", func(c *Config) { c.Upstreams[0].Balance = "random" }, "upstreams[0]: balance")
}

func TestValidateRetries(t *testing.T) {
	for _, n := range []int{-1, 2} { // the upstream has two targets
		invalid(t, "count", func(c *Config) { c.Upstreams[0].Retries = n }, "upstreams[0]: retries")
	}
}

func TestValidateCircuitBreaker(t *testing.T) {
	invalid(t, "empty", func(c *Config) { c.Upstreams[0].CircuitBreaker = &CircuitBreaker{} },
		"upstreams[0].circuit_breaker: failures", "upstreams[0].circuit_breaker.cooldown: ")
}

func TestValidateHealthCheck(t *testing.T) {
	for _, path := range []string{"", "healthz", "//other.example/healthz", "/%zz"} {
		invalid(t, path, func(c *Config) { c.Upstreams[0].HealthCheck = &HealthCheck{Path: path} },
			"upstreams[0].health_check: path", "health_check.interval: ", "health_check.timeout: ")
	}
}

func TestValidateShadowing(t *testing.T) {
	invalid(t, "workers", func(c *Config) { c.Shadowing.Workers = 0 }, "shadowing: workers")
	invalid(t, "queue", func(c *Config) { c.Shadowing.Queue = -1 }, "shadowing: workers")
	invalid(t, "memory", func(c *Config) { c.Shadowing.MaxMemory = 0 }, "shadowing: workers")
	invalid(t, "drop", func(c *Config) { c.Shadowing.Drop = "random" }, "shadowing: drop")
	invalid(t, "timeout", func(c *Config) { c.Shadowing.Timeout = 0 }, "shadowing.timeout: ")
}

func TestValidateShadowHeadersAndBody(t *testing.T) {
	invalid(t, "body", func(c *Config) { c.Routes[0].Shadow.MaxBodyBytes = -1 }, "routes[0].shadow: max_body_bytes")
	for _, name := range []string{"", "a b", "Bad:", "host"} {
		invalid(t, "name "+name, func(c *Config) { c.Routes[0].Shadow.SetHeaders = map[string]string{name: "x"} }, "routes[0].shadow.set_headers: ")
		invalid(t, "name "+name, func(c *Config) { c.Routes[0].Shadow.MatchHeaders = map[string]string{name: "x"} }, "routes[0].shadow.match_headers: ")
	}
	invalid(t, "value", func(c *Config) { c.Routes[0].Shadow.SetHeaders = map[string]string{"X-A": "1\r\nX-B: 2"} }, "line break")
}

func TestValidateAdminAndDuplicateTargets(t *testing.T) {
	invalid(t, "admin", func(c *Config) { c.Admin = "9090" }, "admin: address 9090: missing port in address")
	invalid(t, "twice", func(c *Config) { c.Upstreams[0].Targets = []string{"http://a", "http://a"} }, "upstreams[0].targets[1]: http://a is listed twice")
}

func TestValidateLogging(t *testing.T) {
	invalid(t, "logging", func(c *Config) { c.Logging = Logging{Format: "xml"} },
		`logging: format "xml" must be text or json`, "logging: sample_percent 0 must be above 0")
}

func TestValidateRecording(t *testing.T) {
	invalid(t, "dir", func(c *Config) { c.Recording.Dir = "" }, "recording:\ndir is required")
}

func TestValidateReportsEveryProblem(t *testing.T) {
	invalid(t, "all", func(c *Config) {
		c.Listen = ""
		c.Upstreams[0].Targets = nil
		c.Upstreams[1].Name = ""
	}, "listen: ", "upstreams[0]", "upstreams[1]")
}
