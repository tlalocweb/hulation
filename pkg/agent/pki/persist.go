package pki

// Persistent Agent CA: load from disk if present, otherwise generate
// and persist. The CA lives at <data_dir>/agent-ca.{pem,key}; that
// path is shared across team members so the same Agent CA signs
// every agent regardless of which node handles create-agent (the
// Phase-2 expectation that the CA bootstrap eventually runs on a
// leader-elected path is reflected in HULAAGENT_PLAN.md).

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// CAFilenames are the on-disk names for the Agent CA bundle. Operators
// occasionally back these up out-of-band; keep them stable.
const (
	caCertFile = "agent-ca.pem"
	caKeyFile  = "agent-ca.key"
)

// ClientCAConfig selects the data directory and TLS profile for the build client authority.
type ClientCAConfig struct {
	DataDir     string
	PostQuantum bool
}

// LoadOrCreateCA loads the authority for the selected TLS profile. A fresh
// authority uses a ten-year certificate and a private key with mode 0600.
func LoadOrCreateCA(cfg ClientCAConfig) (*CA, error) {
	dataDir := cfg.DataDir
	if dataDir == "" {
		return nil, errors.New("dataDir is required")
	}
	certPath := filepath.Join(dataDir, caCertFile)
	keyPath := filepath.Join(dataDir, caKeyFile)
	certPEM, certErr := os.ReadFile(certPath)
	keyPEM, keyErr := os.ReadFile(keyPath)
	if certErr == nil && keyErr == nil {
		ca, err := parseClientCA(certPEM, keyPEM)
		if err != nil {
			return nil, err
		}
		_, classical := ca.Key.(*ecdsa.PrivateKey)
		if (cfg.PostQuantum && !ca.isPostQuantum()) || (!cfg.PostQuantum && !classical) {
			return nil, errors.New("build client CA key algorithm does not match the selected TLS profile")
		}
		return ca, nil
	}
	if !errors.Is(certErr, os.ErrNotExist) || !errors.Is(keyErr, os.ErrNotExist) {
		return nil, fmt.Errorf("read build client CA bundle: %w", errors.Join(certErr, keyErr))
	}

	ca, err := newClientCA(10*365*24*time.Hour, cfg.PostQuantum)
	if err != nil {
		return nil, fmt.Errorf("generate build client CA: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir %s: %w", dataDir, err)
	}
	if err := writeNewCAFile(keyPath, ca.KeyPEM, 0o600); err != nil {
		return nil, err
	}
	if err := writeNewCAFile(certPath, ca.CertPEM, 0o644); err != nil {
		return nil, errors.Join(err, os.Remove(keyPath))
	}
	return ca, nil
}

func parseClientCA(certPEM, keyPEM []byte) (*CA, error) {
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("parse build client CA: %w", err)
	}
	if len(pair.Certificate) != 1 {
		return nil, errors.New("build client CA requires one certificate")
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("parse build client CA certificate: %w", err)
	}
	if err := cert.CheckSignatureFrom(cert); err != nil {
		return nil, fmt.Errorf("verify build client CA certificate: %w", err)
	}
	key, ok := pair.PrivateKey.(crypto.Signer)
	if !ok {
		return nil, errors.New("build client CA requires a signing key")
	}
	return &CA{Cert: cert, CertPEM: certPEM, Key: key, KeyPEM: keyPEM}, nil
}

func writeNewCAFile(filename string, contents []byte, mode os.FileMode) error {
	file, err := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(contents)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return errors.Join(err, os.Remove(filename))
	}
	return nil
}
