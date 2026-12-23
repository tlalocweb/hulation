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
func ValidatePostQuantumCertificate(cert *tls.Certificate) error {
	if err := pki.ValidatePostQuantumCertificate(cert); err != nil {
		return err
	}
	now := time.Now()
	var previous *x509.Certificate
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
		previous = current
	}
	return nil
}

func requirePostQuantumTLS(config *tls.Config) {
	config.MinVersion = tls.VersionTLS13
	config.CurvePreferences = []tls.CurveID{tls.X25519MLKEM768}
	config.SessionTicketsDisabled = true
}
