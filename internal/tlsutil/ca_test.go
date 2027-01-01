package tlsutil

import (
	"crypto/tls"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func createCA(t *testing.T) (certPath, keyPath string) {
	t.Helper()
	dir := t.TempDir()
	certPath, keyPath = filepath.Join(dir, "ca.pem"), filepath.Join(dir, "ca.key")
	if err := CreateCA(certPath, keyPath); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestCreateCA(t *testing.T) {
	certPath, keyPath := createCA(t)
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !pair.Leaf.IsCA {
		t.Error("certificate is not a CA")
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("key file mode is %v", info.Mode())
	}
}

func TestCreateCANeverOverwrites(t *testing.T) {
	certPath, keyPath := createCA(t)
	other := filepath.Join(t.TempDir(), "other")
	if err := CreateCA(other, keyPath); !errors.Is(err, fs.ErrExist) {
		t.Errorf("existing key: got %v", err)
	}
	if err := CreateCA(certPath, other); !errors.Is(err, fs.ErrExist) {
		t.Errorf("existing certificate: got %v", err)
	}
	if _, err := os.Stat(other); !errors.Is(err, fs.ErrNotExist) {
		t.Error("a failed attempt left a file behind")
	}
	if _, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil {
		t.Errorf("the original pair was damaged: %v", err)
	}
}
