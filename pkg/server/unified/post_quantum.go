package unified

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"time"

	"github.com/tlalocweb/hulation/pkg/team/pki"
)

// ValidatePostQuantumCertificate checks a configured server identity before serving.
func ValidatePostQuantumCertificate(cert *tls.Certificate, hostnames ...string) error {
	if err := pki.ValidatePostQuantumCertificate(cert); err != nil {
		return err
	}
	now := time.Now()
	var leaf, previous *x509.Certificate
	intermediates := x509.NewCertPool()
	for index, der := range cert.Certificate {
		current, err := x509.ParseCertificate(der)
		if err != nil {
			return fmt.Errorf("parse TLS certificate %d: %w", index+1, err)
		}
		if now.Before(current.NotBefore) || now.After(current.NotAfter) {
			return fmt.Errorf("TLS certificate %d is outside its validity period", index+1)
		}
		if previous != nil {
			if !bytes.Equal(previous.RawIssuer, current.RawSubject) {
				return fmt.Errorf("TLS certificate %d does not name certificate %d as its issuer", index, index+1)
			}
			if err := previous.CheckSignatureFrom(current); err != nil {
				return fmt.Errorf("TLS certificate %d cannot be verified by certificate %d: %w", index, index+1, err)
			}
		}
		if index == 0 {
			leaf = current
		} else if index < len(cert.Certificate)-1 {
			intermediates.AddCert(current)
		}
		previous = current
	}
	if leaf.KeyUsage != 0 && leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		return fmt.Errorf("TLS server certificate must allow digital signatures")
	}
	// Check the supplied path and its server purpose. Clients still verify the
	// certificate against their own trust roots.
	roots := x509.NewCertPool()
	roots.AddCert(previous)
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: intermediates,
		CurrentTime:   now,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		return fmt.Errorf("certificate cannot be used for TLS server authentication: %w", err)
	}
	for _, hostname := range hostnames {
		if hostname == "" {
			continue
		}
		if err := leaf.VerifyHostname(hostname); err != nil {
			return fmt.Errorf("TLS server certificate for %s: %w", hostname, err)
		}
	}
	return nil
}

func requirePostQuantumTLS(config *tls.Config) {
	config.MinVersion = tls.VersionTLS13
	config.CurvePreferences = []tls.CurveID{tls.X25519MLKEM768}
	config.SessionTicketsDisabled = true
}
