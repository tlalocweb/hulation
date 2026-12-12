package unified

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPostQuantumTLSHandshakes(t *testing.T) {
	identity := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		DNSNames:     []string{"pq.test", "mixed.test"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, identity, identity, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	for filename, block := range map[string]*pem.Block{
		certFile: {Type: "CERTIFICATE", Bytes: der},
		keyFile:  {Type: "PRIVATE KEY", Bytes: privateDER},
	} {
		if err := os.WriteFile(filename, pem.EncodeToMemory(block), 0600); err != nil {
			t.Fatal(err)
		}
	}
	server, err := NewServer(&Config{
		TLSCertFile:    certFile,
		TLSKeyFile:     keyFile,
		PostQuantumTLS: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	classicalKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	classicalSignature, err := x509.CreateCertificate(rand.Reader, identity, identity, key.Public(), classicalKey)
	if err != nil {
		t.Fatal(err)
	}
	server.AddHostCertificate("mixed.test", &tls.Certificate{
		Certificate: [][]byte{classicalSignature},
		PrivateKey:  key,
	})
	roots := x509.NewCertPool()
	for _, certificate := range [][]byte{der, classicalSignature} {
		parsed, err := x509.ParseCertificate(certificate)
		if err != nil {
			t.Fatal(err)
		}
		roots.AddCert(parsed)
	}
	for _, tc := range []struct {
		name    string
		host    string
		curve   tls.CurveID
		version uint16
		accept  bool
	}{
		{"hybrid", "pq.test", tls.X25519MLKEM768, tls.VersionTLS13, true},
		{"classical key exchange", "pq.test", tls.X25519, tls.VersionTLS13, false},
		{"TLS 1.2", "pq.test", tls.X25519, tls.VersionTLS12, false},
		{"classical issuer signature", "mixed.test", tls.X25519MLKEM768, tls.VersionTLS13, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clientConn, serverConn := net.Pipe()
			defer clientConn.Close()
			defer serverConn.Close()
			deadline := time.Now().Add(5 * time.Second)
			clientConn.SetDeadline(deadline)
			serverConn.SetDeadline(deadline)
			serverResult := make(chan error, 1)
			go func() {
				serverResult <- tls.Server(serverConn, server.httpServer.TLSConfig).Handshake()
			}()
			client := tls.Client(clientConn, &tls.Config{
				RootCAs:            roots,
				ServerName:         tc.host,
				CurvePreferences:   []tls.CurveID{tc.curve},
				MinVersion:         tc.version,
				MaxVersion:         tc.version,
				ClientSessionCache: tls.NewLRUClientSessionCache(1),
			})
			clientErr := client.Handshake()
			serverErr := <-serverResult
			if !tc.accept {
				if clientErr == nil || serverErr == nil {
					t.Fatalf("expected handshake to fail on both peers, got client %v and server %v", clientErr, serverErr)
				}
				return
			}
			if clientErr != nil || serverErr != nil {
				t.Fatalf("handshake failed on client %v or server %v", clientErr, serverErr)
			}
			state := client.ConnectionState()
			if state.CurveID != tls.X25519MLKEM768 || state.Version != tls.VersionTLS13 ||
				len(state.VerifiedChains) == 0 || state.PeerCertificates[0].SignatureAlgorithm != x509.MLDSA87 {
				t.Fatal("expected verified ML-DSA-87 identity and hybrid TLS 1.3")
			}
		})
	}
}
