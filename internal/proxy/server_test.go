package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

// TestMain fails the package if any test left a goroutine blocked forever.
func TestMain(m *testing.M) {
	code := m.Run()
	var leaks bytes.Buffer
	if err := pprof.Lookup("goroutineleak").WriteTo(&leaks, 1); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	} else if !strings.HasPrefix(leaks.String(), "goroutineleak profile: total 0\n") {
		fmt.Fprintln(os.Stderr, leaks.String())
		code = 1
	}
	os.Exit(code)
}

// startServer runs Serve with h and returns its URL, a stop function and the
// channel that receives its result.
func startServer(t *testing.T, h http.Handler, timeouts config.Timeouts) (string, context.CancelFunc, <-chan error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	result := make(chan error, 1)
	go func() { result <- Serve(ctx, ln, h, nil, timeouts) }()
	return "http://" + ln.Addr().String(), stop, result
}

func waitResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return")
		return nil
	}
}

func TestShutdownDrainsRequests(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	url, stop, result := startServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		io.WriteString(w, "finished")
	}), testConfig().Timeouts)

	body := make(chan string, 1)
	go func() {
		res, err := http.Get(url)
		if err != nil {
			body <- err.Error()
			return
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		body <- string(b)
	}()
	<-started
	stop()

	// New connections are refused while the old request is still running.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
		if err != nil {
			break
		}
		conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("still accepting connections after shutdown began")
		}
	}
	close(release)
	if got := <-body; got != "finished" {
		t.Errorf("request in flight got %q", got)
	}
	if err := waitResult(t, result); err != nil {
		t.Error(err)
	}
}

func TestShutdownGivesUpOnStuckRequests(t *testing.T) {
	started := make(chan struct{})
	timeouts := testConfig().Timeouts
	timeouts.Shutdown = 50 * time.Millisecond
	url, stop, result := startServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}), timeouts)
	go func() {
		if res, err := http.Get(url); err == nil {
			res.Body.Close()
		}
	}()
	<-started
	stop()
	if err := waitResult(t, result); err == nil || !strings.Contains(err.Error(), "cut off") {
		t.Errorf("got %v", err)
	}
}

func TestUnencryptedHTTP2(t *testing.T) {
	url, _, _ := startServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Proto)
	}), testConfig().Timeouts)
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	transport := &http.Transport{Protocols: protocols}
	defer transport.CloseIdleConnections()
	res, err := (&http.Client{Transport: transport}).Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if body, _ := io.ReadAll(res.Body); string(body) != "HTTP/2.0" {
		t.Errorf("got %s", body)
	}
}

func TestSlowHeadersAreCutOff(t *testing.T) {
	timeouts := testConfig().Timeouts
	timeouts.ReadHeader = 50 * time.Millisecond
	url, _, _ := startServer(t, http.NotFoundHandler(), timeouts)
	conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	io.WriteString(conn, "GET / HTTP/1.1\r\nHost:")
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadAll(conn); err != nil {
		t.Errorf("connection was not closed: %v", err)
	}
}
