package pki

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildClientCAProfiles(t *testing.T) {
	cases := []struct {
		name        string
		postQuantum bool
		signature   x509.SignatureAlgorithm
		keyType     string
	}{
		{"post-quantum", true, x509.MLDSA87, "PRIVATE KEY"},
		{"classical", false, x509.ECDSAWithSHA256, "EC PRIVATE KEY"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ClientCAConfig{DataDir: t.TempDir(), PostQuantum: tc.postQuantum}
			ca, err := LoadOrCreateCA(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if ca.Cert.SignatureAlgorithm != tc.signature || ca.isPostQuantum() != tc.postQuantum {
				t.Fatalf("unexpected CA signature or key profile: %v", ca.Cert.SignatureAlgorithm)
			}
			key, _ := pem.Decode(ca.KeyPEM)
			if key == nil || key.Type != tc.keyType {
				t.Fatal("unexpected private key encoding")
			}
			info, err := os.Stat(filepath.Join(cfg.DataDir, caKeyFile))
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("private key mode = %o", info.Mode().Perm())
			}
			incompatible := cfg
			incompatible.PostQuantum = !cfg.PostQuantum
			if _, err := LoadOrCreateCA(incompatible); err == nil {
				t.Fatal("accepted an authority from the other TLS profile")
			}
			reloaded, err := LoadOrCreateCA(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(reloaded.CertPEM, ca.CertPEM) || !bytes.Equal(reloaded.KeyPEM, ca.KeyPEM) {
				t.Fatal("reload changed the authority")
			}
		})
	}
}

func TestBuildClientCARejectsIncompleteOrMismatchedCredentials(t *testing.T) {
	cfg := ClientCAConfig{DataDir: t.TempDir(), PostQuantum: true}
	ca, err := LoadOrCreateCA(cfg)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(cfg.DataDir, caKeyFile)
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateCA(cfg); err == nil {
		t.Fatal("accepted a certificate with a missing key")
	}
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Fatal("incomplete authority acquired a new key")
	}
	other, err := LoadOrCreateCA(ClientCAConfig{DataDir: t.TempDir(), PostQuantum: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, other.KeyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateCA(cfg); err == nil {
		t.Fatal("accepted a mismatched certificate and key")
	}
	cert, err := os.ReadFile(filepath.Join(cfg.DataDir, caCertFile))
	if err != nil || !bytes.Equal(cert, ca.CertPEM) {
		t.Fatalf("existing authority certificate changed: %v", err)
	}
}
