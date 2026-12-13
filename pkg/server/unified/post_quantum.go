package unified

import (
	"crypto/tls"

	"github.com/tlalocweb/hulation/pkg/team/pki"
)

// ValidatePostQuantumCertificate checks every certificate the listener presents.
func ValidatePostQuantumCertificate(cert *tls.Certificate) error {
	return pki.ValidatePostQuantumCertificate(cert)
}

func requirePostQuantumTLS(config *tls.Config) {
	config.MinVersion = tls.VersionTLS13
	config.CurvePreferences = []tls.CurveID{tls.X25519MLKEM768}
	config.SessionTicketsDisabled = true
}
