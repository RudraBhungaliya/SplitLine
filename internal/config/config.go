// Package config loads, validates and hot-reloads the SplitLine YAML file.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the whole configuration file. Treat a loaded Config as read-only:
// request handlers share it across goroutines.
type Config struct {
	Listen    string     `yaml:"listen"`
	TLS       *TLS       `yaml:"tls"` // nil serves plain HTTP
	Timeouts  Timeouts   `yaml:"timeouts"`
	Shadowing Shadowing  `yaml:"shadowing"`
	Upstreams []Upstream `yaml:"upstreams"`
	Routes    []Route    `yaml:"routes"`
	Diff      Diff       `yaml:"diff"`
}

// TLS terminates HTTPS with certificates issued on demand by a local CA, which
// "splitline ca init" creates.
type TLS struct {
	CACert string `yaml:"ca_cert"` // PEM file
	CAKey  string `yaml:"ca_key"`  // PEM file
}

// Timeouts bounds each stage of a connection. Omitted fields keep the defaults
// from defaultTimeouts.
type Timeouts struct {
	ReadHeader     time.Duration `yaml:"read_header"`     // client sends its request headers
	Connect        time.Duration `yaml:"connect"`         // dial an upstream, and again for its TLS handshake
	ResponseHeader time.Duration `yaml:"response_header"` // upstream starts to respond
	Idle           time.Duration `yaml:"idle"`            // unused keep-alive connections, both sides
	Shutdown       time.Duration `yaml:"shutdown"`        // in-flight requests finish after a stop signal
}

var defaultTimeouts = Timeouts{
	ReadHeader:     10 * time.Second,
	Connect:        5 * time.Second,
	ResponseHeader: 30 * time.Second,
	Idle:           90 * time.Second,
	Shutdown:       15 * time.Second,
}

// Values of Shadowing.Drop.
const (
	DropNewest = "newest" // the default: refuse new copies while the queue is full
	DropOldest = "oldest" // discard the copy that waited longest
)

// Shadowing limits the resources that shadow traffic may use, over all routes.
// Whatever exceeds them is dropped and counted, never waited for. Omitted
// fields keep the defaults from defaultShadowing.
type Shadowing struct {
	Workers   int           `yaml:"workers"`          // copies sent at the same time
	Queue     int           `yaml:"queue"`            // copies waiting for a worker
	Drop      string        `yaml:"drop"`             // which copy to drop when the queue is full
	MaxMemory int64         `yaml:"max_memory_bytes"` // for the request bodies of all copies
	Timeout   time.Duration `yaml:"timeout"`          // for one copy, including its response
}

var defaultShadowing = Shadowing{
	Workers:   64,
	Queue:     1024,
	Drop:      DropNewest,
	MaxMemory: 64 << 20,
	Timeout:   10 * time.Second,
}

// Values of Upstream.Balance.
const (
	RoundRobin = "round_robin" // the default
	EWMA       = "ewma"        // prefer targets that respond quickly
)

// Upstream is a named group of interchangeable backend servers.
type Upstream struct {
	Name    string   `yaml:"name"`
	Targets []string `yaml:"targets"`
	Balance string   `yaml:"balance"`

	// Retries is how many other targets to try after a failure. Only
	// idempotent requests without a body are retried.
	Retries int `yaml:"retries"`

	CircuitBreaker *CircuitBreaker `yaml:"circuit_breaker"` // nil disables it
	HealthCheck    *HealthCheck    `yaml:"health_check"`    // nil disables it
}

// HealthCheck requests Path from every target and skips those that do not
// answer with a 2xx status.
type HealthCheck struct {
	Path     string        `yaml:"path"`
	Interval time.Duration `yaml:"interval"`
	Timeout  time.Duration `yaml:"timeout"`
}

// CircuitBreaker stops sending requests to a target that keeps failing.
type CircuitBreaker struct {
	Failures int           `yaml:"failures"` // in a row, before the target is skipped
	Cooldown time.Duration `yaml:"cooldown"` // until it gets one trial request
}

// Route sends requests matching Host and PathPrefix to an upstream.
type Route struct {
	Host       string `yaml:"host"` // empty matches every host
	PathPrefix string `yaml:"path_prefix"`
	Upstream   string `yaml:"upstream"`
	// Timeout bounds the whole exchange, including both bodies, so leave it
	// unset for long-lived streams and WebSockets. Zero means no limit.
	Timeout time.Duration `yaml:"timeout"`
	Shadow  *Shadow       `yaml:"shadow"` // nil disables shadowing
}

// Shadow copies a sample of a route's requests to a second upstream.
type Shadow struct {
	Upstream      string  `yaml:"upstream"`
	SamplePercent float64 `yaml:"sample_percent"`

	// MatchHeaders restricts shadowing to requests that carry all these values.
	MatchHeaders map[string]string `yaml:"match_headers"`
	// SetHeaders is added to the copy only, never to the primary request.
	SetHeaders map[string]string `yaml:"set_headers"`
	// MaxBodyBytes skips requests with a larger body. Zero means
	// defaultMaxBodyBytes.
	MaxBodyBytes int64 `yaml:"max_body_bytes"`
}

const defaultMaxBodyBytes = 1 << 20

// Diff configures how primary and shadow responses are compared.
type Diff struct {
	Ignore []IgnoreRule `yaml:"ignore"`
}

// IgnoreRule excludes JSON fields from the diff. When both Path and Value are
// set, a field must match both.
type IgnoreRule struct {
	Path  string `yaml:"path"`  // glob over the slash-separated JSON path, as in path.Match
	Value string `yaml:"value"` // regular expression over the field's value
}

// Load reads and validates the configuration file at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg, err := parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

func parse(data []byte) (*Config, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true) // a misspelled key must fail, not be silently ignored

	cfg := Config{Timeouts: defaultTimeouts, Shadowing: defaultShadowing}
	if err := dec.Decode(&cfg); errors.Is(err, io.EOF) {
		return nil, errors.New("configuration is empty")
	} else if err != nil {
		return nil, err
	}
	if err := dec.Decode(new(yaml.Node)); err == nil {
		return nil, errors.New("only one YAML document is allowed")
	} else if !errors.Is(err, io.EOF) {
		return nil, err
	}
	for _, r := range cfg.Routes {
		if r.Shadow != nil && r.Shadow.MaxBodyBytes == 0 {
			r.Shadow.MaxBodyBytes = defaultMaxBodyBytes
		}
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid configuration:\n%w", err)
	}
	return &cfg, nil
}
