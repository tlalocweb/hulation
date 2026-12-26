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
	"strings"
	"testing"
	"time"

	"github.com/tlalocweb/hulation/pkg/team/pki"
)

func TestPostQuantumStaticCertificateStartup(t *testing.T) {
	issuer, err := pki.GeneratePostQuantumCA("origin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	wrongKey, err := pki.GeneratePostQuantumCA("origin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	wrongName, err := pki.GeneratePostQuantumCA("other", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	for _, tc := range []struct {
		name      string
		from, to  time.Duration
		chain     []byte
		wantError string
	}{
		{"complete chain", -time.Minute, time.Minute, issuer.CertPEM, ""},
		{"issuer omitted", -time.Minute, time.Minute, nil, ""},
		{"expired leaf", -time.Hour, -time.Minute, issuer.CertPEM, "validity period"},
		{"future leaf", time.Minute, time.Hour, issuer.CertPEM, "validity period"},
		{"different issuer name", -time.Minute, time.Minute, wrongName.CertPEM, "does not name"},
		{"different issuer key", -time.Minute, time.Minute, wrongKey.CertPEM, "cannot be verified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leaf := &x509.Certificate{
				SerialNumber: big.NewInt(1),
				DNSNames:     []string{"origin.test"},
				NotBefore:    now.Add(tc.from),
				NotAfter:     now.Add(tc.to),
				KeyUsage:     x509.KeyUsageDigitalSignature,
				ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			}
			der, err := x509.CreateCertificate(rand.Reader, leaf, issuer.Cert, key.Public(), issuer.Key)
			if err != nil {
				t.Fatal(err)
			}
			chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), tc.chain...)
			if err := os.WriteFile(certFile, chain, 0600); err != nil {
				t.Fatal(err)
			}
			_, err = NewServer(&Config{PostQuantumTLS: true, TLSCertFile: certFile, TLSKeyFile: keyFile})
			if tc.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("wanted %q, got %v", tc.wantError, err)
			}
		})
	}
}

func TestPostQuantumConfiguredServingIdentity(t *testing.T) {
	issuer, err := pki.GeneratePostQuantumCA("origin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, host, wantError string
		keyUsage              x509.KeyUsage
		usage                 []x509.ExtKeyUsage
		omitIssuer            bool
	}{
		{name: "server identity", keyUsage: x509.KeyUsageDigitalSignature, usage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}},
		{name: "unrestricted purpose", keyUsage: x509.KeyUsageDigitalSignature},
		{name: "valid wildcard", host: "edge.service.test", keyUsage: x509.KeyUsageDigitalSignature},
		{name: "wrong host", host: "other.test", wantError: "other.test", keyUsage: x509.KeyUsageDigitalSignature},
		{name: "wrong wildcard depth", host: "one.two.service.test", wantError: "one.two.service.test", keyUsage: x509.KeyUsageDigitalSignature},
		{name: "client certificate", wantError: "TLS server authentication", keyUsage: x509.KeyUsageDigitalSignature, usage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}},
		{name: "client certificate with omitted issuer", wantError: "TLS server authentication", keyUsage: x509.KeyUsageDigitalSignature, usage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, omitIssuer: true},
		{name: "missing signature usage", wantError: "digital signatures", keyUsage: x509.KeyUsageKeyEncipherment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			leaf := &x509.Certificate{
				SerialNumber: big.NewInt(1),
				DNSNames:     []string{"origin.test", "*.service.test"},
				NotBefore:    now.Add(-time.Minute),
				NotAfter:     now.Add(time.Minute),
				KeyUsage:     tc.keyUsage,
				ExtKeyUsage:  tc.usage,
			}
			der, err := x509.CreateCertificate(rand.Reader, leaf, issuer.Cert, key.Public(), issuer.Key)
			if err != nil {
				t.Fatal(err)
			}
			chain := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
			if !tc.omitIssuer {
				chain = append(chain, issuer.CertPEM...)
			}
			if err := os.WriteFile(certFile, chain, 0600); err != nil {
				t.Fatal(err)
			}
			srv, err := NewServer(&Config{PostQuantumTLS: true, TLSCertFile: certFile, TLSKeyFile: keyFile})
			if tc.host != "" && err == nil {
				err = srv.LoadHostCertificate(tc.host, certFile, keyFile)
			}
			if tc.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("wanted %q, got %v", tc.wantError, err)
			}
		})
	}
}

func TestPostQuantumTLSHandshakes(t *testing.T) {
	identity := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		DNSNames:     []string{"pq.test", "mixed.test", "authority-key.test"},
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
	authority, err := pki.GeneratePostQuantumCA("service", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	sharedKeyLeaf, err := x509.CreateCertificate(rand.Reader, identity, authority.Cert, authority.Key.Public(), authority.Key)
	if err != nil {
		t.Fatal(err)
	}
	server.AddHostCertificate("authority-key.test", &tls.Certificate{
		Certificate: [][]byte{sharedKeyLeaf, authority.Cert.Raw},
		PrivateKey:  authority.Key,
	})
	roots := x509.NewCertPool()
	for _, certificate := range [][]byte{der, classicalSignature, authority.Cert.Raw} {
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
		{"endpoint shares issuer key", "authority-key.test", tls.X25519MLKEM768, tls.VersionTLS13, false},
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

func TestTeamTLSProfiles(t *testing.T) {
	for _, tc := range []struct {
		name        string
		generateCA  func(string, time.Duration) (*pki.CA, error)
		postQuantum bool
		version     uint16
		curve       tls.CurveID
	}{
		{"post-quantum team", pki.GeneratePostQuantumCA, true, tls.VersionTLS13, tls.X25519MLKEM768},
		{"classical team", pki.GenerateCA, false, tls.VersionTLS12, tls.X25519},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ca, err := tc.generateCA("test-team", time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			var identities []*pki.NodeCert
			for _, name := range []string{"east", "west"} {
				node, err := pki.GenerateNodeCert(ca, "test-team", name, "", time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				identities = append(identities, node)
			}
			out := t.TempDir()
			if err := pki.WriteBundle(out, "test-team", ca, identities, nil); err != nil {
				t.Fatal(err)
			}
			load := func(name string) *pki.Bundle {
				t.Helper()
				dir := filepath.Join(out, name)
				bundle, err := pki.LoadBundle(filepath.Join(dir, "ca.pem"), filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))
				if err != nil {
					t.Fatal(err)
				}
				if bundle.PostQuantum() != tc.postQuantum {
					t.Fatal("loaded team bundle selected the wrong profile")
				}
				return bundle
			}
			serverBundle := load("east")
			leaf, err := tls.X509KeyPair(serverBundle.Cert, serverBundle.Key)
			if err != nil {
				t.Fatal(err)
			}
			server, err := NewServer(&Config{
				GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &leaf, nil },
				PostQuantumTLS: tc.postQuantum,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := server.EnableInternalChannel(serverBundle.CAPool, &leaf); err != nil {
				t.Fatal(err)
			}
			defer server.GetInternalGRPCServer().Stop()
			clientConfig, err := pki.PeerDialTLSConfig(load("west"))
			if err != nil {
				t.Fatal(err)
			}
			if !tc.postQuantum {
				clientConfig.MaxVersion = tc.version
				clientConfig.CurvePreferences = []tls.CurveID{tc.curve}
			} else if clientConfig.MinVersion != tc.version ||
				len(clientConfig.CurvePreferences) != 1 || clientConfig.CurvePreferences[0] != tc.curve {
				t.Fatal("team dialer did not require the hybrid TLS 1.3 profile")
			}
			clientStream, serverStream := net.Pipe()
			defer clientStream.Close()
			defer serverStream.Close()
			deadline := time.Now().Add(5 * time.Second)
			clientStream.SetDeadline(deadline)
			serverStream.SetDeadline(deadline)
			client := tls.Client(clientStream, clientConfig)
			peer := tls.Server(serverStream, server.httpServer.TLSConfig)
			serverResult := make(chan error, 1)
			go func() { serverResult <- peer.Handshake() }()
			if err := client.Handshake(); err != nil {
				t.Fatal(err)
			}
			if err := <-serverResult; err != nil {
				t.Fatal(err)
			}
			for _, state := range []tls.ConnectionState{client.ConnectionState(), peer.ConnectionState()} {
				if state.Version != tc.version || state.CurveID != tc.curve || len(state.VerifiedChains) == 0 {
					t.Fatal("unexpected team TLS negotiation or missing verified peer chain")
				}
				err := pki.VerifyPostQuantumPeer(state)
				if (err == nil) != tc.postQuantum {
					t.Fatalf("unexpected ML-DSA-87 verification result: %v", err)
				}
			}
		})
	}
}
