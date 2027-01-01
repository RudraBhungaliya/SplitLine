package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func freeAddress(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func namedUpstream(t *testing.T, name string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s", name, r.Header.Get("X-Forwarded-Proto"))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func writeConfig(t *testing.T, path, listen, target, extra string) {
	t.Helper()
	content := fmt.Sprintf("listen: %s\nupstreams: [{name: a, targets: [%s]}]\nroutes: [{path_prefix: /, upstream: a}]\n%s", listen, target, extra)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// startUp runs the up command until the test ends and checks its clean exit.
func startUp(t *testing.T, path string) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		root := newRootCmd()
		root.SetArgs([]string{"up", "-c", path})
		result <- root.ExecuteContext(ctx)
	}()
	t.Cleanup(func() {
		stop()
		select {
		case err := <-result:
			if err != nil {
				t.Errorf("up: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("up did not stop")
		}
	})
}

// eventually requests url until the body is want.
func eventually(t *testing.T, client *http.Client, url, want string) *http.Response {
	t.Helper()
	var got string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		res, err := client.Get(url)
		if err != nil {
			got = err.Error()
			continue
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if got = string(body); got == want {
			return res
		}
	}
	t.Fatalf("last answer from %s: %q, want %q", url, got, want)
	return nil
}

func TestUpProxiesAndReloads(t *testing.T) {
	path, addr := filepath.Join(t.TempDir(), "splitline.yaml"), freeAddress(t)
	writeConfig(t, path, addr, namedUpstream(t, "old"), "")
	startUp(t, path)
	eventually(t, http.DefaultClient, "http://"+addr, "old http")
	writeConfig(t, path, addr, namedUpstream(t, "new"), "")
	eventually(t, http.DefaultClient, "http://"+addr, "new http")
}

func TestUpServesAdminEndpoints(t *testing.T) {
	path, admin := filepath.Join(t.TempDir(), "splitline.yaml"), freeAddress(t)
	writeConfig(t, path, freeAddress(t), "http://127.0.0.1:1", "admin: "+admin+"\n")
	startUp(t, path)
	eventually(t, http.DefaultClient, "http://"+admin+"/readyz", "ok\n")
}

func TestUpServesHTTP2OverTLS(t *testing.T) {
	dir, addr := t.TempDir(), freeAddress(t)
	if _, err := run(t, "ca", "init", "--dir", dir); err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(dir, "ca.pem")
	path := filepath.Join(dir, "splitline.yaml")
	writeConfig(t, path, addr, namedUpstream(t, "a"),
		fmt.Sprintf("tls: {ca_cert: '%s', ca_key: '%s'}\n", ca, filepath.Join(dir, "ca.key")))
	startUp(t, path)

	pem, err := os.ReadFile(ca)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(pem)
	transport := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{RootCAs: roots},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, addr)
		},
	}
	defer transport.CloseIdleConnections()
	res := eventually(t, &http.Client{Transport: transport}, "https://shop.example.com/", "a https")
	if res.ProtoMajor != 2 {
		t.Errorf("got %s", res.Proto)
	}
}

func TestUpFailsFast(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	for name, tc := range map[string]struct{ listen, extra, want string }{
		"address in use": {taken.Addr().String(), "", "listen tcp"},
		"admin in use":   {"127.0.0.1:0", "admin: " + taken.Addr().String() + "\n", "admin: listen tcp"},
		"missing CA":     {"127.0.0.1:0", "tls: {ca_cert: absent.pem, ca_key: absent.key}\n", "load CA"},
	} {
		path := filepath.Join(t.TempDir(), "splitline.yaml")
		writeConfig(t, path, tc.listen, "http://127.0.0.1:1", tc.extra)
		if _, err := run(t, "up", "-c", path); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestUpShadows(t *testing.T) {
	copies := make(chan string, 100)
	staging := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { copies <- r.Header.Get("X-Shadow") }))
	t.Cleanup(staging.Close)
	path, addr := filepath.Join(t.TempDir(), "splitline.yaml"), freeAddress(t)
	content := fmt.Sprintf(`
listen: %s
upstreams:
  - {name: production, targets: [%s]}
  - {name: staging, targets: [%s]}
routes:
  - path_prefix: /
    upstream: production
    shadow: {upstream: staging, sample_percent: 100, set_headers: {X-Shadow: "1"}}
`, addr, namedUpstream(t, "production"), staging.URL)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	startUp(t, path)
	eventually(t, http.DefaultClient, "http://"+addr, "production http")
	select {
	case got := <-copies:
		if got != "1" {
			t.Errorf("the copy lacks its header: %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Error("staging received no copy")
	}
}

func TestUpDashboardNeedsATerminal(t *testing.T) {
	if _, err := run(t, "up", "--tui", "-c", "absent.yaml"); err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Errorf("got %v", err)
	}
}
