package tlsutil

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func newIssuer(t *testing.T) *Issuer {
	t.Helper()
	issuer, err := LoadIssuer(createCA(t))
	if err != nil {
		t.Fatal(err)
	}
	return issuer
}

func get(t *testing.T, i *Issuer, name string) *tls.Certificate {
	t.Helper()
	cert, err := i.GetCertificate(&tls.ClientHelloInfo{ServerName: name})
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// handshake connects a client that trusts only the issuer's CA.
func handshake(t *testing.T, i *Issuer, serverName string) error {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{GetCertificate: i.GetCertificate})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if conn, err := ln.Accept(); err == nil {
			conn.(*tls.Conn).Handshake()
			conn.Close()
		}
	}()
	roots := x509.NewCertPool()
	roots.AddCert(i.ca.Leaf)
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", ln.Addr().String(), &tls.Config{RootCAs: roots, ServerName: serverName})
	if err == nil {
		conn.Close()
	}
	return err
}

func TestClientsAcceptIssuedCertificates(t *testing.T) {
	issuer := newIssuer(t)
	for _, name := range []string{
		"shop.example.com",
		"127.0.0.1", // sent without a server name
	} {
		if err := handshake(t, issuer, name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestInvalidNamesAreRefused(t *testing.T) {
	issuer := newIssuer(t)
	for _, name := range []string{strings.Repeat("a", 254), "caf\xe9.example"} {
		if _, err := issuer.GetCertificate(&tls.ClientHelloInfo{ServerName: name}); err == nil {
			t.Errorf("%q: expected an error", name)
		}
	}
}

func TestCertificatesAreCachedAndRenewed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		issuer := newIssuer(t)
		first := get(t, issuer, "a.example")
		if get(t, issuer, "A.Example") != first {
			t.Error("the name must be cached regardless of case")
		}
		if get(t, issuer, "b.example") == first {
			t.Error("another name must get its own certificate")
		}
		time.Sleep(leafLifetime - renewBefore - time.Minute)
		if get(t, issuer, "a.example") != first {
			t.Error("renewed too early")
		}
		time.Sleep(2 * time.Minute)
		if get(t, issuer, "a.example") == first {
			t.Error("not renewed before expiry")
		}
	})
}

func TestExpiredCAIsRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		certPath, keyPath := createCA(t)
		time.Sleep(caLifetime + time.Hour)
		if _, err := LoadIssuer(certPath, keyPath); err == nil || !strings.Contains(err.Error(), "expired") {
			t.Errorf("got %v", err)
		}
	})
}

func TestCacheIsBounded(t *testing.T) {
	issuer := newIssuer(t)
	for n := range maxCached + 10 {
		get(t, issuer, fmt.Sprintf("host%d.example", n))
	}
	if len(issuer.cache) != maxCached {
		t.Errorf("cache holds %d certificates", len(issuer.cache))
	}
}

func TestConcurrentRequestsShareOneCertificate(t *testing.T) {
	issuer := newIssuer(t)
	certs := make([]*tls.Certificate, 16)
	var wg sync.WaitGroup
	for n := range certs {
		wg.Go(func() { certs[n], _ = issuer.GetCertificate(&tls.ClientHelloInfo{ServerName: "a.example"}) })
	}
	wg.Wait()
	for _, cert := range certs {
		if cert == nil || cert != certs[0] {
			t.Fatal("a name was signed more than once")
		}
	}
}
