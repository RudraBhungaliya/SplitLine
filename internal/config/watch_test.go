package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// watch runs s.Watch for the test and fails it if Watch outlives its context.
func watch(t *testing.T, s *Store) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Watch(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Watch: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Watch did not stop after cancellation")
		}
	})
}

func waitForListen(t *testing.T, s *Store, want string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if s.Current().Listen == want {
			return
		}
	}
	t.Fatalf("listen is %s, want %s", s.Current().Listen, want)
}

func TestWatchInPlaceWrites(t *testing.T) {
	t.Parallel()
	s, path := newStore(t)
	s.poll = time.Hour // only events can trigger a reload here
	watch(t, s)
	time.Sleep(settleDelay) // let the watch start
	write(t, path, yamlListening("8002"))
	waitForListen(t, s, ":8002")

	write(t, path, "listen: broken\n")
	time.Sleep(3 * settleDelay)
	waitForListen(t, s, ":8002")

	write(t, path, yamlListening("8003"))
	waitForListen(t, s, ":8003")
}

func TestWatchAtomicRename(t *testing.T) {
	t.Parallel()
	s, path := newStore(t)
	watch(t, s)
	// Twice: a watch on the file itself would survive only the first rename.
	for _, port := range []string{"8002", "8003"} {
		tmp := path + ".tmp"
		write(t, tmp, yamlListening(port))
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		waitForListen(t, s, ":"+port)
	}
}

// Kubernetes mounts a ConfigMap as file -> ..data/file and ..data -> version
// directory, and updates it by replacing only the ..data link.
func TestWatchKubernetesSymlinkSwap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	symlink := func(target, name string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for version, port := range map[string]string{"v1": "8001", "v2": "8002"} {
		if err := os.Mkdir(filepath.Join(dir, version), 0o700); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, version, "splitline.yaml"), yamlListening(port))
	}
	symlink("v1", "..data")
	symlink("..data/splitline.yaml", "splitline.yaml")

	s, err := NewStore(filepath.Join(dir, "splitline.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	watch(t, s)
	time.Sleep(settleDelay) // let the watch start

	symlink("v2", "..data_tmp")
	if err := os.Rename(filepath.Join(dir, "..data_tmp"), filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	waitForListen(t, s, ":8002")
}

func TestNeedsRestart(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*Config)
		want   bool
	}{
		"nothing":   {func(*Config) {}, false},
		"routes":    {func(c *Config) { c.Routes = nil }, false},
		"listen":    {func(c *Config) { c.Listen = ":1" }, true},
		"timeouts":  {func(c *Config) { c.Timeouts.Idle++ }, true},
		"shadowing": {func(c *Config) { c.Shadowing.Workers++ }, true},
		"tls path":  {func(c *Config) { c.TLS = &TLS{CACert: "other"} }, true},
		"tls off":   {func(c *Config) { c.TLS = nil }, true},
	} {
		base := Config{Listen: ":80", TLS: &TLS{CACert: "ca"}, Routes: []Route{{}}}
		changed := base
		changed.TLS = &TLS{CACert: "ca"} // equal content behind another pointer
		tc.change(&changed)
		if got := needsRestart(&base, &changed); got != tc.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}
