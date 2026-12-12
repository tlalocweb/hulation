package unified

import (
	"crypto/mldsa"
	"crypto/tls"
	"crypto/x509"
	"fmt"
)

// ValidatePostQuantumCertificate checks every certificate the listener presents.
func ValidatePostQuantumCertificate(cert *tls.Certificate) error {
	if cert == nil || len(cert.Certificate) == 0 {
		return fmt.Errorf("no TLS certificate supplied")
	}
	for index, der := range cert.Certificate {
		parsed := cert.Leaf
		if index != 0 || parsed == nil {
			var err error
			parsed, err = x509.ParseCertificate(der)
			if err != nil {
				return fmt.Errorf("parse TLS certificate %d: %w", index+1, err)
			}
		}
		publicKey, ok := parsed.PublicKey.(*mldsa.PublicKey)
		if !ok || publicKey.Parameters() != mldsa.MLDSA87() || parsed.SignatureAlgorithm != x509.MLDSA87 {
			return fmt.Errorf("TLS certificate %d requires an ML-DSA-87 key and issuer signature", index+1)
		}
	}
	return nil
}
