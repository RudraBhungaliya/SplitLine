package config

import (
	"context"
	"log/slog"
	"path/filepath"
	"reflect"
	"time"

	"github.com/fsnotify/fsnotify"
)

// settleDelay lets a burst of events from one save finish before reading.
const settleDelay = 100 * time.Millisecond

// Watch reloads the configuration whenever the file changes, until ctx is
// done. It blocks, and must be called at most once per Store.
func (s *Store) Watch(ctx context.Context) error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer w.Close()

	// Watch the directory: editors and Kubernetes replace the file instead of
	// writing to it, and a watch on the file itself would follow the old inode.
	if err := w.Add(filepath.Dir(s.path)); err != nil {
		slog.Warn("config watch failed, polling instead", "error", err)
	}

	// Events only make reloads prompt; polling guarantees them. On macOS, Add
	// fails if a neighboring file vanishes during it, and replacing a symlink
	// can go unreported.
	poll := time.NewTicker(s.poll)
	defer poll.Stop()

	var settled <-chan time.Time
	reload := func() {
		old := s.Current()
		if changed, err := s.reload(); err != nil {
			slog.Error("config reload failed, keeping the previous configuration", "error", err)
		} else if changed {
			slog.Info("config reloaded", "path", s.path)
			if needsRestart(old, s.Current()) {
				slog.Warn("changes to listen, admin, tls, timeouts, shadowing and logging.format apply after a restart")
			}
		}
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-settled:
			settled = nil
			reload()
		case <-poll.C:
			reload()
		case <-w.Events:
			// Any event counts: a Kubernetes update only touches a sibling
			// symlink, and macOS can merge a write into a chmod event. reload
			// ignores events that left the content unchanged.
			if settled == nil {
				settled = time.After(settleDelay)
			}
		case err := <-w.Errors:
			slog.Warn("config watcher error", "error", err)
		}
	}
}

// needsRestart reports whether a setting changed that is only read at startup.
func needsRestart(old, new *Config) bool {
	return old.Listen != new.Listen || old.Admin != new.Admin || old.Logging.Format != new.Logging.Format || old.Timeouts != new.Timeouts || old.Shadowing != new.Shadowing ||
		!reflect.DeepEqual(old.TLS, new.TLS)
}
