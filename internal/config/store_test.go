package config

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func yamlListening(port string) string {
	return "listen: ':" + port + "'\n" +
		"upstreams: [{name: a, targets: ['http://127.0.0.1:1']}]\n" +
		"routes: [{path_prefix: /, upstream: a}]\n"
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "splitline.yaml")
	write(t, path, yamlListening("8001"))
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

func TestNewStoreRejectsInvalidFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "splitline.yaml")
	write(t, path, "listen: ''\n")
	if _, err := NewStore(path); err == nil {
		t.Error("expected an error")
	}
}

func TestReload(t *testing.T) {
	s, path := newStore(t)
	before := s.Current()

	if changed, err := s.reload(); changed || err != nil {
		t.Errorf("unchanged file: got %v, %v", changed, err)
	}

	write(t, path, "listen: broken\n")
	if _, err := s.reload(); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("broken file: got %v", err)
	}
	if s.Current() != before {
		t.Error("a broken file must leave the previous configuration live")
	}

	write(t, path, yamlListening("8002"))
	if changed, err := s.reload(); !changed || err != nil {
		t.Errorf("fixed file: got %v, %v", changed, err)
	}
	if got := s.Current().Listen; got != ":8002" {
		t.Errorf("got %s", got)
	}
	if before.Listen != ":8001" {
		t.Error("reload modified a configuration that readers may still hold")
	}
}

func TestCurrentDuringReload(t *testing.T) {
	s, path := newStore(t)
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
					_ = s.Current().Listen
				}
			}
		})
	}
	for _, port := range []string{"8002", "8003", "8004"} {
		write(t, path, yamlListening(port))
		if _, err := s.reload(); err != nil {
			t.Error(err)
		}
	}
	close(done)
	wg.Wait()
}
