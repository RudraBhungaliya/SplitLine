// Package config loads, validates and hot-reloads the SplitLine YAML file.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"

	"gopkg.in/yaml.v3"
)

// Config is the whole configuration file. Treat a loaded Config as read-only:
// request handlers share it across goroutines.
type Config struct {
	Listen    string     `yaml:"listen"`
	Upstreams []Upstream `yaml:"upstreams"`
	Routes    []Route    `yaml:"routes"`
	Diff      Diff       `yaml:"diff"`
}

// Upstream is a named group of interchangeable backend servers.
type Upstream struct {
	Name    string   `yaml:"name"`
	Targets []string `yaml:"targets"`
}

// Route sends requests matching Host and PathPrefix to an upstream.
type Route struct {
	Host       string  `yaml:"host"` // empty matches every host
	PathPrefix string  `yaml:"path_prefix"`
	Upstream   string  `yaml:"upstream"`
	Shadow     *Shadow `yaml:"shadow"` // nil disables shadowing
}

// Shadow copies a sample of a route's requests to a second upstream.
type Shadow struct {
	Upstream      string  `yaml:"upstream"`
	SamplePercent float64 `yaml:"sample_percent"`
}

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

	var cfg Config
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
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid configuration:\n%w", err)
	}
	return &cfg, nil
}
