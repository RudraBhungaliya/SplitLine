package config

import (
	"bytes"
	"fmt"
	"os"
	"sync/atomic"
	"time"
)

// Store holds the live configuration of one file. Current is safe to call from
// any goroutine; only one goroutine may reload.
type Store struct {
	path    string
	poll    time.Duration // how often Watch checks the file without an event
	raw     []byte        // last content read, valid or not
	current atomic.Pointer[Config]
}

// NewStore loads the file at path, which must be valid.
func NewStore(path string) (*Store, error) {
	s := &Store{path: path, poll: 2 * time.Second}
	if _, err := s.reload(); err != nil {
		return nil, err
	}
	return s, nil
}

// Current returns the live configuration. Call it once per request, so the
// request sees one consistent version.
func (s *Store) Current() *Config { return s.current.Load() }

// reload swaps in the file's content if it changed and is valid. On error the
// previous configuration stays live.
func (s *Store) reload() (changed bool, err error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return false, err
	}
	if s.raw != nil && bytes.Equal(data, s.raw) {
		return false, nil
	}
	s.raw = data
	cfg, err := parse(data)
	if err != nil {
		return false, fmt.Errorf("%s: %w", s.path, err)
	}
	s.current.Store(cfg)
	return true, nil
}
