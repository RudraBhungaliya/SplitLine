package tui

import (
	"io"
	"slices"
	"strings"
	"sync"
)

const maxLogLines = 8

// Log is the output for the process log while the dashboard owns the terminal.
// It keeps the last lines for display.
type Log struct {
	mu      sync.Mutex
	forward io.Writer // nil hides the log from everything but the dashboard
	lines   []string
}

// NewLog returns a Log that also writes to forward, unless it is nil.
func NewLog(forward io.Writer) *Log { return &Log{forward: forward} }

func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, strings.TrimSuffix(string(p), "\n"))
	if extra := len(l.lines) - maxLogLines; extra > 0 {
		l.lines = slices.Delete(l.lines, 0, extra)
	}
	if l.forward != nil {
		return l.forward.Write(p)
	}
	return len(p), nil
}

// Forward sends everything from now on to w, once the terminal is free again.
func (l *Log) Forward(w io.Writer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.forward = w
}

func (l *Log) tail() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}
