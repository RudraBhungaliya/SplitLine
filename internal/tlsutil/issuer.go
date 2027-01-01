package tlsutil

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	leafLifetime = 7 * 24 * time.Hour
	renewBefore  = 24 * time.Hour
	maxCached    = 1024 // clients choose the names, so the cache must be bounded
)

// Issuer signs a server certificate for each host name that clients ask for
// and caches it in memory. It is safe for concurrent use.
type Issuer struct {
	ca tls.Certificate

	mu    sync.Mutex // held while signing, so a name is signed only once
	cache map[string]*tls.Certificate
}

// LoadIssuer reads the CA files written by CreateCA.
func LoadIssuer(certPath, keyPath string) (*Issuer, error) {
	ca, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, fmt.Errorf("load CA: %w", err)
	}
	if !ca.Leaf.IsCA {
		return nil, fmt.Errorf("load CA: %s is not a CA certificate", certPath)
	}
	if time.Now().After(ca.Leaf.NotAfter) {
		return nil, fmt.Errorf("load CA: %s expired on %s", certPath, ca.Leaf.NotAfter.Format(time.DateOnly))
	}
	return &Issuer{ca: ca, cache: make(map[string]*tls.Certificate)}, nil
}

// GetCertificate implements tls.Config.GetCertificate.
func (i *Issuer) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	name := strings.ToLower(hello.ServerName)
	if name == "" {
		// Clients send no name when they connect to a bare IP address.
		addr, ok := hello.Conn.LocalAddr().(*net.TCPAddr)
		if !ok {
			return nil, errors.New("client sent no server name")
		}
		name = addr.IP.String()
	}

	i.mu.Lock()
	defer i.mu.Unlock()
	if cert := i.cache[name]; cert != nil && time.Until(cert.Leaf.NotAfter) > renewBefore {
		return cert, nil
	}
	cert, err := i.issue(name)
	if err != nil {
		return nil, fmt.Errorf("issue certificate for %q: %w", name, err)
	}
	if len(i.cache) >= maxCached {
		for victim := range i.cache { // map order makes this an arbitrary entry
			delete(i.cache, victim)
			break
		}
	}
	i.cache[name] = cert
	return cert, nil
}

func (i *Issuer) issue(name string) (*tls.Certificate, error) {
	if len(name) > 253 {
		return nil, errors.New("name is too long")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	template := &x509.Certificate{
		NotBefore:   now.Add(-clockSkew),
		NotAfter:    now.Add(leafLifetime),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if template.NotAfter.After(i.ca.Leaf.NotAfter) {
		template.NotAfter = i.ca.Leaf.NotAfter
	}
	if ip := net.ParseIP(name); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{name}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, i.ca.Leaf, key.Public(), i.ca.PrivateKey)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, nil
}
