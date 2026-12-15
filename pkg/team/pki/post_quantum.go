package pki

import (
	"bytes"
	"crypto/mldsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"slices"
)

func isPostQuantumCertificate(cert *x509.Certificate) bool {
	if cert == nil {
		return false
	}
	key, ok := cert.PublicKey.(*mldsa.PublicKey)
	return ok && key.Parameters() == mldsa.MLDSA87() && cert.SignatureAlgorithm == x509.MLDSA87
}

func requireSeparateEndpointKey(leaf *x509.Certificate, authorities []*x509.Certificate) error {
	if leaf.IsCA {
		return fmt.Errorf("post-quantum TLS endpoint certificate is a certificate authority")
	}
	key, ok := leaf.PublicKey.(*mldsa.PublicKey)
	if ok {
		for _, authority := range authorities {
			if authority != nil && key.Equal(authority.PublicKey) {
				return fmt.Errorf("post-quantum TLS endpoint reuses an authority key")
			}
		}
	}
	return nil
}

// ValidatePostQuantumCertificate checks the algorithms and key roles in a local identity.
func ValidatePostQuantumCertificate(cert *tls.Certificate) error {
	if cert == nil || len(cert.Certificate) == 0 {
		return fmt.Errorf("no TLS certificate supplied")
	}
	chain := make([]*x509.Certificate, 0, len(cert.Certificate))
	for index, der := range cert.Certificate {
		parsed, err := x509.ParseCertificate(der)
		if err != nil {
			return fmt.Errorf("parse TLS certificate %d: %w", index+1, err)
		}
		if !isPostQuantumCertificate(parsed) {
			return fmt.Errorf("TLS certificate %d requires an ML-DSA-87 key and issuer signature", index+1)
		}
		chain = append(chain, parsed)
	}
	return requireSeparateEndpointKey(chain[0], chain[1:])
}

// VerifyPostQuantumPeer checks the algorithms and key roles in presented
// certificates and in the trust paths verified by TLS.
func VerifyPostQuantumPeer(state tls.ConnectionState) error {
	if len(state.PeerCertificates) == 0 {
		return fmt.Errorf("post-quantum TLS peer has no certificate")
	}
	for _, cert := range state.PeerCertificates {
		if !isPostQuantumCertificate(cert) {
			return fmt.Errorf("peer certificates require ML-DSA-87 keys and issuer signatures")
		}
	}
	leaf := state.PeerCertificates[0]
	if err := requireSeparateEndpointKey(leaf, state.PeerCertificates[1:]); err != nil {
		return err
	}
	verified := false
	for _, chain := range state.VerifiedChains {
		if len(chain) == 0 {
			continue
		}
		if err := requireSeparateEndpointKey(leaf, chain[1:]); err != nil {
			return err
		}
		if !slices.ContainsFunc(chain, func(cert *x509.Certificate) bool {
			return !isPostQuantumCertificate(cert)
		}) {
			verified = true
		}
	}
	if !verified {
		return fmt.Errorf("peer has no verified ML-DSA-87 trust path")
	}
	return nil
}

// PostQuantumRoots builds an exclusive trust store from ML-DSA-87 authorities.
func PostQuantumRoots(data []byte) (*x509.CertPool, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, fmt.Errorf("post-quantum TLS requires a CA bundle")
	}
	var authorities []*x509.Certificate
	for len(data) > 0 {
		if !bytes.HasPrefix(data, []byte("-----BEGIN CERTIFICATE-----")) {
			return nil, fmt.Errorf("post-quantum TLS trust requires PEM certificates")
		}
		block, rest := pem.Decode(data)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 ||
			bytes.Count(data[:len(data)-len(rest)], []byte("-----BEGIN ")) != 1 {
			return nil, fmt.Errorf("post-quantum TLS trust requires PEM certificates")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse post-quantum TLS CA: %w", err)
		}
		if !cert.IsCA || cert.KeyUsage&x509.KeyUsageCertSign == 0 || !isPostQuantumCertificate(cert) {
			return nil, fmt.Errorf("post-quantum TLS trust requires ML-DSA-87 certificate authorities")
		}
		authorities = append(authorities, cert)
		data = bytes.TrimSpace(rest)
	}
	pool := x509.NewCertPool()
	// Check every pinned authority, including another root retained for rotation.
	for _, authority := range authorities {
		pool.AddCertWithConstraint(authority, func(chain []*x509.Certificate) error {
			return requireSeparateEndpointKey(chain[0], authorities)
		})
	}
	return pool, nil
}
