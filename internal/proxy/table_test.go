package proxy

import (
	"net/http"
	"testing"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

func TestMatch(t *testing.T) {
	cfg := &config.Config{Routes: []config.Route{
		{PathPrefix: "/"},
		{PathPrefix: "/api"},
		{PathPrefix: "/api/v2/"},
		{PathPrefix: "/", Host: "Admin.example.com"},
	}}
	table := newTable(cfg, func(config.Upstream) http.Handler { return nil })
	for _, tc := range []struct{ host, path, wantHost, wantPrefix string }{
		{"example.com", "/", "", "/"},
		{"example.com", "/api", "", "/api"},
		{"example.com", "/api/users", "", "/api"},
		{"example.com", "/apiary", "", "/"},
		{"example.com", "/api/v2", "", "/api"},
		{"example.com", "/api/v2/users", "", "/api/v2/"},
		{"admin.example.com", "/api/v2/users", "Admin.example.com", "/"},
		{"ADMIN.example.com:8443", "/x", "Admin.example.com", "/"},
		{"[::1]:8080", "/api", "", "/api"},
	} {
		r := table.match(tc.host, tc.path)
		if r == nil || r.host != tc.wantHost || r.prefix != tc.wantPrefix {
			t.Errorf("%s%s: got %+v, want %q %q", tc.host, tc.path, r, tc.wantHost, tc.wantPrefix)
		}
	}
}

func TestMatchNothing(t *testing.T) {
	cfg := &config.Config{Routes: []config.Route{{PathPrefix: "/api"}, {PathPrefix: "/", Host: "a.com"}}}
	table := newTable(cfg, func(config.Upstream) http.Handler { return nil })
	for _, path := range []string{"/", "*", ""} {
		if r := table.match("b.com", path); r != nil {
			t.Errorf("%q: got %+v", path, r)
		}
	}
}
