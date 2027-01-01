package proxy

import (
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

func TestHopByHopHeadersAreStripped(t *testing.T) {
	proxy := startProxy(t, func(w http.ResponseWriter, r *http.Request) {
		for _, name := range []string{"Connection", "Keep-Alive", "Proxy-Authorization", "X-Private"} {
			if v := r.Header.Get(name); v != "" {
				t.Errorf("upstream received %s: %s", name, v)
			}
		}
		if got := r.Header.Get("X-Public"); got != "kept" {
			t.Errorf("X-Public: got %q", got)
		}
		w.Header().Set("Connection", "X-Internal")
		w.Header().Set("X-Internal", "secret")
		w.Header().Set("Keep-Alive", "timeout=5")
	})
	req := newRequest(t, "GET", proxy.URL, nil)
	req.Header.Set("Connection", "X-Private")
	req.Header.Set("X-Private", "1")
	req.Header.Set("Keep-Alive", "timeout=5")
	req.Header.Set("Proxy-Authorization", "secret")
	req.Header.Set("X-Public", "kept")
	res, _ := do(t, req)
	for _, name := range []string{"X-Internal", "Keep-Alive"} {
		if v := res.Header.Get(name); v != "" {
			t.Errorf("client received %s: %s", name, v)
		}
	}
}

func TestForwardedHeadersCannotBeSpoofed(t *testing.T) {
	proxy := startProxy(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.Header["X-Forwarded-For"], r.Header["X-Forwarded-Host"], r.Header["X-Forwarded-Proto"], r.Header["Forwarded"])
	})
	req := newRequest(t, "GET", proxy.URL, nil)
	req.Host = "shop.example.com"
	for _, name := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded"} {
		req.Header.Set(name, "spoofed")
	}
	if _, body := do(t, req); body != "[127.0.0.1] [shop.example.com] [http] []" {
		t.Errorf("got %s", body)
	}
}

func TestCompressedBodyPassesThrough(t *testing.T) {
	proxy := startProxy(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "gzip" {
			return // the proxy must not ask for gzip on its own
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		io.WriteString(gz, "hello")
		gz.Close()
	})
	req := newRequest(t, "GET", proxy.URL, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	if res, body := do(t, req); res.Header.Get("Content-Encoding") != "gzip" || body == "hello" {
		t.Errorf("body was decoded: %v %q", res.Header, body)
	}
	req = newRequest(t, "GET", proxy.URL, nil)
	req.Header.Set("Accept-Encoding", "identity")
	if res, _ := do(t, req); res.Header.Get("Content-Encoding") != "" {
		t.Error("proxy requested gzip that the client did not accept")
	}
}

func TestResponseIsStreamed(t *testing.T) {
	received := make(chan struct{})
	proxy := startProxy(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "first\n")
		http.NewResponseController(w).Flush()
		select { // finish only once the client has the first chunk
		case <-received:
			io.WriteString(w, "second\n")
		case <-r.Context().Done():
		}
	})
	res, err := http.DefaultClient.Do(newRequest(t, "GET", proxy.URL, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body := bufio.NewReader(res.Body)
	if line, err := body.ReadString('\n'); line != "first\n" {
		t.Fatalf("got %q, %v", line, err)
	}
	close(received)
	if line, err := body.ReadString('\n'); line != "second\n" {
		t.Errorf("got %q, %v", line, err)
	}
}

func TestTrailers(t *testing.T) {
	proxy := startProxy(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Trailer", "X-Checksum")
		io.WriteString(w, "body")
		w.Header().Set("X-Checksum", "abc")
	})
	if res, _ := do(t, newRequest(t, "GET", proxy.URL, nil)); res.Trailer.Get("X-Checksum") != "abc" {
		t.Errorf("got %v", res.Trailer)
	}
}

// WebSockets start as an HTTP upgrade; after it the proxy relays raw bytes.
func TestUpgrade(t *testing.T) {
	proxy := startProxy(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "echo" {
			t.Errorf("upgrade header is missing: %v", r.Header)
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")
		line, _ := rw.ReadString('\n')
		io.WriteString(conn, "echo "+line)
	})
	conn, err := net.Dial("tcp", strings.TrimPrefix(proxy.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")
	r := bufio.NewReader(conn)
	res, err := http.ReadResponse(r, nil)
	if err != nil || res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("got %v, %v", res, err)
	}
	io.WriteString(conn, "ping\n")
	if line, err := r.ReadString('\n'); line != "echo ping\n" {
		t.Errorf("got %q, %v", line, err)
	}
}
