package pki

import (
	"crypto"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGenerateCA_RoundTrips(t *testing.T) {
	ca, err := GenerateCA("team-abc", time.Hour)
	if err != nil {
		t.Fatalf("GenerateCA: %v", err)
	}
	if ca.Cert == nil || len(ca.CertPEM) == 0 || len(ca.KeyPEM) == 0 {
		t.Fatalf("ca returned with empty fields: %+v", ca)
	}
	if !ca.Cert.IsCA {
		t.Fatalf("ca cert not flagged IsCA")
	}
	if got, want := ca.Cert.Subject.CommonName, "hula-team-ca/team-abc"; got != want {
		t.Errorf("CN got=%q want=%q", got, want)
	}

	block, _ := pem.Decode(ca.CertPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		t.Fatalf("ca CertPEM not a CERTIFICATE block")
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		t.Errorf("ca cert reparse: %v", err)
	}
}

func TestGenerateCA_RejectsEmptyTeamID(t *testing.T) {
	if _, err := GenerateCA("", time.Hour); err == nil {
		t.Fatal("expected error on empty teamID")
	}
}

func TestPostQuantumBundleRequiresPostQuantumRoots(t *testing.T) {
	ca, err := GeneratePostQuantumCA("team-pq", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	other, err := GenerateCA("team-legacy", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	node, err := GenerateNodeCert(ca, "team-pq", "east", "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := WriteBundle(dir, "team-pq", ca, []*NodeCert{node}, nil); err != nil {
		t.Fatal(err)
	}
	identity := filepath.Join(dir, "east")
	root := filepath.Join(identity, "ca.pem")
	if err := os.WriteFile(root, append(ca.CertPEM, other.CertPEM...), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBundle(root, filepath.Join(identity, "cert.pem"), filepath.Join(identity, "key.pem")); err == nil {
		t.Fatal("post-quantum team bundle accepted classical trust material")
	}
}

func TestPostQuantumTeamIdentityRequiresBothTLSPurposes(t *testing.T) {
	ca, err := GeneratePostQuantumCA("team-pq", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	keyPEM, err := encodeSigningKey(key)
	if err != nil {
		t.Fatal(err)
	}
	both := []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}
	for _, test := range []struct {
		name      string
		purposes  []x509.ExtKeyUsage
		keyUsage  x509.KeyUsage
		wantError string
	}{
		{"both purposes", both, x509.KeyUsageDigitalSignature, ""},
		{"client only", both[:1], x509.KeyUsageDigitalSignature, "server authentication"},
		{"server only", both[1:], x509.KeyUsageDigitalSignature, "client authentication"},
		{"cannot sign", both, x509.KeyUsageKeyEncipherment, "allow digital signatures"},
	} {
		t.Run(test.name, func(t *testing.T) {
			now := time.Now()
			template := &x509.Certificate{
				SerialNumber: big.NewInt(1),
				NotBefore:    now.Add(-time.Minute),
				NotAfter:     now.Add(time.Hour),
				KeyUsage:     test.keyUsage,
				ExtKeyUsage:  test.purposes,
			}
			der, err := x509.CreateCertificate(rand.Reader, template, ca.Cert, key.Public(), ca.Key)
			if err != nil {
				t.Fatal(err)
			}
			node := &NodeCert{
				NodeID:  "east",
				CertPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
				KeyPEM:  keyPEM,
			}
			dir := t.TempDir()
			if err := WriteBundle(dir, "team-pq", ca, []*NodeCert{node}, nil); err != nil {
				t.Fatal(err)
			}
			identity := filepath.Join(dir, "east")
			bundle, err := LoadBundle(filepath.Join(identity, "ca.pem"),
				filepath.Join(identity, "cert.pem"), filepath.Join(identity, "key.pem"))
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("LoadBundle error = %v, want %q", err, test.wantError)
				}
			} else if err != nil || !bundle.PostQuantum() {
				t.Fatalf("LoadBundle did not accept the post-quantum identity: %v", err)
			}
		})
	}
}

func TestVerifyPostQuantumPeerSeparatesClientAndAuthorityKeys(t *testing.T) {
	ca, err := GeneratePostQuantumCA("client-trust", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	separate, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	for _, test := range []struct {
		name string
		key  crypto.PublicKey
		pass bool
	}{
		{"separate key", separate.Public(), true},
		{"authority key", ca.Key.Public(), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			der, err := x509.CreateCertificate(rand.Reader, template, ca.Cert, test.key, ca.Key)
			if err != nil {
				t.Fatal(err)
			}
			leaf, err := x509.ParseCertificate(der)
			if err != nil {
				t.Fatal(err)
			}
			chains, err := leaf.Verify(x509.VerifyOptions{
				Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
			})
			if err != nil {
				t.Fatal(err)
			}
			err = VerifyPostQuantumPeer(tls.ConnectionState{
				PeerCertificates: []*x509.Certificate{leaf}, VerifiedChains: chains,
			})
			if (err == nil) != test.pass {
				t.Fatalf("unexpected client certificate verdict: %v", err)
			}
		})
	}
}

func TestGenerateNodeCert_VerifiesAgainstCA(t *testing.T) {
	ca, err := GenerateCA("team-xyz", time.Hour)
	if err != nil {
		t.Fatalf("GenerateCA: %v", err)
	}
	node, err := GenerateNodeCert(ca, "team-xyz", "node-east", "node-east.example.com", time.Hour)
	if err != nil {
		t.Fatalf("GenerateNodeCert: %v", err)
	}

	// Verify via the bundle path so we exercise the same code that
	// boot will run.
	dir := t.TempDir()
	caPath := filepath.Join(dir, "ca.pem")
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(caPath, ca.CertPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, node.CertPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, node.KeyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := LoadBundle(caPath, certPath, keyPath)
	if err != nil {
		t.Fatalf("LoadBundle: %v", err)
	}
	if b.CAPool == nil || len(b.Cert) == 0 || len(b.Key) == 0 {
		t.Fatalf("bundle missing fields")
	}
}

func TestLoadBundle_RejectsWrongCA(t *testing.T) {
	caA, _ := GenerateCA("team-A", time.Hour)
	caB, _ := GenerateCA("team-B", time.Hour)
	node, err := GenerateNodeCert(caA, "team-A", "node-1", "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// CA file is from team-B, but cert is signed by team-A — must reject.
	if err := os.WriteFile(filepath.Join(dir, "ca.pem"), caB.CertPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cert.pem"), node.CertPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), node.KeyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBundle(
		filepath.Join(dir, "ca.pem"),
		filepath.Join(dir, "cert.pem"),
		filepath.Join(dir, "key.pem"),
	); err == nil {
		t.Fatal("expected verify failure for wrong-CA bundle, got nil")
	}
}

func TestGenerateBootstrapToken_Length(t *testing.T) {
	tok, err := GenerateBootstrapToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != BootstrapTokenBytes {
		t.Errorf("token length got=%d want=%d", len(tok), BootstrapTokenBytes)
	}
	tok2, _ := GenerateBootstrapToken()
	if string(tok) == string(tok2) {
		t.Errorf("two bootstrap tokens identical — randomness broken")
	}
}

func TestWriteBundle_LayoutAndPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "out")
	ca, _ := GenerateCA("team-1", time.Hour)
	n1, _ := GenerateNodeCert(ca, "team-1", "node-east", "", time.Hour)
	n2, _ := GenerateNodeCert(ca, "team-1", "node-west", "", time.Hour)
	tok, _ := GenerateBootstrapToken()

	if err := WriteBundle(dir, "team-1", ca, []*NodeCert{n1, n2}, tok); err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}

	for _, want := range []string{
		"ca.pem", "ca.key", "bootstrap-token", "team-id",
		"node-east/cert.pem", "node-east/key.pem", "node-east/ca.pem",
		"node-west/cert.pem", "node-west/key.pem", "node-west/ca.pem",
	} {
		p := filepath.Join(dir, want)
		if _, err := os.Stat(p); err != nil {
			t.Errorf("missing %s: %v", want, err)
		}
	}

	// ca.key + per-node key.pem must be 0o600 — the bundle is sensitive material.
	for _, p := range []string{"ca.key", "node-east/key.pem", "node-west/key.pem", "bootstrap-token"} {
		info, err := os.Stat(filepath.Join(dir, p))
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Errorf("%s perm got=%o want=0600", p, mode)
		}
	}
}

func TestWriteBundle_RefusesNonEmptyDir(t *testing.T) {
	dir := t.TempDir() // already exists, but empty — that's allowed
	if err := os.WriteFile(filepath.Join(dir, "stray"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	ca, _ := GenerateCA("t", time.Hour)
	tok, _ := GenerateBootstrapToken()
	if err := WriteBundle(dir, "t", ca, nil, tok); err == nil {
		t.Fatal("expected refusal when destination is non-empty")
	}
}

func TestNodeCert_SANIncludesTeamAndNode(t *testing.T) {
	ca, _ := GenerateCA("t1", time.Hour)
	node, err := GenerateNodeCert(ca, "t1", "n1", "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(node.CertPEM)
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"n1" + SANInternalSuffix,
		"t1/n1" + SANInternalSuffix,
		"peer" + SANInternalSuffix,
	}
	for _, w := range want {
		found := false
		for _, dns := range cert.DNSNames {
			if dns == w {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("SAN missing %q (got %v)", w, cert.DNSNames)
		}
	}
}
